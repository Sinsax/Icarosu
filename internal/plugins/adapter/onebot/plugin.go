package onebot

import (
	"context"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"time"

	"icarosu/internal/observe"
	"icarosu/internal/plugins/adapter/onebot/internal/qq"
	"icarosu/internal/sdk"
)

// Config 是 adapter.onebot 的配置。
type Config struct {
	Enabled     bool    `json:"enabled"`
	WSURL       string  `json:"ws_url"`
	AccessToken string  `json:"access_token"`
	AdminIDs    []int64 `json:"admin_ids"`
}

// DefaultConfig 返回 adapter.onebot 的默认配置。
func DefaultConfig() Config {
	return Config{
		Enabled:     false,
		WSURL:       "ws://127.0.0.1:6700",
		AccessToken: "",
		AdminIDs:    []int64{},
	}
}

// Plugin 把 OneBot v11 适配器包装成 sdk.Plugin + sdk.AdapterProvider，
// 并支持运行时启停、重启与配置更新。
type Plugin struct {
	logger  *slog.Logger
	tracker *observe.Tracker

	// factory 根据配置创建真实客户端；injected 非 nil 时用于测试注入固定客户端。
	factory  func(Config) Client
	injected Client

	mu           sync.Mutex
	cfg          Config
	client       Client
	emit         sdk.EmitFunc
	state        string
	connected    bool
	startedAt    time.Time
	lastActivity time.Time
	lastError    string
	gen          uint64
	cancel       context.CancelFunc
	done         chan struct{}
}

// NewClient 创建 OneBot v11 正向 WebSocket 客户端。
func NewClient(url, token string, logger *slog.Logger) Client {
	return qq.NewClient(url, token, logger)
}

// NewPluginWithConfig 使用真实客户端工厂创建插件。
func NewPluginWithConfig(cfg Config, logger *slog.Logger) *Plugin {
	log := adapterLogger(logger)
	p := &Plugin{
		logger:  log,
		tracker: observe.New("adapter.onebot", "adapter"),
		cfg:     normalizeConfig(cfg),
		state:   stateStopped,
	}
	p.factory = func(c Config) Client {
		return qq.NewClient(c.WSURL, c.AccessToken, log)
	}
	p.syncTracker()
	return p
}

// NewPluginWithClient 使用注入的客户端创建插件（测试/嵌入用）。
func NewPluginWithClient(client Client, cfg Config, logger *slog.Logger) *Plugin {
	log := adapterLogger(logger)
	p := &Plugin{
		logger:   log,
		tracker:  observe.New("adapter.onebot", "adapter"),
		cfg:      normalizeConfig(cfg),
		injected: client,
		client:   client,
		state:    stateStopped,
	}
	p.syncTracker()
	return p
}

// NewPlugin 保留旧构造器：使用注入客户端并启用连接。
func NewPlugin(client Client, logger *slog.Logger) sdk.Plugin {
	cfg := DefaultConfig()
	cfg.Enabled = true
	return NewPluginWithClient(client, cfg, logger)
}

// NewPluginWithAdmins 保留旧构造器：使用注入客户端并启用连接。
func NewPluginWithAdmins(client Client, adminIDs []int64, logger *slog.Logger) sdk.Plugin {
	cfg := DefaultConfig()
	cfg.Enabled = true
	cfg.AdminIDs = append([]int64(nil), adminIDs...)
	return NewPluginWithClient(client, cfg, logger)
}

func adapterLogger(logger *slog.Logger) *slog.Logger {
	if logger == nil {
		logger = slog.Default()
	}
	return logger.With("module", "adapter", "adapter", "onebot", "plugin_id", "adapter.onebot")
}

func normalizeConfig(cfg Config) Config {
	cfg.WSURL = strings.TrimSpace(cfg.WSURL)
	cfg.AccessToken = strings.TrimSpace(cfg.AccessToken)
	if cfg.AdminIDs == nil {
		cfg.AdminIDs = []int64{}
	}
	return cfg
}

func (p *Plugin) ID() string { return "adapter.onebot" }

func (p *Plugin) Adapter() sdk.Adapter { return &Adapter{p: p} }

