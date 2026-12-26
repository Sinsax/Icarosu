package respond

import (
	"context"
	"log/slog"
	"strconv"
	"strings"
	"sync"
	"time"

	"icarosu/internal/observe"
	"icarosu/internal/sdk"
)

// Config 控制拖延与深度思考的触发条件。
type Config struct {
	StallEnabled  bool   `json:"stall_enabled"`
	MinRunes      int    `json:"min_runes"`
	StallReply    string `json:"stall_reply"`
	MaxDeepRounds int    `json:"max_deep_rounds"`
	DeepPrompt    string `json:"deep_prompt"`
}

// DefaultConfig 返回 drive.respond 的默认配置。
func DefaultConfig() Config {
	return Config{
		StallEnabled:  true,
		MinRunes:      40,
		StallReply:    "嗯……我想一下",
		MaxDeepRounds: 3,
		DeepPrompt:    "请认真思考后给出简洁、准确的回答，不要暴露思考过程。",
	}
}

type Plugin struct {
	cfg     Config
	agent   sdk.Agent
	emitter sdk.Emitter
	logger  *slog.Logger
	tracker *observe.Tracker

	mu  sync.Mutex
	gen map[sdk.ConversationID]uint64
	seq uint64
}

func New() sdk.Plugin {
	return NewWithDeps(DefaultConfig(), nil, nil, nil)
}

func NewWithDeps(cfg Config, agent sdk.Agent, emitter sdk.Emitter, logger *slog.Logger) sdk.Plugin {
	if logger == nil {
		logger = slog.Default()
	}
	logger = logger.With("module", "plugin", "plugin_id", "drive.respond")
	if cfg.MinRunes <= 0 {
		cfg.MinRunes = 40
	}
	if cfg.MaxDeepRounds <= 0 {
		cfg.MaxDeepRounds = 3
	}
	if cfg.StallReply == "" {
		cfg.StallReply = DefaultConfig().StallReply
	}
	return &Plugin{
		cfg:     cfg,
		agent:   agent,
		emitter: emitter,
		logger:  logger,
		tracker: observe.New("drive.respond", "plugin"),
		gen:     make(map[sdk.ConversationID]uint64),
	}
}

func (p *Plugin) ID() string { return "drive.respond" }

func (p *Plugin) Respond(ctx context.Context, turn *sdk.Turn) (string, error) {
	p.tracker.Inc("requests", 1)
	p.tracker.Touch()
	ev := turn.Event
	if ev.Kind == "agent.result" {
		p.tracker.Inc("deep_results", 1)
		if text := strings.TrimSpace(eventText(ev)); text != "" {
			return text, nil
		}
		p.tracker.Inc("fallback", 1)
		return "", sdk.ErrResponderFallback
	}
	if p.agent == nil || p.emitter == nil {
		p.tracker.Inc("fallback", 1)
		return "", sdk.ErrResponderFallback
	}

	conv := ev.Conversation.ID
	p.mu.Lock()
	p.seq++
	gen := p.seq
	p.gen[conv] = gen
	p.mu.Unlock()

	text := eventText(ev)
	hard := p.cfg.StallEnabled && (len([]rune(text)) >= p.cfg.MinRunes || isAtBot(ev))
	if !hard {
		p.tracker.Inc("passthrough", 1)
		return "", sdk.ErrResponderFallback
	}
	p.tracker.Inc("stall_replies", 1)
	p.tracker.Inc("deep_started", 1)
	p.logger.Debug("deep reply started", "turn_id", string(turn.ID), "conversation_id", string(conv))

	// 先给出一句短反应，同时后台深度思考；结果通过事件回投。
	messages := p.deepMessages(turn, text)
	p.agent.Go(ctx, sdk.AgentRequest{
		Name:         "deep_reply",
		Conversation: ev.Conversation,
		Actor:        ev.Actor,
		ParentTurn:   turn.ID,
		CancelKey:    string(conv),
		Messages:     messages,
		MaxRounds:    p.cfg.MaxDeepRounds,
		Deadline:     60 * time.Second,
	}, func(res sdk.AgentResult) {
		if res.Err != nil {
			p.tracker.Inc("deep_errors", 1)
			p.tracker.SetError(res.Err)
			p.logger.Warn("deep reply failed", "conversation_id", string(conv), "error", res.Err)
			return
		}
		p.mu.Lock()
		current := p.gen[conv]
		p.mu.Unlock()
		if current != gen {
			p.tracker.Inc("stale_dropped", 1)
			return // 会话已有新消息，丢弃过期结果
		}
		out := strings.TrimSpace(res.Text)
		if out == "" {
			return
		}
		ev := sdk.Event{
			ID:           sdk.EventID("agent:" + string(conv) + ":" + string(turn.ID)),
			Kind:         "agent.result",
			OccurredAt:   time.Now(),
			Source:       ev.Source,
			Conversation: ev.Conversation,
			Actor:        ev.Actor,
			Self:         ev.Self,
			Parts:        []sdk.Part{{Type: sdk.PartText, Text: out}},
			Meta: map[string]string{
				"parent_turn": string(turn.ID),
				"agent":       "deep_reply",
				"gen":         strconv.FormatUint(gen, 10),
			},
		}
		if err := p.emitter.Emit(context.Background(), ev); err != nil {
			p.tracker.Inc("deep_errors", 1)
			p.tracker.SetError(err)
			p.logger.Warn("emit agent.result failed", "conversation_id", string(conv), "error", err)
		}
	})

	return p.cfg.StallReply, nil
}

func (p *Plugin) deepMessages(turn *sdk.Turn, text string) []sdk.Message {
	messages := make([]sdk.Message, 0, len(turn.Blocks)+2)
	for _, b := range turn.Blocks {
		role := b.Role
		if role == "" {
			role = "system"
		}
		messages = append(messages, sdk.Message{Role: role, Content: b.Content})
	}
	messages = append(messages,
		sdk.Message{Role: "system", Content: p.cfg.DeepPrompt},
		sdk.Message{Role: "user", Content: text},
	)
	return messages
}

func isAtBot(ev sdk.Event) bool {
	for _, m := range ev.Mentions {
		if m == ev.Self {
			return true
		}
	}
	return false
}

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
func (p *Plugin) Report(ctx context.Context) sdk.ModuleReport { return p.tracker.Report() }

var _ sdk.Plugin = (*Plugin)(nil)
var _ sdk.Reporter = (*Plugin)(nil)
var _ sdk.Responder = (*Plugin)(nil)
