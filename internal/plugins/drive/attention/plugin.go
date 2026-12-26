package attention

import (
	"context"
	"log/slog"
	"math/rand"
	"strings"

	"icarosu/internal/observe"
	"icarosu/internal/sdk"
)

type Config struct {
	Keywords          []string `json:"keywords"`
	RandomProbability float64  `json:"random_probability"`
}

type Plugin struct {
	cfg     Config
	logger  *slog.Logger
	tracker *observe.Tracker
}

// DefaultConfig 返回 drive.attention 的默认配置。
func DefaultConfig() Config {
	return Config{
		Keywords:          []string{"伊卡洛斯", "icarosu"},
		RandomProbability: 0.02,
	}
}

func New() sdk.Plugin {
	return &Plugin{cfg: DefaultConfig()}
}

// NewWithConfig 便于测试/显式配置。
func NewWithConfig(cfg Config, loggers ...*slog.Logger) sdk.Plugin {
	logger := slog.Default()
	if len(loggers) > 0 && loggers[0] != nil {
		logger = loggers[0]
	}
	logger = logger.With("module", "plugin", "plugin_id", "drive.attention")
	tracker := observe.New("drive.attention", "plugin")
	tracker.SetDetails(map[string]any{
		"keywords":           cfg.Keywords,
		"random_probability": cfg.RandomProbability,
	})
	return &Plugin{cfg: cfg, logger: logger, tracker: tracker}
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
		return p.decide(sdk.DecisionReply, "random", turn), nil
	}
	return p.decide(sdk.DecisionObserve, "not_addressed", turn), nil
}

func (p *Plugin) decide(kind sdk.DecisionKind, reason string, turn *sdk.Turn) sdk.Decision {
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
