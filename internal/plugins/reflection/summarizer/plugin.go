package summarizer

import (
	"context"
	"log/slog"
	"strings"
	"sync"
	"time"

	"icarosu/internal/observe"
	"icarosu/internal/plugins/reflection/internal/async"
	"icarosu/internal/sdk"
)

type Config struct {
	Threshold  int `json:"threshold"`
	MaxHistory int `json:"max_history"`
}

type Plugin struct {
	mu        sync.Mutex
	llm       sdk.LLM
	logger    *slog.Logger
	tracker   *observe.Tracker
	cfg       Config
	history   map[sdk.ConversationID][]string
	summaries map[sdk.ConversationID]string
	inflight  map[sdk.ConversationID]bool
	ctx       context.Context
	cancel    context.CancelFunc
	wg        async.Group
}

// DefaultConfig 返回 reflection.summarizer 的默认配置。
func DefaultConfig() Config {
	return Config{Threshold: 50, MaxHistory: 100}
}

func New() sdk.Plugin { return NewWithConfig(DefaultConfig(), nil, nil) }

func NewWithConfig(cfg Config, llm sdk.LLM, logger *slog.Logger) sdk.Plugin {
	if logger == nil {
		logger = slog.Default()
	}
	logger = logger.With("module", "plugin", "plugin_id", "reflection.summarizer")
	if cfg.Threshold <= 0 {
		cfg.Threshold = 50
	}
	if cfg.MaxHistory <= 0 || cfg.MaxHistory < cfg.Threshold {
		cfg.MaxHistory = cfg.Threshold * 2
	}
	p := &Plugin{
		llm:       llm,
		logger:    logger,
		tracker:   observe.New("reflection.summarizer", "plugin"),
		cfg:       cfg,
		history:   make(map[sdk.ConversationID][]string),
		summaries: make(map[sdk.ConversationID]string),
		inflight:  make(map[sdk.ConversationID]bool),
	}
	p.ctx, p.cancel = context.WithCancel(context.Background())
	return p
}

func (p *Plugin) ID() string { return "reflection.summarizer" }

func (p *Plugin) Start(ctx context.Context) error { return nil }

func (p *Plugin) Stop(ctx context.Context) error {
	if p.cancel != nil {
		p.cancel()
	}
	return p.wg.Close(ctx)
}

func (p *Plugin) Health(ctx context.Context) sdk.Health { return sdk.Healthy() }

func (p *Plugin) Observe(ctx context.Context, ev sdk.Event) {
	if ev.Kind != "message.created" {
		return
	}
	text := eventText(ev)
	if text == "" {
		return
	}
	p.tracker.Inc("observed", 1)
	p.tracker.Touch()
	p.mu.Lock()
	list := append(p.history[ev.Conversation.ID], text)
	if len(list) > p.cfg.MaxHistory {
		list = list[len(list)-p.cfg.MaxHistory:]
	}
	p.history[ev.Conversation.ID] = list
	if len(list) < p.cfg.Threshold || p.inflight[ev.Conversation.ID] {
		p.mu.Unlock()
		return
	}
	snapshot := append([]string(nil), list...)
	p.inflight[ev.Conversation.ID] = true
	p.mu.Unlock()

	if p.llm == nil {
		p.mu.Lock()
		delete(p.inflight, ev.Conversation.ID)
		p.mu.Unlock()
		return
	}
	p.tracker.Inc("summarize_started", 1)
	if !p.wg.Go(func() { p.summarize(ev.Conversation.ID, ev.Conversation.Kind, snapshot) }) {
		p.mu.Lock()
		delete(p.inflight, ev.Conversation.ID)
		p.mu.Unlock()
	}
}

func (p *Plugin) summarize(conv sdk.ConversationID, kind string, lines []string) {
	defer func() {
		p.mu.Lock()
		delete(p.inflight, conv)
		p.mu.Unlock()
	}()
	ctx, cancel := context.WithTimeout(p.ctx, 20*time.Second)
	defer cancel()

	systemPrompt := "你是对话总结助手。用简洁中文总结核心内容、关键信息和人物关系，不超过 200 字。"
	if kind == "group" {
		systemPrompt = "你是群聊总结助手。用简洁中文总结核心话题、关键信息和人物关系，不超过 200 字。"
	}
	messages := []sdk.Message{
		{Role: "system", Content: systemPrompt},
		{Role: "user", Content: strings.Join(lines, "\n")},
	}
	summary, err := p.llm.Chat(ctx, messages)
	if err != nil {
		p.tracker.Inc("summarize_errors", 1)
		p.tracker.SetError(err)
		p.logger.Warn("summarize failed", "conversation_id", string(conv), "error", err)
	} else if strings.TrimSpace(summary) != "" {
		p.tracker.Inc("summaries", 1)
		p.tracker.Touch()
		p.mu.Lock()
		p.summaries[conv] = strings.TrimSpace(summary)
		if history := p.history[conv]; len(history) >= len(lines) {
			p.history[conv] = append([]string(nil), history[len(lines):]...)
		} else {
			p.history[conv] = nil
		}
		p.mu.Unlock()
	}
}

func (p *Plugin) Provide(ctx context.Context, turn *sdk.Turn) ([]sdk.ContextBlock, error) {
	p.tracker.Inc("provides", 1)
	p.tracker.Touch()
	p.mu.Lock()
	summary := p.summaries[turn.Event.Conversation.ID]
	p.mu.Unlock()
	if summary == "" {
		return nil, nil
	}
	label := "对话总结："
	if turn.Event.Conversation.Kind == "group" {
		label = "群聊总结："
	}
	return []sdk.ContextBlock{{
		Source:   "memory.summary",
		Role:     "system",
		Content:  label + summary,
		Priority: 40,
	}}, nil
}

func (p *Plugin) Priority() int { return 60 }
func (p *Plugin) Budget() int   { return 300 }

func eventText(ev sdk.Event) string {
	var b strings.Builder
	for _, part := range ev.Parts {
		if part.Type == sdk.PartText {
			b.WriteString(part.Text)
		}
	}
	return strings.TrimSpace(b.String())
}

// Report 实现 sdk.Reporter。
func (p *Plugin) Report(ctx context.Context) sdk.ModuleReport {
	report := p.tracker.Report()
	p.mu.Lock()
	report.Details = map[string]any{
		"conversations": len(p.history),
		"summaries":     len(p.summaries),
		"threshold":     p.cfg.Threshold,
		"max_history":   p.cfg.MaxHistory,
	}
	p.mu.Unlock()
	return report
}

var _ sdk.Plugin = (*Plugin)(nil)
var _ sdk.Reporter = (*Plugin)(nil)
var _ sdk.Observer = (*Plugin)(nil)
var _ sdk.ContextProvider = (*Plugin)(nil)
var _ sdk.Stopper = (*Plugin)(nil)
