// Package runtime 负责把配置、内核、插件与适配器装配成可嵌入的运行时。
// CLI、未来的 WebUI 与 GUI 都通过同一套 Runtime 接口启动、处理事件与调用 Ask。
package runtime

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"strings"
	"sync"
	"time"

	"icarosu/bundles/standard"
	"icarosu/internal/config"
	"icarosu/internal/kernel"
	"icarosu/internal/llm"
	"icarosu/internal/logger"
	"icarosu/internal/meme"
	"icarosu/internal/plugins/adapter/local"
	"icarosu/internal/plugins/adapter/onebot"
	attention "icarosu/internal/plugins/drive/attention"
	emotion "icarosu/internal/plugins/drive/emotion"
	respond "icarosu/internal/plugins/drive/respond"
	filter "icarosu/internal/plugins/governance/filter"
	safety "icarosu/internal/plugins/governance/safety"
	adminplugin "icarosu/internal/plugins/interface/admin"
	webuiplugin "icarosu/internal/plugins/interface/webui"
	tiered "icarosu/internal/plugins/memory/tiered"
	persona "icarosu/internal/plugins/persona/default"
	jargonlearn "icarosu/internal/plugins/reflection/jargonlearn"
	learning "icarosu/internal/plugins/reflection/learning"
	membersync "icarosu/internal/plugins/reflection/membersync"
	replylog "icarosu/internal/plugins/reflection/replylog"
	steal "icarosu/internal/plugins/reflection/steal"
	stylelearn "icarosu/internal/plugins/reflection/stylelearn"
	summarizer "icarosu/internal/plugins/reflection/summarizer"
	"icarosu/internal/sdk"
	"icarosu/internal/store"
	"icarosu/internal/vlm"
)

// AdapterMode 选择平台适配器。
type AdapterMode string

const (
	AdapterLocal AdapterMode = "local"
	AdapterNone  AdapterMode = "none"
)

// Options 是 Runtime 的装配选项。
type Options struct {
	Adapter AdapterMode
	WebUI   bool
	In      io.Reader
	Out     io.Writer
	Logger  *slog.Logger
	// Clock 是可注入时钟；未设置时内核、情绪与记忆插件使用真实时间。
	Clock sdk.Clock
	// LogWriter 在 Logger 为空时用于创建运行时日志（文本输出到此 writer，同时写入内存缓冲）。
	LogWriter io.Writer
	// ConfigPath 是 core.yaml 路径；WebUI 修改适配器配置时写回该文件。
	ConfigPath string
}

// AskResult 是一次 Ask 调用的结构化结果。
type AskResult struct {
	Text     string       `json:"text"`
	Decision sdk.Decision `json:"decision"`
	TurnID   sdk.TurnID   `json:"turn_id"`
}

// Runtime 是可嵌入的 Icarosu 运行时。
type Runtime struct {
	cfg          *config.Config
	opts         Options
	logger       *slog.Logger
	logs         *logger.Buffer
	kernel       *kernel.Kernel
	store        *store.Store
	localAdapter *local.Plugin
	onebot       *onebot.Plugin
	webuiPlugin  *webuiplugin.Plugin
	webui        webuiplugin.Config
	adapters     *adapterManager
	view         *adminView

	started bool
	mu      sync.Mutex
	seq     uint64
}

