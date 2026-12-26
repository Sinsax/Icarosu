package learning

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
	"icarosu/internal/store"
)

// Store 是 reflection.learning 依赖的最小存储接口。
type Store interface {
	SaveLearningItem(store.LearningItemRecord) (string, error)
	ListLearningItems(scope, status string, limit int) ([]store.LearningItemRecord, error)
	SetLearningStatus(id, status string) error
}

// Config 控制学习条目的采样与注入。
type Config struct {
	MaxContextItems int     `json:"max_context_items"`
	MinConfidence   float64 `json:"min_confidence"`
}

// DefaultConfig 返回 reflection.learning 的默认配置。
func DefaultConfig() Config {
	return Config{MaxContextItems: 10, MinConfidence: 0.5}
}

type Plugin struct {
	store   Store
	llm     sdk.LLM
	logger  *slog.Logger
	tracker *observe.Tracker
	cfg     Config

	mu     sync.Mutex
	active map[sdk.ConversationID][]store.LearningItemRecord
}

func New() sdk.Plugin { return NewWithStore(nil, DefaultConfig(), nil, nil) }

func NewWithStore(st Store, cfg Config, llm sdk.LLM, logger *slog.Logger) sdk.Plugin {
	if logger == nil {
		logger = slog.Default()
	}
	logger = logger.With("module", "plugin", "plugin_id", "reflection.learning")
	if cfg.MaxContextItems <= 0 {
		cfg.MaxContextItems = 10
	}
	if cfg.MinConfidence <= 0 {
		cfg.MinConfidence = 0.5
	}
	return &Plugin{
		store:   st,
		llm:     llm,
		logger:  logger,
		tracker: observe.New("reflection.learning", "plugin"),
		cfg:     cfg,
		active:  make(map[sdk.ConversationID][]store.LearningItemRecord),
	}
}

func (p *Plugin) ID() string { return "reflection.learning" }

func (p *Plugin) Priority() int { return 55 }
func (p *Plugin) Budget() int   { return 300 }

// Observe 采样消息，异步抽取可学习的技能/表达/事实。
func (p *Plugin) Observe(ctx context.Context, ev sdk.Event) {
	if ev.Kind != "message.created" || p.store == nil {
		return
	}
	text := eventText(ev)
	if len([]rune(text)) < 6 || len([]rune(text)) > 200 {
		return
	}
	p.tracker.Inc("sampled", 1)
	p.tracker.Touch()
	conv := ev.Conversation.ID
	go p.extract(conv, text)
}

func (p *Plugin) extract(conv sdk.ConversationID, text string) {
	defer func() {
		if r := recover(); r != nil {
			p.logger.Warn("learning extract panic", "panic", r)
		}
	}()
	if p.llm == nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	prompt := "从下面这句话中提取值得长期记住的学习条目（表达方式/黑话/技能/事实）。" +
		"输出 JSON：{\"kind\":\"expression|jargon|skill|fact\",\"title\":\"简短标题\",\"content\":\"内容\",\"confidence\":0.0-1.0}；" +
		"如果没有值得学习的，输出 {\"kind\":\"\"}。只输出 JSON。句子：" + text
	out, err := p.llm.Chat(ctx, []sdk.Message{
		{Role: "system", Content: "你是学习条目抽取助手。"},
		{Role: "user", Content: prompt},
	})
	if err != nil {
		p.tracker.Inc("extract_errors", 1)
		p.tracker.SetError(err)
		p.logger.Warn("learning extract failed", "conversation_id", string(conv), "error", err)
		return
	}
	var result struct {
		Kind       string  `json:"kind"`
		Title      string  `json:"title"`
		Content    string  `json:"content"`
		Confidence float64 `json:"confidence"`
	}
	if err := json.Unmarshal([]byte(cleanJSON(out)), &result); err != nil || result.Kind == "" || result.Content == "" {
		return
	}
	if result.Confidence < p.cfg.MinConfidence {
		return
	}
	status := "candidate"
	if result.Confidence >= 0.8 {
		status = "active"
	}
	if _, err := p.store.SaveLearningItem(store.LearningItemRecord{
		Scope:      string(conv),
		Kind:       result.Kind,
		Title:      result.Title,
		Content:    result.Content,
		Confidence: result.Confidence,
		Status:     status,
	}); err != nil {
		p.tracker.Inc("save_errors", 1)
		p.tracker.SetError(err)
		p.logger.Warn("save learning item failed", "conversation_id", string(conv), "error", err)
	} else {
		p.tracker.Inc("learned", 1)
		p.tracker.Touch()
	}
	p.mu.Lock()
	delete(p.active, conv)
	p.mu.Unlock()
}