const (
	stateStopped    = "stopped"
	stateConnecting = "connecting"
	stateRunning    = "running"
	stateError      = "error"
)

// Start 实现 sdk.Starter：记录生命周期启动，不阻塞。实际连接在 adapter.Start 中异步发起。
func (p *Plugin) Start(ctx context.Context) error {
	p.logger.Info("onebot plugin started")
	return nil
}

// Stop 实现 sdk.Stopper：停止连接并释放客户端。
func (p *Plugin) Stop(ctx context.Context) error {
	p.stopConnection("plugin stopped")
	return nil
}

// Health 实现 sdk.HealthChecker。
func (p *Plugin) Health(ctx context.Context) sdk.Health {
	p.mu.Lock()
	state, enabled, lastErr := p.state, p.cfg.Enabled, p.lastError
	p.mu.Unlock()
	switch state {
	case stateRunning:
		return sdk.Healthy()
	case stateConnecting:
		return sdk.Degraded("connecting")
	case stateError:
		if lastErr != "" {
			return sdk.Degraded(lastErr)
		}
		return sdk.Degraded("error")
	default:
		if enabled {
			return sdk.Degraded("stopped")
		}
		return sdk.Healthy()
	}
}

// startWithEmit 由 Adapter.Start 调用：保存 emit 并在启用时异步连接。
func (p *Plugin) startWithEmit(ctx context.Context, emit sdk.EmitFunc) error {
	p.mu.Lock()
	p.emit = emit
	enabled := p.cfg.Enabled
	p.mu.Unlock()
	if enabled {
		p.startConnection()
	}
	return nil
}

// StartAdapter 启用适配器并异步启动连接。
func (p *Plugin) StartAdapter(ctx context.Context) error {
	p.stopConnection("adapter starting")
	p.mu.Lock()
	p.cfg.Enabled = true
	p.mu.Unlock()
	p.syncTracker()
	p.startConnection()
	return nil
}

// StopAdapter 停止适配器并标记为未启用。
func (p *Plugin) StopAdapter(ctx context.Context) error {
	p.mu.Lock()
	p.cfg.Enabled = false
	p.mu.Unlock()
	p.stopConnection("adapter stopped")
	p.syncTracker()
	return nil
}

// RestartAdapter 停止旧连接后按当前配置重新启动。
func (p *Plugin) RestartAdapter(ctx context.Context) error {
	p.mu.Lock()
	p.cfg.Enabled = true
	p.mu.Unlock()
	p.stopConnection("adapter restarting")
	p.syncTracker()
	p.startConnection()
	return nil
}

// ApplyConfig 校验并应用新配置：停止旧连接、按需重建客户端，启用时重新连接。
func (p *Plugin) ApplyConfig(cfg Config) error {
	cfg = normalizeConfig(cfg)
	if cfg.WSURL == "" {
		return fmt.Errorf("adapter.onebot.ws_url must not be empty")
	}
	p.stopConnection("adapter reconfiguring")

	p.mu.Lock()
	p.cfg = cfg
	if p.factory != nil {
		p.client = nil
	}
	enabled := p.cfg.Enabled
	p.mu.Unlock()
	p.syncTracker()
	p.logger.Info("onebot config updated", "ws_url", cfg.WSURL, "enabled", cfg.Enabled, "admin_count", len(cfg.AdminIDs), "has_token", cfg.AccessToken != "")
	if enabled {
		p.startConnection()
	}
	return nil
}

// Config 返回当前配置副本（包含真实 token，仅供运行时/持久化使用）。
func (p *Plugin) Config() Config {
	p.mu.Lock()
	defer p.mu.Unlock()
	cfg := p.cfg
	cfg.AdminIDs = append([]int64{}, p.cfg.AdminIDs...)
	return cfg
}