// New 根据配置装配 LLM/VLM、存储、标准插件包、适配器与可选 WebUI。
func New(cfg *config.Config, opts Options) (*Runtime, error) {
	if cfg == nil {
		return nil, fmt.Errorf("config is nil")
	}
	if err := cfg.Validate(); err != nil {
		return nil, err
	}
	if opts.Adapter == "" {
		if opts.WebUI {
			// serve 形态：WebUI 管理适配器，不默认装配本地 stdin/stdout 适配器。
			opts.Adapter = AdapterNone
		} else {
			opts.Adapter = AdapterLocal
		}
	}
	switch opts.Adapter {
	case AdapterLocal, AdapterNone:
	default:
		return nil, fmt.Errorf("unsupported adapter mode %q", opts.Adapter)
	}
	log := opts.Logger
	var logBuf *logger.Buffer
	if log == nil {
		log, logBuf = logger.NewRuntime(cfg.Log.Level, opts.LogWriter, 2000)
	}
	runtimeLog := logger.WithModule(log, "runtime")
	runtimeLog.Info("config loaded", "version", cfg.Version, "provider", cfg.LLM.Provider, "model", cfg.LLM.Model, "log_level", cfg.Log.Level)
	runtimeLog.Info("runtime initializing", "adapter_mode", string(opts.Adapter), "webui", opts.WebUI)
	if opts.Out == nil {
		opts.Out = io.Discard
	}
	if opts.In == nil {
		opts.In = strings.NewReader("")
	}

	rawLLM := llm.NewClient(llm.Config{
		Provider:    cfg.LLM.Provider,
		BaseURL:     cfg.LLM.BaseURL,
		APIKey:      cfg.LLM.APIKey,
		Model:       cfg.LLM.Model,
		Temperature: cfg.LLM.Temperature,
		MaxTokens:   cfg.LLM.MaxTokens,
		Timeout:     time.Duration(cfg.LLM.TimeoutSeconds) * time.Second,
		LogCache:    cfg.LLM.LogCache,
	}, log)
	llmClient := llm.NewSDKClient(rawLLM)

	var vision sdk.Vision
	var rawVLM *vlm.Client
	if cfg.VLM.BaseURL != "" && cfg.VLM.Model != "" {
		rawVLM = vlm.NewClient(vlm.Config{
			BaseURL: cfg.VLM.BaseURL,
			APIKey:  cfg.VLM.APIKey,
			Model:   cfg.VLM.Model,
			Prompt:  cfg.VLM.Prompt,
			Timeout: time.Duration(cfg.VLM.TimeoutSeconds) * time.Second,
		}, log)
		vision = vlm.NewSDKVision(rawVLM)
	}

	var adapterPlugin sdk.Plugin
	var members sdk.MemberDirectory
	var localAdapter *local.Plugin
	var onebotPlugin *onebot.Plugin
	if opts.Adapter == AdapterLocal {
		localAdapter = local.NewWithIO(opts.In, opts.Out, log)
		adapterPlugin = localAdapter
	}
	if opts.WebUI {
		onebotCfg := onebot.DefaultConfig()
		if _, err := cfg.Plugin("adapter.onebot", &onebotCfg); err != nil {
			return nil, err
		}
		if strings.TrimSpace(onebotCfg.WSURL) == "" {
			return nil, fmt.Errorf("adapter.onebot.ws_url must not be empty")
		}
		onebotPlugin = onebot.NewPluginWithConfig(onebotCfg, log)
		if adapterPlugin == nil {
			adapterPlugin = onebotPlugin
		} else {
			return nil, fmt.Errorf("adapter mode %q cannot be combined with WebUI adapter management", opts.Adapter)
		}
		members = onebotPlugin.Adapter().(sdk.MemberDirectory)
	}

	personaCfg := persona.DefaultConfig()
	if _, err := cfg.Plugin("persona.default", &personaCfg); err != nil {
		return nil, err
	}
	attentionCfg := attention.DefaultConfig()
	if _, err := cfg.Plugin("drive.attention", &attentionCfg); err != nil {
		return nil, err
	}
	emotionCfg := emotion.DefaultConfig()
	if _, err := cfg.Plugin("drive.emotion", &emotionCfg); err != nil {
		return nil, err
	}
	respondCfg := respond.DefaultConfig()
	if _, err := cfg.Plugin("drive.respond", &respondCfg); err != nil {
		return nil, err
	}
	filterCfg := filter.DefaultConfig()
	if _, err := cfg.Plugin("governance.filter", &filterCfg); err != nil {
		return nil, err
	}
	safetyCfg := safety.DefaultConfig()
	if _, err := cfg.Plugin("governance.safety", &safetyCfg); err != nil {
		return nil, err
	}
	summarizerCfg := summarizer.DefaultConfig()
	if _, err := cfg.Plugin("reflection.summarizer", &summarizerCfg); err != nil {
		return nil, err
	}
	stylelearnCfg := stylelearn.DefaultConfig()
	if _, err := cfg.Plugin("reflection.stylelearn", &stylelearnCfg); err != nil {
		return nil, err
	}
	jargonlearnCfg := jargonlearn.DefaultConfig()
	if _, err := cfg.Plugin("reflection.jargonlearn", &jargonlearnCfg); err != nil {
		return nil, err
	}
	membersyncCfg := membersync.DefaultConfig()
	if _, err := cfg.Plugin("reflection.membersync", &membersyncCfg); err != nil {
		return nil, err
	}
	stealCfg := steal.DefaultConfig()
	if _, err := cfg.Plugin("reflection.steal", &stealCfg); err != nil {
		return nil, err
	}
	tieredCfg := tiered.DefaultConfig()
	if _, err := cfg.Plugin("memory.tiered", &tieredCfg); err != nil {
		return nil, err
	}
	learningCfg := learning.DefaultConfig()
	if _, err := cfg.Plugin("reflection.learning", &learningCfg); err != nil {
		return nil, err
	}
	replylogCfg := replylog.DefaultConfig()
	if _, err := cfg.Plugin("reflection.replylog", &replylogCfg); err != nil {
		return nil, err
	}
	webuiCfg := webuiplugin.DefaultConfig()
	if _, err := cfg.Plugin("interface.webui", &webuiCfg); err != nil {
		return nil, err
	}

	var memes sdk.MemeStore
	var rawMemes *meme.Store
	if vision != nil {
		memeStore, err := meme.Open(stealCfg.Directory)
		if err != nil {
			log.Warn("open meme store failed, steal disabled", "error", err)
		} else {
			memes = memeStore
			rawMemes = memeStore
		}
	}

	var st *store.Store
	if cfg.Store.DSN != "" {
		opened, err := store.Open(cfg.Store)
		if err != nil {
			log.Warn("open store failed; tiered memory/learning disabled", "error", err)
		} else {
			st = opened
		}
	}

	k := kernel.New(kernel.Options{
		Logger:           log,
		Clock:            opts.Clock,
		LLM:              llmClient,
		Timeout:          20 * time.Second,
		SchedulerWorkers: cfg.Queue.Workers,
		SchedulerBuffer:  cfg.Queue.Buffer,
		MaxContextTokens: cfg.Context.MaxTokens,
	})

	deps := standard.Deps{
		LLM:         llmClient,
		Clock:       opts.Clock,
		Logger:      log,
		Members:     members,
		Vision:      vision,
		Memes:       memes,
		Runner:      k.Runner(),
		Agent:       k.Agent(),
		Emitter:     k.Emitter(),
		Persona:     personaCfg,
		Attention:   attentionCfg,
		Emotion:     emotionCfg,
		Respond:     respondCfg,
		Filter:      filterCfg,
		Safety:      safetyCfg,
		Summarizer:  summarizerCfg,
		Stylelearn:  stylelearnCfg,
		Jargonlearn: jargonlearnCfg,
		Membersync:  membersyncCfg,
		Steal:       stealCfg,
		Tiered:      tieredCfg,
		Learning:    learningCfg,
		Replylog:    replylogCfg,
	}
	if st != nil {
		deps.Store = st
		deps.Learn = st
		deps.EmotionStore = st
	}

	var adapterMgr *adapterManager
	if opts.WebUI && onebotPlugin != nil {
		adapterMgr = newAdapterManager(opts.ConfigPath, runtimeLog, onebotPlugin)
	}
	view := &adminView{
		kernel:   k,
		llm:      rawLLM,
		vlm:      rawVLM,
		store:    st,
		memes:    rawMemes,
		logs:     logBuf,
		adapters: adapterMgr,
	}

	plugins := standard.Build(deps)
	view.bindCognitiveProviders(plugins)
	plugins = append(plugins, adminplugin.New(view, log))
	if adapterPlugin != nil {
		plugins = append(plugins, adapterPlugin)
	}
	var webuiPlugin *webuiplugin.Plugin
	if opts.WebUI {
		webuiPlugin = webuiplugin.NewWithConfig(view, webuiCfg, log).(*webuiplugin.Plugin)
		plugins = append(plugins, webuiPlugin)
	}

	if err := k.Register(plugins...); err != nil {
		if st != nil {
			_ = st.Close()
		}
		return nil, fmt.Errorf("register plugins: %w", err)
	}

	return &Runtime{
		cfg:          cfg,
		opts:         opts,
		logger:       log,
		logs:         logBuf,
		kernel:       k,
		store:        st,
		localAdapter: localAdapter,
		onebot:       onebotPlugin,
		webuiPlugin:  webuiPlugin,
		webui:        webuiCfg,
		adapters:     adapterMgr,
		view:         view,
	}, nil
}

