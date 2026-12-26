package webui

import (
	"context"
	"crypto/subtle"
	_ "embed"
	"encoding/json"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"icarosu/internal/observe"
	"icarosu/internal/sdk"
)

//go:embed index.html
var indexHTML string

//go:embed MANUAL.md
var manual string

// Config 是 interface.webui 的配置。是否启用由 runtime.Options.WebUI 决定。
type Config struct {
	Addr  string `json:"addr"`
	Token string `json:"token"`
}

// Plugin 提供内置 Web 管理界面与 JSON API。
type Plugin struct {
	view    sdk.AdminView
	cfg     Config
	logger  *slog.Logger
	tracker *observe.Tracker

	mu      sync.Mutex
	server  *http.Server
	started bool
	addr    string
}

// DefaultConfig 返回 interface.webui 的默认配置。
func DefaultConfig() Config {
	return Config{Addr: "127.0.0.1:8080", Token: ""}
}

func New(view sdk.AdminView, logger *slog.Logger) sdk.Plugin {
	return NewWithConfig(view, DefaultConfig(), logger)
}

// NewWithConfig 允许测试/嵌入方显式指定 token/addr。
func NewWithConfig(view sdk.AdminView, cfg Config, logger *slog.Logger) sdk.Plugin {
	if logger == nil {
		logger = slog.Default()
	}
	if cfg.Addr == "" {
		cfg.Addr = DefaultConfig().Addr
	}
	logger = logger.With("module", "plugin", "plugin_id", "interface.webui")
	tracker := observe.New("interface.webui", "plugin")
	tracker.SetDetails(map[string]any{
		"addr":      cfg.Addr,
		"token_set": cfg.Token != "",
	})
	return &Plugin{view: view, cfg: cfg, logger: logger, tracker: tracker}
}

func (p *Plugin) ID() string { return "interface.webui" }

// Addr 返回实际监听地址（Start 之前为配置的地址）。
func (p *Plugin) Addr() string {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.addr != "" {
		return p.addr
	}
	return p.cfg.Addr
}

func (p *Plugin) Start(ctx context.Context) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.started {
		return nil
	}
	if p.cfg.Token == "" && !isLoopbackAddr(p.cfg.Addr) {
		return fmt.Errorf("webui token is required when listening on non-loopback address %q", p.cfg.Addr)
	}
	ln, err := net.Listen("tcp", p.cfg.Addr)
	if err != nil {
		p.tracker.SetError(err)
		p.logger.Error("webui listen failed", "addr", p.cfg.Addr, "error", err)
		return fmt.Errorf("listen webui %q: %w", p.cfg.Addr, err)
	}
	p.addr = ln.Addr().String()
	p.server = &http.Server{
		Addr:              p.addr,
		Handler:           p.Handler(),
		ReadHeaderTimeout: 5 * time.Second,
	}
	p.started = true
	server := p.server
	p.tracker.MarkStart()
	p.tracker.SetDetail("addr", p.addr)
	p.logger.Info("webui listening", "addr", p.addr, "token_set", p.cfg.Token != "")
	go func() {
		if err := server.Serve(ln); err != nil && err != http.ErrServerClosed {
			p.tracker.Inc("errors_total", 1)
			p.tracker.SetError(err)
			p.logger.Error("webui server error", "addr", p.addr, "error", err)
		}
	}()
	return nil
}

func (p *Plugin) Stop(ctx context.Context) error {
	p.mu.Lock()
	server := p.server
	p.server = nil
	p.started = false
	addr := p.addr
	p.mu.Unlock()
	if server == nil {
		return nil
	}
	p.tracker.MarkStop()
	p.logger.Info("webui stopping", "addr", addr)
	if err := server.Shutdown(ctx); err != nil {
		return server.Close()
	}
	return nil
}

func (p *Plugin) Health(ctx context.Context) sdk.Health {
	p.mu.Lock()
	started := p.started
	p.mu.Unlock()
	if !started {
		return sdk.Degraded("not started")
	}
	return sdk.Healthy()
}

// Handler 返回 HTTP 路由，便于测试或嵌入。
func (p *Plugin) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("/", p.handleIndex)
	mux.HandleFunc("/healthz", p.handleHealth)
	mux.HandleFunc("/api/status", p.handleStatus)
	mux.HandleFunc("/api/plugins", p.handlePlugins)
	mux.HandleFunc("/api/modules", p.handleModules)
	mux.HandleFunc("/api/logs", p.handleLogs)
	mux.HandleFunc("/api/adapters", p.handleAdapters)
	mux.HandleFunc("/api/adapters/", p.handleAdapterAction)
	mux.HandleFunc("/api/tools/schema", p.handleToolSchema)
	mux.HandleFunc("/api/traces", p.handleTraces)
	mux.HandleFunc("/metrics", p.handleMetrics)
	return p.requestLogger(p.auth(mux))
}

type statusRecorder struct {
	http.ResponseWriter
	status int
}

