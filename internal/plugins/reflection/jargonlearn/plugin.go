package jargonlearn

import (
	"context"
	"encoding/json"
	"log/slog"
	"strings"
	"sync"
	"time"

	"icarosu/internal/observe"
	"icarosu/internal/plugins/reflection/internal/async"
	"icarosu/internal/sdk"
)

type Config struct {
	SampleEvery int `json:"sample_every"`
	MaxTerms    int `json:"max_terms"`
}

type term struct {
	Term    string
	Meaning string
}

type Plugin struct {
	mu       sync.Mutex
	llm      sdk.LLM
	logger   *slog.Logger
	tracker  *observe.Tracker
	cfg      Config
	counts   map[sdk.ConversationID]int
	terms    map[sdk.ConversationID][]term
	inflight map[sdk.ConversationID]bool
	ctx      context.Context
	cancel   context.CancelFunc
	wg       async.Group
}

// DefaultConfig 返回 reflection.jargonlearn 的默认配置。
func DefaultConfig() Config {
	return Config{SampleEvery: 20, MaxTerms: 50}
}

func New() sdk.Plugin {
	return NewWithConfig(DefaultConfig(), nil, nil)
}

func NewWithConfig(cfg Config, llm sdk.LLM, logger *slog.Logger) sdk.Plugin {
	if logger == nil {
		logger = slog.Default()
	}
	logger = logger.With("module", "plugin", "plugin_id", "reflection.jargonlearn")
	if cfg.SampleEvery <= 0 {
		cfg.SampleEvery = 20
	}
	if cfg.MaxTerms <= 0 {
		cfg.MaxTerms = 50
	}
	p := &Plugin{
		llm:      llm,
		logger:   logger,
		tracker:  observe.New("reflection.jargonlearn", "plugin"),
		cfg:      cfg,
		counts:   make(map[sdk.ConversationID]int),
		terms:    make(map[sdk.ConversationID][]term),
		inflight: make(map[sdk.ConversationID]bool),
	}
	p.ctx, p.cancel = context.WithCancel(context.Background())
	return p
}

func (p *Plugin) ID() string { return "reflection.jargonlearn" }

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
	if text == "" || len([]rune(text)) > 50 {
		return
	}
	p.mu.Lock()
	p.counts[ev.Conversation.ID]++
	should := p.counts[ev.Conversation.ID]%p.cfg.SampleEvery == 0 && !p.inflight[ev.Conversation.ID]
	if should {
		p.inflight[ev.Conversation.ID] = true
	}
	p.mu.Unlock()
	if !should || p.llm == nil {
		if should {
			p.mu.Lock()
			delete(p.inflight, ev.Conversation.ID)
			p.mu.Unlock()
		}
		return
	}
	p.tracker.Inc("sampled", 1)
	p.tracker.Touch()
	if !p.wg.Go(func() { p.learn(ev.Conversation.ID, text) }) {
		p.mu.Lock()
		delete(p.inflight, ev.Conversation.ID)
		p.mu.Unlock()
	}
}

func (p *Plugin) learn(conv sdk.ConversationID, text string) {
	defer func() {
		p.mu.Lock()
		delete(p.inflight, conv)
		p.mu.Unlock()
	}()

	ctx, cancel := context.WithTimeout(p.ctx, 20*time.Second)
	defer cancel()
	prompt := "判断这句话里是否包含群聊黑话、缩写或内部梗。如果有，输出JSON：" + `{"term":"黑话","meaning":"含义"}` + "；如果没有，输出JSON：" + `{"term":"","meaning":""}` + "。只输出JSON，不要解释。句子：" + text
	out, err := p.llm.Chat(ctx, []sdk.Message{
		{Role: "system", Content: "你是群聊黑话识别助手。"},
		{Role: "user", Content: prompt},
	})
	if err != nil {
		p.tracker.Inc("learn_errors", 1)
		p.tracker.SetError(err)
		p.logger.Warn("jargon learn failed", "conversation_id", string(conv), "error", err)
		return
	}
	var result struct {
		Term    string `json:"term"`
		Meaning string `json:"meaning"`
	}
	if err := json.Unmarshal([]byte(cleanJSON(out)), &result); err != nil || result.Term == "" {
		return
	}
	p.mu.Lock()
	list := append(p.terms[conv], term{Term: result.Term, Meaning: result.Meaning})
	if len(list) > p.cfg.MaxTerms {
		list = list[len(list)-p.cfg.MaxTerms:]
	}
	p.terms[conv] = list
	p.mu.Unlock()
	p.tracker.Inc("learned", 1)
	p.tracker.Touch()
}

func (p *Plugin) Provide(ctx context.Context, turn *sdk.Turn) ([]sdk.ContextBlock, error) {
	p.tracker.Inc("provides", 1)
	p.tracker.Touch()
	p.mu.Lock()
	list := append([]term(nil), p.terms[turn.Event.Conversation.ID]...)
	p.mu.Unlock()
	if len(list) == 0 {
		return nil, nil
	}
	var lines []string
	for _, t := range list {
		lines = append(lines, "- "+t.Term+" = "+t.Meaning)
	}
	return []sdk.ContextBlock{{
		Source:   "jargon.learned",
		Role:     "system",
		Content:  "群内黑话/梗：\n" + strings.Join(lines, "\n"),
		Priority: 55,
	}}, nil
}

func (p *Plugin) Priority() int { return 70 }
func (p *Plugin) Budget() int   { return 200 }

func eventText(ev sdk.Event) string {
	var b strings.Builder
	for _, part := range ev.Parts {
		if part.Type == sdk.PartText {
			b.WriteString(part.Text)
		}
	}
	return strings.TrimSpace(b.String())
}

func cleanJSON(s string) string {
	s = strings.TrimSpace(s)
	s = strings.TrimPrefix(s, "\x60\x60\x60json")
	s = strings.TrimPrefix(s, "\x60\x60\x60")
	s = strings.TrimSuffix(s, "\x60\x60\x60")
	return strings.TrimSpace(s)
}

// Report 实现 sdk.Reporter。
func (p *Plugin) Report(ctx context.Context) sdk.ModuleReport {
	report := p.tracker.Report()
	p.mu.Lock()
	conversations := len(p.terms)
	items := 0
	for _, list := range p.terms {
		items += len(list)
	}
	p.mu.Unlock()
	report.Details = map[string]any{
		"conversations": conversations,
		"terms":         items,
		"sample_every":  p.cfg.SampleEvery,
	}
	return report
}

var _ sdk.Plugin = (*Plugin)(nil)
var _ sdk.Reporter = (*Plugin)(nil)
var _ sdk.Observer = (*Plugin)(nil)
var _ sdk.ContextProvider = (*Plugin)(nil)
var _ sdk.Stopper = (*Plugin)(nil)