// Start 启动内核与已装配的适配器。
func (r *Runtime) Start(ctx context.Context) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.started {
		return nil
	}
	if err := r.kernel.Start(ctx); err != nil {
		r.logger.With("module", "runtime").Error("runtime start failed", "error", err)
		return err
	}
	r.started = true
	r.logger.With("module", "runtime").Info("runtime started", "adapter_mode", string(r.opts.Adapter), "webui", r.opts.WebUI, "webui_addr", r.WebUIAddr())
	return nil
}

// Stop 停止内核并关闭长期存储。可安全重复调用。
func (r *Runtime) Stop(ctx context.Context) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if !r.started {
		if r.store != nil {
			_ = r.store.Close()
			r.store = nil
		}
		return nil
	}
	r.logger.With("module", "runtime").Info("runtime stopping")
	err := r.kernel.Stop(ctx)
	r.started = false
	if r.store != nil {
		if closeErr := r.store.Close(); err == nil {
			err = closeErr
		}
		r.store = nil
	}
	if r.view != nil {
		r.view.store = nil
	}
	if err != nil {
		r.logger.With("module", "runtime").Warn("runtime stopped with error", "error", err)
	} else {
		r.logger.With("module", "runtime").Info("runtime stopped")
	}
	return err
}

// WebUIAddr 返回 WebUI 实际监听地址；未启用 WebUI 时返回空字符串。
func (r *Runtime) WebUIAddr() string {
	if r.webuiPlugin == nil {
		return ""
	}
	return r.webuiPlugin.Addr()
}