func (r *statusRecorder) WriteHeader(code int) {
	r.status = code
	r.ResponseWriter.WriteHeader(code)
}

func (p *Plugin) requestLogger(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		started := time.Now()
		rec := &statusRecorder{ResponseWriter: w, status: http.StatusOK}
		next.ServeHTTP(rec, r)
		duration := time.Since(started).Milliseconds()
		p.tracker.Inc("requests_total", 1)
		p.tracker.Touch()
		if isWriteMethod(r.Method) {
			p.tracker.Inc("writes_total", 1)
		}
		if strings.HasPrefix(r.URL.Path, "/api/adapters") && isWriteMethod(r.Method) {
			p.tracker.Inc("adapter_controls_total", 1)
		}
		if rec.status >= 400 {
			p.tracker.Inc("errors_total", 1)
		}
		if rec.status >= 500 {
			p.logger.Warn("http request failed", "method", r.Method, "path", r.URL.Path, "status", rec.status, "duration_ms", duration)
			return
		}
		p.logger.Debug("http request", "method", r.Method, "path", r.URL.Path, "status", rec.status, "duration_ms", duration)
	})
}

func (p *Plugin) auth(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/" || r.URL.Path == "/healthz" {
			next.ServeHTTP(w, r)
			return
		}
		if p.cfg.Token == "" {
			if isWriteMethod(r.Method) {
				http.Error(w, "webui token is required for writes", http.StatusForbidden)
				return
			}
			next.ServeHTTP(w, r)
			return
		}
		auth := r.Header.Get("Authorization")
		got := strings.TrimSpace(strings.TrimPrefix(auth, "Bearer "))
		if !strings.HasPrefix(auth, "Bearer ") || len(got) != len(p.cfg.Token) || subtle.ConstantTimeCompare([]byte(got), []byte(p.cfg.Token)) != 1 {
			w.Header().Set("WWW-Authenticate", `Bearer realm="webui"`)
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		if isWriteMethod(r.Method) && !sameOrigin(r) {
			http.Error(w, "cross-origin write rejected", http.StatusForbidden)
			return
		}
		next.ServeHTTP(w, r)
	})
}

func isWriteMethod(method string) bool {
	switch method {
	case http.MethodPost, http.MethodPut, http.MethodPatch, http.MethodDelete:
		return true
	default:
		return false
	}
}

func sameOrigin(r *http.Request) bool {
	origin := r.Header.Get("Origin")
	if origin == "" {
		return true
	}
	u, err := url.Parse(origin)
	if err != nil {
		return false
	}
	return strings.EqualFold(u.Host, r.Host)
}

