package attention

import (
	"context"
	"log/slog"
	"math/rand"
	"strings"
	"sync"
	"time"

	"icarosu/internal/observe"
	"icarosu/internal/sdk"
)

type Config struct {
	Keywords              []string `json:"keywords"`
	RandomProbability     float64  `json:"random_probability"`
	RandomCooldownSeconds int      `json:"random_cooldown_seconds"`
}

type Plugin struct {
	cfg     Config
	clock   sdk.Clock
	logger  *slog.Logger
	tracker *observe.Tracker

	mu        sync.Mutex
	lastReply map[sdk.ConversationID]time.Time
}

// DefaultConfig 返回 drive.attention 的默认配置。
func DefaultConfig() Config {
	return Config{
		Keywords:              []string{"伊卡洛斯", "icarosu"},
		RandomProbability:     0.02,
		RandomCooldownSeconds: 60,
	}
}

type realClock struct{}

func (realClock) Now() time.Time { return time.Now() }

func New() sdk.Plugin {
	return &Plugin{cfg: DefaultConfig()}
}

// NewWithConfig 便于测试/显式配置。
func NewWithConfig(cfg Config, loggers ...*slog.Logger) sdk.Plugin {
	return NewWithClock(cfg, nil, loggers...)
}

// NewWithClock 允许注入时钟（测试用）。
func NewWithClock(cfg Config, clock sdk.Clock, loggers ...*slog.Logger) sdk.Plugin {
	logger := slog.Default()
	if len(loggers) > 0 && loggers[0] != nil {
		logger = loggers[0]
	}
	if clock == nil {
		clock = realClock{}
	}
	logger = logger.With("module", "plugin", "plugin_id", "drive.attention")
	tracker := observe.New("drive.attention", "plugin")
	tracker.SetDetails(map[string]any{
		"keywords":                cfg.Keywords,
		"random_probability":      cfg.RandomProbability,
		"random_cooldown_seconds": cfg.RandomCooldownSeconds,
	})
	return &Plugin{cfg: cfg, clock: clock, logger: logger, tracker: tracker, lastReply: make(map[sdk.ConversationID]time.Time)}
}

func (p *Plugin) ID() string { return "drive.attention" }

func (p *Plugin) Decide(ctx context.Context, turn *sdk.Turn) (sdk.Decision, error) {
	ev := turn.Event
	if ev.Kind == "agent.result" {
		return p.decide(sdk.DecisionReply, "agent_result", turn), nil
	}
	if ev.Kind != "message.created" {
		return p.decide(sdk.DecisionObserve, "non_message", turn), nil
	}
	if ev.Conversation.Kind == "private" || ev.Conversation.Kind == "local" {
		return p.decide(sdk.DecisionReply, ev.Conversation.Kind, turn), nil
	}
	for _, m := range ev.Mentions {
		if m == ev.Self {
			return p.decide(sdk.DecisionReply, "at_bot", turn), nil
		}
	}
	text := eventText(ev)
	for _, k := range p.cfg.Keywords {
		if k != "" && strings.Contains(text, k) {
			return p.decide(sdk.DecisionReply, "keyword", turn), nil
		}
	}
	if p.cfg.RandomProbability > 0 && rand.Float64() < p.cfg.RandomProbability {
		if deferral := p.cooldownDeferral(ev.Conversation.ID); deferral != nil {
			p.tracker.Inc("cooldown_deferred", 1)
			p.tracker.Touch()
			p.tracker.SetDetail("last_decision", string(sdk.DecisionDefer))
			p.tracker.SetDetail("last_reason", "random_cooldown")
			return sdk.Decision{Kind: sdk.DecisionDefer, Reason: "random_cooldown", Defer: deferral}, nil
		}
		return p.decide(sdk.DecisionReply, "random", turn), nil
	}
	return p.decide(sdk.DecisionObserve, "not_addressed", turn), nil
}

// cooldownDeferral 在会话冷却期内返回延迟决策；冷却结束时返回 nil。
func (p *Plugin) cooldownDeferral(conv sdk.ConversationID) *sdk.Deferral {
	cooldown := time.Duration(p.cfg.RandomCooldownSeconds) * time.Second
	if cooldown <= 0 {
		return nil
	}
	p.mu.Lock()
	last, ok := p.lastReply[conv]
	p.mu.Unlock()
	if !ok {
		return nil
	}
	remaining := cooldown - p.clock.Now().Sub(last)
	if remaining <= 0 {
		return nil
	}
	return &sdk.Deferral{After: remaining, Reason: "random_cooldown", MaxAttempts: 1}
}

func (p *Plugin) decide(kind sdk.DecisionKind, reason string, turn *sdk.Turn) sdk.Decision {
	if kind == sdk.DecisionReply && turn != nil && turn.Event.Conversation.Kind == "group" {
		p.mu.Lock()
		p.lastReply[turn.Event.Conversation.ID] = p.clock.Now()
		p.mu.Unlock()
	}
	p.tracker.Inc("decisions", 1)
	if kind == sdk.DecisionReply {
		p.tracker.Inc("reply", 1)
	} else {
		p.tracker.Inc("observe", 1)
	}
	p.tracker.Inc("reason_"+reason, 1)
	p.tracker.Touch()
	p.tracker.SetDetail("last_decision", string(kind))
	p.tracker.SetDetail("last_reason", reason)
	if turn != nil {
		p.logger.Debug("attention decision", "turn_id", string(turn.ID), "decision", string(kind), "reason", reason, "conversation_id", string(turn.Event.Conversation.ID))
	}
	return sdk.Decision{Kind: kind, Reason: reason}
}

// Report 实现 sdk.Reporter。
func (p *Plugin) Report(ctx context.Context) sdk.ModuleReport { return p.tracker.Report() }

func eventText(ev sdk.Event) string {
	var b strings.Builder
	for _, part := range ev.Parts {
		if part.Type == sdk.PartText {
			b.WriteString(part.Text)
		}
	}
	return strings.TrimSpace(b.String())
}

var _ sdk.Plugin = (*Plugin)(nil)
var _ sdk.Decider = (*Plugin)(nil)
var _ sdk.Reporter = (*Plugin)(nil)