func (p *Plugin) startConnection() {
	p.mu.Lock()
	if p.cfg.WSURL == "" {
		p.state = stateError
		p.lastError = "ws_url is empty"
		p.mu.Unlock()
		p.syncTracker()
		return
	}
	// 若已有连接在运行，先停止，避免重复连接。
	if p.cancel != nil {
		p.cancel()
	}
	if p.client == nil && p.factory != nil {
		p.client = p.factory(p.cfg)
	}
	client := p.client
	if client == nil {
		p.state = stateError
		p.lastError = "onebot client is not configured"
		p.mu.Unlock()
		p.syncTracker()
		return
	}
	p.gen++
	gen := p.gen
	connCtx, cancel := context.WithCancel(context.Background())
	p.cancel = cancel
	done := make(chan struct{})
	p.done = done
	p.state = stateConnecting
	p.connected = false
	p.startedAt = time.Now()
	p.lastError = ""
	emit := p.emit
	wsURL := p.cfg.WSURL
	p.mu.Unlock()
	p.syncTracker()
	p.logger.Info("onebot connecting", "ws_url", wsURL, "generation", gen)

	client.SetMessageHandler(func(ctx context.Context, evt qq.Event) {
		p.handleEvent(gen, ctx, emit, evt)
	})

	go func() {
		defer close(done)
		err := client.Connect(connCtx)
		p.mu.Lock()
		if p.gen != gen {
			p.mu.Unlock()
			return
		}
		if err != nil {
			if connCtx.Err() != nil {
				p.state = stateStopped
				p.connected = false
			} else {
				p.state = stateError
				p.connected = false
				p.lastError = err.Error()
			}
			p.mu.Unlock()
			p.syncTracker()
			if connCtx.Err() == nil {
				p.logger.Warn("onebot connect failed", "ws_url", wsURL, "error", err)
			}
			return
		}
		p.state = stateRunning
		p.connected = true
		p.lastError = ""
		p.mu.Unlock()
		p.syncTracker()
		p.logger.Info("onebot connected", "ws_url", wsURL)
	}()
}

func (p *Plugin) handleEvent(gen uint64, ctx context.Context, emit sdk.EmitFunc, evt qq.Event) {
	p.mu.Lock()
	if p.gen != gen || p.state != stateRunning {
		p.mu.Unlock()
		return
	}
	admins := make(map[int64]bool, len(p.cfg.AdminIDs))
	for _, id := range p.cfg.AdminIDs {
		admins[id] = true
	}
	p.mu.Unlock()

	out, ok := NormalizeWithAdmins(evt, admins)
	if !ok {
		p.tracker.Inc("events_dropped", 1)
		return
	}
	if emit == nil {
		p.tracker.Inc("events_dropped", 1)
		return
	}
	p.tracker.Inc("events_received", 1)
	p.tracker.Touch()
	p.mu.Lock()
	p.lastActivity = time.Now()
	p.mu.Unlock()
	emit(ctx, out)
}

func (p *Plugin) stopConnection(reason string) {
	p.mu.Lock()
	p.gen++
	gen := p.gen
	cancel := p.cancel
	p.cancel = nil
	done := p.done
	p.done = nil
	client := p.client
	p.connected = false
	if p.state != stateStopped {
		p.state = stateStopped
	}
	p.lastError = ""
	p.mu.Unlock()
	if cancel != nil {
		cancel()
	}
	if client != nil {
		if err := client.Close(); err != nil {
			p.logger.Debug("onebot close failed", "error", err)
		}
	}
	if done != nil {
		select {
		case <-done:
		case <-time.After(time.Second):
			p.logger.Debug("onebot connect goroutine did not exit promptly", "generation", gen)
		}
	}
	p.syncTracker()
	p.logger.Info("onebot stopped", "reason", reason)
}

func (p *Plugin) send(ctx context.Context, action sdk.Action) error {
	p.mu.Lock()
	connected := p.connected && p.state == stateRunning
	client := p.client
	p.mu.Unlock()
	if !connected || client == nil {
		err := fmt.Errorf("onebot adapter is not connected")
		p.tracker.Inc("send_errors", 1)
		p.tracker.SetError(err)
		p.logger.Warn("onebot send rejected: not connected", "conversation_id", string(action.Conversation.ID))
		return err
	}
	err := sendViaClient(ctx, client, action)
	if err != nil {
		p.tracker.Inc("send_errors", 1)
		p.tracker.SetError(err)
		p.mu.Lock()
		p.lastError = err.Error()
		p.mu.Unlock()
		p.logger.Warn("onebot send failed", "conversation_id", string(action.Conversation.ID), "error", err)
		return err
	}
	p.tracker.Inc("actions_sent", 1)
	p.tracker.Touch()
	p.mu.Lock()
	p.lastActivity = time.Now()
	p.mu.Unlock()
	return nil
}