// Logs 返回运行时内存日志缓冲（可能为 nil）。
func (r *Runtime) Logs() *logger.Buffer { return r.logs }

// Logger 返回运行时使用的 logger。
func (r *Runtime) Logger() *slog.Logger { return r.logger }

// ModuleReports 返回内核、服务、插件与适配器的运行上报。
func (r *Runtime) ModuleReports(ctx context.Context) []sdk.ModuleReport {
	if r.view == nil {
		return nil
	}
	return r.view.ModuleReports(ctx)
}

// AdapterStatuses 返回运行时适配器状态。
func (r *Runtime) AdapterStatuses() []sdk.AdapterStatus {
	if r.view == nil {
		return nil
	}
	return r.view.AdapterStatuses()
}

// Kernel 返回底层内核，便于嵌入方读取 Trace、健康状态或扩展插件。
func (r *Runtime) Kernel() *kernel.Kernel { return r.kernel }

// Config 返回运行时使用的配置。
func (r *Runtime) Config() *config.Config { return r.cfg }

// LocalAdapter 返回本地适配器（仅在 AdapterLocal 模式下非 nil），用于等待输入结束。
func (r *Runtime) LocalAdapter() *local.Plugin { return r.localAdapter }

// HandleEvent 直接向内核提交一个事件并返回回合结果。
func (r *Runtime) HandleEvent(ctx context.Context, ev sdk.Event) (sdk.TurnResult, error) {
	return r.kernel.HandleEvent(ctx, ev)
}

// Ask 以本地用户身份提交一条文本消息并返回回复文本与决策信息。
// 适合 CLI ask 命令以及未来 WebUI/GUI 的直接调用。
func (r *Runtime) Ask(ctx context.Context, text string) (AskResult, error) {
	text = strings.TrimSpace(text)
	if text == "" {
		return AskResult{}, fmt.Errorf("ask text must not be empty")
	}
	r.mu.Lock()
	r.seq++
	seq := r.seq
	r.mu.Unlock()

	ev := sdk.Event{
		ID:         sdk.EventID(fmt.Sprintf("ask:%d:%d", time.Now().UnixNano(), seq)),
		Kind:       "message.created",
		OccurredAt: time.Now(),
		Source:     sdk.SourceRef{AdapterID: local.AdapterID, Platform: "local"},
		Conversation: sdk.Conversation{
			ID:        local.ConvID,
			AdapterID: local.AdapterID,
			Kind:      "local",
			Title:     "本地",
		},
		Actor: sdk.Actor{ID: local.UserID, Name: "本地用户", IsAdmin: true},
		Self:  local.SelfID,
		Parts: []sdk.Part{{Type: sdk.PartText, Text: text}},
	}
	res, err := r.kernel.HandleEvent(ctx, ev)
	if err != nil {
		return AskResult{TurnID: res.TurnID, Decision: res.Decision}, err
	}
	return AskResult{
		Text:     replyText(res.Actions),
		Decision: res.Decision,
		TurnID:   res.TurnID,
	}, nil
}

func replyText(actions []sdk.Action) string {
	var lines []string
	for _, action := range actions {
		if action.Silent {
			continue
		}
		for _, part := range action.Parts {
			if part.Type == sdk.PartText && part.Text != "" {
				lines = append(lines, part.Text)
			}
		}
	}
	return strings.Join(lines, "\n")
}