func isLoopbackAddr(addr string) bool {
	host, _, err := net.SplitHostPort(addr)
	if err != nil {
		return false
	}
	if strings.EqualFold(host, "localhost") {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

func (p *Plugin) handleIndex(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path != "/" {
		http.NotFound(w, r)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	_, _ = w.Write([]byte(indexHTML))
}

func (p *Plugin) handleHealth(w http.ResponseWriter, r *http.Request) {
	p.writeJSON(w, p.view.Health(r.Context()))
}

func (p *Plugin) moduleReports(ctx context.Context) []sdk.ModuleReport {
	if mv, ok := p.view.(sdk.ModuleView); ok {
		reports := mv.ModuleReports(ctx)
		if reports != nil {
			return reports
		}
	}
	return []sdk.ModuleReport{}
}

func (p *Plugin) adapterStatuses() []sdk.AdapterStatus {
	if ac, ok := p.view.(sdk.AdapterController); ok {
		statuses := ac.AdapterStatuses()
		if statuses != nil {
			return statuses
		}
	}
	return []sdk.AdapterStatus{}
}

func (p *Plugin) recentLogs(filter sdk.LogFilter) []sdk.LogEntry {
	if ls, ok := p.view.(sdk.LogSource); ok {
		entries := ls.RecentLogs(filter)
		if entries != nil {
			return entries
		}
	}
	return []sdk.LogEntry{}
}

func (p *Plugin) handleStatus(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	p.writeJSON(w, map[string]any{
		"health":   p.view.Health(ctx),
		"plugins":  p.view.PluginStatuses(),
		"modules":  p.moduleReports(ctx),
		"adapters": p.adapterStatuses(),
		"traces":   len(p.view.RecentTraces(200)),
		"logs":     len(p.recentLogs(sdk.LogFilter{})),
		"metrics":  p.view.Metrics(),
	})
}

func (p *Plugin) handlePlugins(w http.ResponseWriter, r *http.Request) {
	p.writeJSON(w, p.view.PluginStatuses())
}

func (p *Plugin) handleModules(w http.ResponseWriter, r *http.Request) {
	p.writeJSON(w, p.moduleReports(r.Context()))
}

func (p *Plugin) handleLogs(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	filter := sdk.LogFilter{
		Limit:  200,
		Level:  q.Get("level"),
		Module: q.Get("module"),
		Search: q.Get("search"),
	}
	if v := q.Get("limit"); v != "" {
		if n, err := strconv.Atoi(v); err == nil && n > 0 {
			if n > 1000 {
				n = 1000
			}
			filter.Limit = n
		}
	}
	p.writeJSON(w, p.recentLogs(filter))
}

func (p *Plugin) handleAdapters(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	p.writeJSON(w, p.adapterStatuses())
}

func (p *Plugin) handleAdapterAction(w http.ResponseWriter, r *http.Request) {
	rest := strings.TrimPrefix(r.URL.Path, "/api/adapters/")
	parts := strings.Split(strings.Trim(rest, "/"), "/")
	if len(parts) == 0 || parts[0] == "" {
		http.NotFound(w, r)
		return
	}
	id := parts[0]
	ac, ok := p.view.(sdk.AdapterController)
	if !ok {
		writeJSONError(w, http.StatusNotImplemented, "adapter controller is not available")
		return
	}
	if len(parts) == 2 && r.Method == http.MethodPost {
		var err error
		switch parts[1] {
		case "start":
			err = ac.StartAdapter(r.Context(), id)
		case "stop":
			err = ac.StopAdapter(r.Context(), id)
		case "restart":
			err = ac.RestartAdapter(r.Context(), id)
		default:
			http.NotFound(w, r)
			return
		}
		if err != nil {
			p.logger.Warn("adapter action failed", "adapter", id, "action", parts[1], "error", err)
			writeJSONError(w, http.StatusBadRequest, err.Error())
			return
		}
		p.logger.Info("adapter action", "adapter", id, "action", parts[1])
		p.writeJSON(w, map[string]any{
			"ok":      true,
			"adapter": p.adapterStatus(id),
		})
		return
	}
	if len(parts) == 2 && parts[1] == "config" && (r.Method == http.MethodPut || r.Method == http.MethodPatch) {
		var patch map[string]any
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(&patch); err != nil {
			writeJSONError(w, http.StatusBadRequest, "invalid JSON body: "+err.Error())
			return
		}
		status, err := ac.UpdateAdapterConfig(r.Context(), id, patch)
		if err != nil {
			p.logger.Warn("adapter config update failed", "adapter", id, "error", err)
			writeJSONError(w, http.StatusBadRequest, err.Error())
			return
		}
		p.logger.Info("adapter config updated", "adapter", id, "state", status.State)
		p.writeJSON(w, status)
		return
	}
	http.NotFound(w, r)
}

func (p *Plugin) adapterStatus(id string) any {
	for _, st := range p.adapterStatuses() {
		if st.ID == id {
			return st
		}
	}
	return nil
}

func (p *Plugin) handleToolSchema(w http.ResponseWriter, r *http.Request) {
	name := r.URL.Query().Get("name")
	schema, ok := p.view.ToolSchema(name)
	if !ok {
		http.Error(w, "tool schema not found", http.StatusNotFound)
		return
	}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	_, _ = w.Write(schema)
}

func (p *Plugin) handleTraces(w http.ResponseWriter, r *http.Request) {
	limit := 20
	if v := r.URL.Query().Get("limit"); v != "" {
		if n, err := strconv.Atoi(v); err == nil && n > 0 && n <= 200 {
			limit = n
		}
	}
	p.writeJSON(w, p.view.RecentTraces(limit))
}

func (p *Plugin) handleMetrics(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "text/plain; version=0.0.4")
	metrics := p.view.Metrics()
	keys := make([]string, 0, len(metrics))
	for k := range metrics {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		_, _ = fmt.Fprintf(w, "%s %d\n", k, metrics[k])
	}
}

func (p *Plugin) writeJSON(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	if err := json.NewEncoder(w).Encode(v); err != nil {
		http.Error(w, fmt.Sprintf("encode: %v", err), http.StatusInternalServerError)
	}
}

func writeJSONError(w http.ResponseWriter, status int, msg string) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(map[string]string{"error": msg})
}

// Report 实现 sdk.Reporter。
func (p *Plugin) Report(ctx context.Context) sdk.ModuleReport {
	report := p.tracker.Report()
	p.mu.Lock()
	report.Details["addr"] = p.AddrLocked()
	report.Details["started"] = p.started
	p.mu.Unlock()
	report.Details["token_set"] = p.cfg.Token != ""
	return report
}

// AddrLocked 要求调用方已持有 p.mu。
func (p *Plugin) AddrLocked() string {
	if p.addr != "" {
		return p.addr
	}
	return p.cfg.Addr
}

func (p *Plugin) Manual() string { return manual }

var _ sdk.Plugin = (*Plugin)(nil)
var _ sdk.Reporter = (*Plugin)(nil)
var _ sdk.Starter = (*Plugin)(nil)
var _ sdk.Stopper = (*Plugin)(nil)
var _ sdk.HealthChecker = (*Plugin)(nil)