func (p *Plugin) listMembers(ctx context.Context, conversation sdk.Conversation) ([]sdk.Member, error) {
	p.mu.Lock()
	connected := p.connected && p.state == stateRunning
	client := p.client
	p.mu.Unlock()
	if !connected || client == nil {
		return nil, fmt.Errorf("onebot adapter is not connected")
	}
	return listMembersViaClient(ctx, client, conversation)
}

// Status 返回适配器运行状态与脱敏配置。
func (p *Plugin) Status() sdk.AdapterStatus {
	trackerReport := p.tracker.Report()
	p.mu.Lock()
	cfg := p.cfg
	status := sdk.AdapterStatus{
		ID:        "onebot",
		Name:      "OneBot v11",
		State:     p.state,
		Enabled:   cfg.Enabled,
		Connected: p.connected && p.state == stateRunning,
		LastError: p.lastError,
		Counters: map[string]int64{
			"events_received": trackerReport.Counters["events_received"],
			"events_dropped":  trackerReport.Counters["events_dropped"],
			"actions_sent":    trackerReport.Counters["actions_sent"],
			"send_errors":     trackerReport.Counters["send_errors"],
		},
		Config: map[string]any{
			"enabled":   cfg.Enabled,
			"ws_url":    cfg.WSURL,
			"admin_ids": append([]int64{}, cfg.AdminIDs...),
		},
	}
	if cfg.AccessToken != "" {
		status.Config["access_token"] = "***"
	} else {
		status.Config["access_token"] = ""
	}
	if !p.startedAt.IsZero() {
		at := p.startedAt
		status.StartedAt = &at
	}
	if !p.lastActivity.IsZero() {
		at := p.lastActivity
		status.LastActivity = &at
	}
	p.mu.Unlock()
	return status
}

// Report 实现 sdk.Reporter。
func (p *Plugin) Report(ctx context.Context) sdk.ModuleReport {
	status := p.Status()
	report := p.tracker.Report()
	report.ID = "adapter.onebot"
	report.Name = "onebot"
	report.Kind = "adapter"
	report.Counters = status.Counters
	report.LastError = status.LastError
	report.LastActivity = status.LastActivity
	report.StartedAt = status.StartedAt
	report.Details = map[string]any{
		"state":       status.State,
		"enabled":     status.Enabled,
		"connected":   status.Connected,
		"ws_url":      status.Config["ws_url"],
		"admin_count": len(status.Config["admin_ids"].([]int64)),
		"has_token":   status.Config["access_token"] == "***",
	}
	switch status.State {
	case stateRunning:
		report.Status = "running"
	case stateStopped:
		if status.Enabled {
			report.Status = "degraded"
		} else {
			report.Status = "stopped"
		}
	case stateConnecting:
		report.Status = "degraded"
		report.Message = "connecting"
	case stateError:
		report.Status = "error"
		report.Message = status.LastError
	}
	if status.State == stateError {
		report.Health = sdk.Degraded(status.LastError)
	} else if status.State == stateConnecting {
		report.Health = sdk.Degraded("connecting")
	} else {
		report.Health = sdk.Healthy()
	}
	return report
}

func (p *Plugin) syncTracker() {
	p.mu.Lock()
	cfg := p.cfg
	state := p.state
	connected := p.connected
	p.mu.Unlock()
	p.tracker.SetDetails(map[string]any{
		"state":       state,
		"enabled":     cfg.Enabled,
		"connected":   connected,
		"ws_url":      cfg.WSURL,
		"admin_count": len(cfg.AdminIDs),
		"has_token":   cfg.AccessToken != "",
	})
}

var _ sdk.Plugin = (*Plugin)(nil)
var _ sdk.AdapterProvider = (*Plugin)(nil)
var _ sdk.Reporter = (*Plugin)(nil)
var _ sdk.Starter = (*Plugin)(nil)
var _ sdk.Stopper = (*Plugin)(nil)
var _ sdk.HealthChecker = (*Plugin)(nil)