// Provide 注入当前会话的学习条目。
func (p *Plugin) Provide(ctx context.Context, turn *sdk.Turn) ([]sdk.ContextBlock, error) {
	p.tracker.Inc("provides", 1)
	p.tracker.Touch()
	conv := turn.Event.Conversation.ID
	p.mu.Lock()
	items := append([]store.LearningItemRecord(nil), p.active[conv]...)
	p.mu.Unlock()
	if len(items) == 0 && p.store != nil {
		loaded, err := p.store.ListLearningItems(string(conv), "active", p.cfg.MaxContextItems)
		if err == nil {
			items = loaded
			p.mu.Lock()
			p.active[conv] = loaded
			p.mu.Unlock()
		}
	}
	if len(items) == 0 {
		return nil, nil
	}
	var lines []string
	for _, it := range items {
		lines = append(lines, fmt.Sprintf("- [%s] %s", it.Kind, it.Content))
	}
	return []sdk.ContextBlock{{
		Source:   "learning",
		Role:     "system",
		Content:  "已学习条目：\n" + strings.Join(lines, "\n"),
		Priority: 55,
	}}, nil
}

// Tools 暴露管理员学习工具。
func (p *Plugin) Tools() []sdk.Tool {
	return []sdk.Tool{
		{
			Name:      "learning_teach",
			Summary:   "教给 bot 一条学习条目（技能/表达/黑话/事实）",
			AdminOnly: true,
			Schema: json.RawMessage(`{"type":"object","properties":{` +
				`"kind":{"type":"string"},"title":{"type":"string"},` +
				`"content":{"type":"string"},"trigger":{"type":"string"},` +
				`"confidence":{"type":"number"}},"required":["content"]}`),
			Execute: func(ctx context.Context, call sdk.ToolCall) (sdk.ToolResult, error) {
				p.tracker.Inc("tool_teach_calls", 1)
				p.tracker.Touch()
				if p.store == nil {
					return sdk.ToolResult{}, fmt.Errorf("learning store is not configured")
				}
				var args struct {
					Kind       string  `json:"kind"`
					Title      string  `json:"title"`
					Content    string  `json:"content"`
					Trigger    string  `json:"trigger"`
					Confidence float64 `json:"confidence"`
				}
				if err := json.Unmarshal(call.Arguments, &args); err != nil || strings.TrimSpace(args.Content) == "" {
					return sdk.ToolResult{}, fmt.Errorf("content is required")
				}
				if args.Kind == "" {
					args.Kind = "fact"
				}
				if args.Confidence <= 0 {
					args.Confidence = 0.9
				}
				id, err := p.store.SaveLearningItem(store.LearningItemRecord{
					Scope:      string(call.Conversation.ID),
					Kind:       args.Kind,
					Title:      args.Title,
					Content:    strings.TrimSpace(args.Content),
					Trigger:    args.Trigger,
					Confidence: args.Confidence,
					Status:     "active",
				})
				if err != nil {
					return sdk.ToolResult{}, err
				}
				p.mu.Lock()
				delete(p.active, call.Conversation.ID)
				p.mu.Unlock()
				return sdk.Text("已学习 " + id), nil
			},
		},
		{
			Name:      "learning_review",
			Summary:   "查看或审核当前会话的学习条目；action=list 列出，action=approve/archive 改变状态",
			AdminOnly: true,
			Schema: json.RawMessage(`{"type":"object","properties":{` +
				`"action":{"type":"string","enum":["list","approve","archive"],"default":"list"},` +
				`"id":{"type":"string"},"status":{"type":"string"}}}`),
			Execute: func(ctx context.Context, call sdk.ToolCall) (sdk.ToolResult, error) {
				p.tracker.Inc("tool_review_calls", 1)
				p.tracker.Touch()
				if p.store == nil {
					return sdk.ToolResult{}, fmt.Errorf("learning store is not configured")
				}
				var args struct {
					Action string `json:"action"`
					ID     string `json:"id"`
					Status string `json:"status"`
				}
				if len(call.Arguments) > 0 {
					_ = json.Unmarshal(call.Arguments, &args)
				}
				switch args.Action {
				case "approve", "archive":
					if args.ID == "" {
						return sdk.ToolResult{}, fmt.Errorf("id is required")
					}
					status := "active"
					if args.Action == "archive" {
						status = "archived"
					}
					if err := p.store.SetLearningStatus(args.ID, status); err != nil {
						return sdk.ToolResult{}, err
					}
					p.mu.Lock()
					delete(p.active, call.Conversation.ID)
					p.mu.Unlock()
					return sdk.Text("已更新状态为 " + status), nil
				default:
					items, err := p.store.ListLearningItems(string(call.Conversation.ID), args.Status, 20)
					if err != nil {
						return sdk.ToolResult{}, err
					}
					data, _ := json.Marshal(items)
					return sdk.Text(string(data)), nil
				}
			},
		},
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
		"cached_conversations": len(p.active),
		"max_context_items":    p.cfg.MaxContextItems,
		"min_confidence":       p.cfg.MinConfidence,
	}
	p.mu.Unlock()
	return report
}

var _ sdk.Plugin = (*Plugin)(nil)
var _ sdk.Reporter = (*Plugin)(nil)
var _ sdk.Observer = (*Plugin)(nil)
var _ sdk.ContextProvider = (*Plugin)(nil)
var _ sdk.ToolProvider = (*Plugin)(nil)
