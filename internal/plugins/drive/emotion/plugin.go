package emotion

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"time"

	"icarosu/internal/observe"
	"icarosu/internal/sdk"
)

// Config 控制情绪快慢轨与工具排序。
type Config struct {
	FastTrack     bool              `json:"fast_track"`
	PositiveWords []string          `json:"positive_words"`
	NegativeWords []string          `json:"negative_words"`
	StylePrefix   string            `json:"style_prefix"`
	ToolAffinity  map[string]string `json:"tool_affinity"` // 工具名 -> 情绪标签
}

// DefaultConfig 返回 drive.emotion 的默认配置。
func DefaultConfig() Config {
	return Config{
		FastTrack:     true,
		PositiveWords: []string{"哈哈", "谢谢", "喜欢", "棒", "可爱", "好耶"},
		NegativeWords: []string{"烦", "生气", "讨厌", "难过", "垃圾", "滚"},
		StylePrefix:   "当前情绪：",
	}
}

type Plugin struct {
	cfg     Config
	llm     sdk.LLM
	runner  sdk.Runner
	emitter sdk.Emitter
	logger  *slog.Logger
	tracker *observe.Tracker

	mu     sync.Mutex
	states map[sdk.ConversationID]sdk.EmotionState
}

func New() sdk.Plugin {
	return NewWithDeps(DefaultConfig(), nil, nil, nil, nil)
}

func NewWithDeps(cfg Config, llm sdk.LLM, runner sdk.Runner, emitter sdk.Emitter, logger *slog.Logger) sdk.Plugin {
	if logger == nil {
		logger = slog.Default()
	}
	logger = logger.With("module", "plugin", "plugin_id", "drive.emotion")
	if len(cfg.PositiveWords) == 0 {
		cfg.PositiveWords = DefaultConfig().PositiveWords
	}
	if len(cfg.NegativeWords) == 0 {
		cfg.NegativeWords = DefaultConfig().NegativeWords
	}
	if cfg.StylePrefix == "" {
		cfg.StylePrefix = DefaultConfig().StylePrefix
	}
	return &Plugin{
		cfg:     cfg,
		llm:     llm,
		runner:  runner,
		emitter: emitter,
		logger:  logger,
		tracker: observe.New("drive.emotion", "plugin"),
		states:  make(map[sdk.ConversationID]sdk.EmotionState),
	}
}

func (p *Plugin) ID() string { return "drive.emotion" }

func (p *Plugin) Priority() int { return 90 }
func (p *Plugin) Budget() int   { return 200 }

// Observe 快轨：关键词打分；慢轨：异步 LLM 评估。
func (p *Plugin) Observe(ctx context.Context, ev sdk.Event) {
	p.tracker.Inc("observed", 1)
	p.tracker.Touch()
	if ev.Kind == "emotion.appraised" {
		p.applyAppraisal(ev)
		return
	}
	if ev.Kind != "message.created" {
		return
	}
	text := eventText(ev)
	if text == "" {
		return
	}
	if p.cfg.FastTrack {
		p.fastTrack(ev.Conversation.ID, text)
	}
	if p.runner != nil && p.emitter != nil && p.llm != nil {
		p.tracker.Inc("slow_appraisals", 1)
		conv := ev.Conversation
		p.runner.Go(ctx, sdk.Job{
			Name:      "emotion_appraisal",
			CancelKey: "emotion:" + string(conv.ID),
			Deadline:  time.Second * 20,
		}, func(jobCtx context.Context) error {
			reply, err := p.llm.Chat(jobCtx, []sdk.Message{
				{Role: "system", Content: "判断这句话引起的情绪，输出 JSON：{\"valence\":-1..1,\"arousal\":0..1,\"dominance\":-1..1,\"label\":\"简短标签\"}。只输出 JSON。"},
				{Role: "user", Content: text},
			})
			if err != nil {
				p.tracker.Inc("slow_errors", 1)
				p.tracker.SetError(err)
				return err
			}
			var out struct {
				Valence   float64 `json:"valence"`
				Arousal   float64 `json:"arousal"`
				Dominance float64 `json:"dominance"`
				Label     string  `json:"label"`
			}
			if err := json.Unmarshal([]byte(cleanJSON(reply)), &out); err != nil || out.Label == "" {
				return nil
			}
			ev := sdk.Event{
				ID:           sdk.EventID("emotion:" + string(conv.ID) + ":" + string(ev.ID)),
				Kind:         "emotion.appraised",
				OccurredAt:   time.Now(),
				Conversation: conv,
				Actor:        ev.Actor,
				Self:         ev.Self,
				Meta: map[string]string{
					"label":     out.Label,
					"valence":   fmt.Sprintf("%.2f", out.Valence),
					"arousal":   fmt.Sprintf("%.2f", out.Arousal),
					"dominance": fmt.Sprintf("%.2f", out.Dominance),
				},
			}
			if err := p.emitter.Emit(context.Background(), ev); err != nil {
				p.tracker.Inc("slow_errors", 1)
				p.tracker.SetError(err)
				p.logger.Warn("emit emotion.appraised failed", "conversation_id", string(conv.ID), "error", err)
				return nil
			}
			p.tracker.Inc("slow_results", 1)
			return nil
		})
	}
}

func (p *Plugin) fastTrack(conv sdk.ConversationID, text string) {
	delta := 0.0
	for _, w := range p.cfg.PositiveWords {
		if w != "" && strings.Contains(text, w) {
			delta += 0.15
		}
	}
	for _, w := range p.cfg.NegativeWords {
		if w != "" && strings.Contains(text, w) {
			delta -= 0.15
		}
	}
	if delta == 0 {
		return
	}
	p.tracker.Inc("fast_track_updates", 1)
	p.mu.Lock()
	defer p.mu.Unlock()
	st := p.states[conv]
	st.Valence = clamp(st.Valence+delta, -1, 1)
	st.Intensity = clamp(st.Intensity+abs(delta), 0, 1)
	st.UpdatedAt = time.Now()
	st.Label = labelFor(st.Valence)
	p.states[conv] = st
}

func (p *Plugin) applyAppraisal(ev sdk.Event) {
	p.tracker.Inc("appraisals", 1)
	parse := func(key string) float64 {
		var v float64
		_, _ = fmt.Sscanf(ev.Meta[key], "%f", &v)
		return v
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	st := p.states[ev.Conversation.ID]
	st.Valence = clamp(parse("valence"), -1, 1)
	st.Arousal = clamp(parse("arousal"), 0, 1)
	st.Dominance = clamp(parse("dominance"), -1, 1)
	st.Intensity = clamp((abs(st.Valence)+st.Arousal)/2, 0, 1)
	if label := ev.Meta["label"]; label != "" {
		st.Label = label
	} else {
		st.Label = labelFor(st.Valence)
	}
	st.UpdatedAt = time.Now()
	p.states[ev.Conversation.ID] = st
}

func (p *Plugin) current(conv sdk.ConversationID) sdk.EmotionState {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.states[conv]
}

// Provide 注入情绪风格块。
func (p *Plugin) Provide(ctx context.Context, turn *sdk.Turn) ([]sdk.ContextBlock, error) {
	st := p.current(turn.Event.Conversation.ID)
	if st.Label == "" {
		return nil, nil
	}
	style := "语气平和"
	switch {
	case st.Valence > 0.3:
		style = "语气轻快、积极"
	case st.Valence < -0.3:
		style = "语气低落、克制"
	}
	if st.Arousal > 0.7 {
		style += "，情绪强烈"
	}
	return []sdk.ContextBlock{{
		Source:   "emotion",
		Role:     "system",
		Content:  p.cfg.StylePrefix + st.Label + "（" + style + "）",
		Priority: 90,
	}}, nil
}

// SelectTools 按情绪对工具排序：亲和度高的工具优先。
func (p *Plugin) SelectTools(ctx context.Context, turn *sdk.Turn, all []sdk.ToolSpec) ([]sdk.ToolSpec, error) {
	st := p.current(turn.Event.Conversation.ID)
	if len(p.cfg.ToolAffinity) == 0 || len(all) == 0 {
		return all, nil
	}
	score := func(spec sdk.ToolSpec) int {
		tag, ok := p.cfg.ToolAffinity[spec.Name]
		if !ok {
			return 0
		}
		if (tag == "positive" && st.Valence > 0) || (tag == "negative" && st.Valence < 0) {
			return 1
		}
		return 0
	}
	ranked := append([]sdk.ToolSpec(nil), all...)
	for i := 1; i < len(ranked); i++ {
		for j := i; j > 0 && score(ranked[j]) > score(ranked[j-1]); j-- {
			ranked[j], ranked[j-1] = ranked[j-1], ranked[j]
		}
	}
	return ranked, nil
}

// Tools 暴露管理员情绪设置工具。
func (p *Plugin) Tools() []sdk.Tool {
	return []sdk.Tool{{
		Name:      "emotion_set",
		Summary:   "手动设置当前会话的情绪状态（管理员调试用）",
		AdminOnly: true,
		Schema: json.RawMessage(`{"type":"object","properties":{` +
			`"valence":{"type":"number"},"arousal":{"type":"number"},` +
			`"dominance":{"type":"number"},"label":{"type":"string"}}}`),
		Execute: func(ctx context.Context, call sdk.ToolCall) (sdk.ToolResult, error) {
			var args struct {
				Valence   *float64 `json:"valence"`
				Arousal   *float64 `json:"arousal"`
				Dominance *float64 `json:"dominance"`
				Label     string   `json:"label"`
			}
			if err := json.Unmarshal(call.Arguments, &args); err != nil {
				return sdk.ToolResult{}, fmt.Errorf("invalid arguments: %w", err)
			}
			p.mu.Lock()
			st := p.states[call.Conversation.ID]
			if args.Valence != nil {
				st.Valence = clamp(*args.Valence, -1, 1)
			}
			if args.Arousal != nil {
				st.Arousal = clamp(*args.Arousal, 0, 1)
			}
			if args.Dominance != nil {
				st.Dominance = clamp(*args.Dominance, -1, 1)
			}
			if args.Label != "" {
				st.Label = args.Label
			} else if st.Label == "" {
				st.Label = labelFor(st.Valence)
			}
			st.Intensity = clamp((abs(st.Valence)+st.Arousal)/2, 0, 1)
			st.UpdatedAt = time.Now()
			p.states[call.Conversation.ID] = st
			p.mu.Unlock()
			return sdk.Text(fmt.Sprintf("情绪已设置为 %s (v=%.2f a=%.2f)", st.Label, st.Valence, st.Arousal)), nil
		},
	}}
}

func clamp(v, lo, hi float64) float64 {
	if v < lo {
		return lo
	}
	if v > hi {
		return hi
	}
	return v
}

func abs(v float64) float64 {
	if v < 0 {
		return -v
	}
	return v
}

func labelFor(v float64) string {
	switch {
	case v > 0.3:
		return "开心"
	case v < -0.3:
		return "低落"
	default:
		return "平静"
	}
}

func cleanJSON(s string) string {
	s = strings.TrimSpace(s)
	s = strings.TrimPrefix(s, "\x60\x60\x60json")
	s = strings.TrimPrefix(s, "\x60\x60\x60")
	s = strings.TrimSuffix(s, "\x60\x60\x60")
	return strings.TrimSpace(s)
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
func (p *Plugin) Report(ctx context.Context) sdk.ModuleReport {
	report := p.tracker.Report()
	p.mu.Lock()
	report.Details = map[string]any{
		"conversations": len(p.states),
		"fast_track":    p.cfg.FastTrack,
	}
	p.mu.Unlock()
	return report
}

var _ sdk.Plugin = (*Plugin)(nil)
var _ sdk.Reporter = (*Plugin)(nil)
var _ sdk.Observer = (*Plugin)(nil)
var _ sdk.ContextProvider = (*Plugin)(nil)
var _ sdk.ToolSelector = (*Plugin)(nil)
var _ sdk.ToolProvider = (*Plugin)(nil)
