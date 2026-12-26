package tiered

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

// Store 是 memory.tiered 依赖的最小存储接口。
type Store interface {
	SaveMemoryItem(store.MemoryItemRecord) (string, error)
	FindMemoryItems(scope, query, kind string, limit int) ([]store.MemoryItemRecord, error)
	ListMemoryItems(scope string, limit int) ([]store.MemoryItemRecord, error)
	TouchMemoryItem(id string, boost float64) error
}

// Config 控制窗口与压缩水位。
type Config struct {
	RecentMax          int  `json:"recent_max"`
	CompressAfter      int  `json:"compress_after"`
	SummaryMaxTokens   int  `json:"summary_max_tokens"`
	ArchiveEnabled     bool `json:"archive_enabled"`
	DefaultRecallLimit int  `json:"default_recall_limit"`
}

// DefaultConfig 返回 memory.tiered 的默认配置。
func DefaultConfig() Config {
	return Config{
		RecentMax:          20,
		CompressAfter:      10,
		SummaryMaxTokens:   200,
		ArchiveEnabled:     true,
		DefaultRecallLimit: 5,
	}
}

type entry struct {
	eventID sdk.EventID
	actor   string
	text    string
}

const assistantName = "助手"

type Plugin struct {
	store   Store
	llm     sdk.LLM
	logger  *slog.Logger
	tracker *observe.Tracker
	cfg     Config

	mu        sync.Mutex
	recent    map[sdk.ConversationID][]entry
	pending   map[sdk.ConversationID][]entry
	summaries map[sdk.ConversationID]string
	inflight  map[sdk.ConversationID]bool
}

func New() sdk.Plugin { return NewWithStore(nil, DefaultConfig(), nil, nil) }

func NewWithStore(st Store, cfg Config, llm sdk.LLM, logger *slog.Logger) sdk.Plugin {
	if logger == nil {
		logger = slog.Default()
	}
	logger = logger.With("module", "plugin", "plugin_id", "memory.tiered")
	if cfg.RecentMax <= 0 {
		cfg.RecentMax = 20
	}
	if cfg.CompressAfter <= 0 {
		cfg.CompressAfter = 10
	}
	if cfg.SummaryMaxTokens <= 0 {
		cfg.SummaryMaxTokens = 200
	}
	if cfg.DefaultRecallLimit <= 0 {
		cfg.DefaultRecallLimit = 5
	}
	return &Plugin{
		store:     st,
		llm:       llm,
		logger:    logger,
		tracker:   observe.New("memory.tiered", "plugin"),
		cfg:       cfg,
		recent:    make(map[sdk.ConversationID][]entry),
		pending:   make(map[sdk.ConversationID][]entry),
		summaries: make(map[sdk.ConversationID]string),
		inflight:  make(map[sdk.ConversationID]bool),
	}
}

func (p *Plugin) ID() string { return "memory.tiered" }

func (p *Plugin) Priority() int { return 50 }
func (p *Plugin) Budget() int   { return 500 }

// Observe 记录消息到最近窗口，超出后移入 pending，并在达到水位时异步摘要。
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
	conv := ev.Conversation.ID
	e := entry{eventID: ev.ID, actor: ev.Actor.Name, text: text}

	p.mu.Lock()
	list := append(p.recent[conv], e)
	if len(list) > p.cfg.RecentMax {
		overflow := len(list) - p.cfg.RecentMax
		p.pending[conv] = append(p.pending[conv], list[:overflow]...)
		list = list[overflow:]
	}
	p.recent[conv] = list
	shouldSummarize := len(p.pending[conv]) >= p.cfg.CompressAfter && !p.inflight[conv] && p.llm != nil
	if shouldSummarize {
		p.inflight[conv] = true
		pending := append([]entry(nil), p.pending[conv]...)
		p.mu.Unlock()
		go p.summarize(conv, pending)
	} else {
		p.mu.Unlock()
	}

	if p.store != nil && p.cfg.ArchiveEnabled {
		item := store.MemoryItemRecord{
			Scope:      string(conv),
			Kind:       "event",
			Content:    actorName(e.actor) + ": " + text,
			Source:     "observer",
			Confidence: 0.6,
			Strength:   1,
		}
		if _, err := p.store.SaveMemoryItem(item); err != nil {
			p.tracker.Inc("archive_errors", 1)
			p.tracker.SetError(err)
			p.logger.Warn("archive memory failed", "conversation_id", string(conv), "error", err)
		} else {
			p.tracker.Inc("archived", 1)
		}
	}
}

// BeforeTurn 实现 sdk.TurnHook；当前消息由 Observe 写入。
func (p *Plugin) BeforeTurn(ctx context.Context, turn *sdk.Turn) error { return nil }

// AfterTurn 把本回合成功发出的回复追加到最近窗口，形成完整对话上下文。
func (p *Plugin) AfterTurn(ctx context.Context, turn *sdk.Turn, res sdk.TurnResult) error {
	if res.Err != nil || turn == nil || len(turn.Actions) == 0 {
		return nil
	}
	conv := turn.Event.Conversation.ID
	for _, action := range turn.Actions {
		if action.Silent {
			continue
		}
		var b strings.Builder
		for _, part := range action.Parts {
			if part.Type == sdk.PartText {
				b.WriteString(part.Text)
			}
		}
		text := strings.TrimSpace(b.String())
		if text == "" {
			continue
		}
		p.tracker.Inc("assistant_recorded", 1)
		p.tracker.Touch()
		e := entry{actor: assistantName, text: text}
		p.mu.Lock()
		list := append(p.recent[conv], e)
		if len(list) > p.cfg.RecentMax {
			overflow := len(list) - p.cfg.RecentMax
			p.pending[conv] = append(p.pending[conv], list[:overflow]...)
			list = list[overflow:]
		}
		p.recent[conv] = list
		p.mu.Unlock()
		if p.store != nil && p.cfg.ArchiveEnabled {
			if _, err := p.store.SaveMemoryItem(store.MemoryItemRecord{
				Scope:      string(conv),
				Kind:       "event",
				Content:    assistantName + ": " + text,
				Source:     "assistant",
				Confidence: 0.6,
				Strength:   1,
			}); err != nil {
				p.tracker.Inc("archive_errors", 1)
				p.tracker.SetError(err)
				p.logger.Warn("archive assistant memory failed", "conversation_id", string(conv), "error", err)
			} else {
				p.tracker.Inc("archived", 1)
			}
		}
	}
	return nil
}

func (p *Plugin) summarize(conv sdk.ConversationID, pending []entry) {
	defer func() {
		p.mu.Lock()
		delete(p.inflight, conv)
		p.mu.Unlock()
	}()
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()

	var lines []string
	for _, e := range pending {
		lines = append(lines, actorName(e.actor)+": "+e.text)
	}
	summary, err := p.llm.Chat(ctx, []sdk.Message{
		{Role: "system", Content: "你是群聊总结助手。用简洁中文总结核心话题，不超过 200 字。"},
		{Role: "user", Content: strings.Join(lines, "\n")},
	})
	if err != nil {
		p.tracker.Inc("summarize_errors", 1)
		p.tracker.SetError(err)
		p.logger.Warn("memory summarize failed", "conversation_id", string(conv), "error", err)
		return
	}
	summary = strings.TrimSpace(summary)
	if summary == "" {
		return
	}
	p.mu.Lock()
	if prev := p.summaries[conv]; prev != "" {
		p.summaries[conv] = truncateRunes(prev+" "+summary, p.cfg.SummaryMaxTokens*2)
	} else {
		p.summaries[conv] = truncateRunes(summary, p.cfg.SummaryMaxTokens*2)
	}
	// 只移除已经摘要的前缀，保留期间新增的 pending。
	if len(p.pending[conv]) >= len(pending) {
		p.pending[conv] = append([]entry(nil), p.pending[conv][len(pending):]...)
	}
	p.mu.Unlock()

	p.tracker.Inc("summaries", 1)
	p.tracker.Touch()
	p.logger.Debug("memory summarized", "conversation_id", string(conv))
	if p.store != nil {
		_, _ = p.store.SaveMemoryItem(store.MemoryItemRecord{
			Scope:      string(conv),
			Kind:       "summary",
			Content:    summary,
			Source:     "summarizer",
			Confidence: 0.7,
			Strength:   1,
		})
	}
}

// Provide 注入最近窗口与滚动摘要。
func (p *Plugin) Provide(ctx context.Context, turn *sdk.Turn) ([]sdk.ContextBlock, error) {
	p.tracker.Inc("provides", 1)
	p.tracker.Touch()
	conv := turn.Event.Conversation.ID
	p.mu.Lock()
	recent := append([]entry(nil), p.recent[conv]...)
	summary := p.summaries[conv]
	p.mu.Unlock()

	var blocks []sdk.ContextBlock
	if summary != "" {
		blocks = append(blocks, sdk.ContextBlock{
			Source:   "memory.summary",
			Role:     "system",
			Content:  "群聊总结：" + summary,
			Priority: 40,
		})
	}
	if len(recent) > 0 {
		lines := make([]string, 0, len(recent))
		currentEvent := turn.Event.ID
		for _, e := range recent {
			if e.eventID != "" && e.eventID == currentEvent {
				// 当前用户消息会由内核作为 user message 追加，上下文块中不重复。
				continue
			}
			lines = append(lines, actorName(e.actor)+": "+e.text)
		}
		if len(lines) > 0 {
			blocks = append(blocks, sdk.ContextBlock{
				Source:   "memory.recent",
				Role:     "system",
				Content:  "最近对话：\n" + strings.Join(lines, "\n"),
				Priority: 50,
			})
		}
	}
	return blocks, nil
}

// Tools 暴露显式记忆工具。
func (p *Plugin) Tools() []sdk.Tool {
	return []sdk.Tool{
		{
			Name:    "memory_recall",
			Summary: "按关键词检索当前会话的长期记忆；当需要回忆之前说过的事、偏好或事件时使用",
			Schema: json.RawMessage(`{"type":"object","properties":{` +
				`"query":{"type":"string","description":"检索关键词"},` +
				`"kind":{"type":"string","description":"可选：fact/preference/event/summary"},` +
				`"limit":{"type":"integer","description":"返回条数，默认 5"},` +
				`"scope":{"type":"string","description":"可选：当前会话 ID 或 global"}},"required":["query"]}`),
			Execute: func(ctx context.Context, call sdk.ToolCall) (sdk.ToolResult, error) {
				p.tracker.Inc("tool_recall_calls", 1)
				p.tracker.Touch()
				if p.store == nil {
					return sdk.ToolResult{}, fmt.Errorf("memory store is not configured")
				}
				var args struct {
					Query string `json:"query"`
					Kind  string `json:"kind"`
					Limit int    `json:"limit"`
					Scope string `json:"scope"`
				}
				if err := json.Unmarshal(call.Arguments, &args); err != nil || strings.TrimSpace(args.Query) == "" {
					return sdk.ToolResult{}, fmt.Errorf("query is required")
				}
				if args.Limit <= 0 {
					args.Limit = p.cfg.DefaultRecallLimit
				}
				scope := args.Scope
				if scope == "" {
					scope = string(call.Conversation.ID)
				}
				items, err := p.store.FindMemoryItems(scope, args.Query, args.Kind, args.Limit)
				if err != nil {
					return sdk.ToolResult{}, err
				}
				var lines []string
				for _, it := range items {
					lines = append(lines, fmt.Sprintf("[%s] %s", it.Kind, it.Content))
					_ = p.store.TouchMemoryItem(it.ID, 0.5)
				}
				if len(lines) == 0 {
					return sdk.Text("没有找到相关记忆"), nil
				}
				return sdk.Text(strings.Join(lines, "\n")), nil
			},
		},
		{
			Name:    "memory_save",
			Summary: "保存一条长期记忆（事实/偏好/事件等）；当用户明确要求记住某事或出现值得长期保存的信息时使用",
			Schema: json.RawMessage(`{"type":"object","properties":{` +
				`"content":{"type":"string","description":"要保存的内容"},` +
				`"kind":{"type":"string","description":"fact/preference/relationship/event，默认 fact"},` +
				`"tags":{"type":"array","items":{"type":"string"}},` +
				`"scope":{"type":"string","description":"可选：当前会话 ID 或 global"}},"required":["content"]}`),
			Execute: func(ctx context.Context, call sdk.ToolCall) (sdk.ToolResult, error) {
				p.tracker.Inc("tool_save_calls", 1)
				p.tracker.Touch()
				if p.store == nil {
					return sdk.ToolResult{}, fmt.Errorf("memory store is not configured")
				}
				var args struct {
					Content string   `json:"content"`
					Kind    string   `json:"kind"`
					Tags    []string `json:"tags"`
					Scope   string   `json:"scope"`
				}
				if err := json.Unmarshal(call.Arguments, &args); err != nil || strings.TrimSpace(args.Content) == "" {
					return sdk.ToolResult{}, fmt.Errorf("content is required")
				}
				if args.Kind == "" {
					args.Kind = "fact"
				}
				scope := args.Scope
				if scope == "" {
					scope = string(call.Conversation.ID)
				}
				id, err := p.store.SaveMemoryItem(store.MemoryItemRecord{
					Scope:      scope,
					Kind:       args.Kind,
					Content:    strings.TrimSpace(args.Content),
					Tags:       args.Tags,
					Source:     "explicit",
					Confidence: 0.9,
					Strength:   1,
				})
				if err != nil {
					return sdk.ToolResult{}, err
				}
				return sdk.Text("已保存记忆 " + id), nil
			},
		},
	}
}

func actorName(name string) string {
	if name == "" {
		return "群友"
	}
	return name
}

func truncateRunes(s string, n int) string {
	if n <= 0 {
		return s
	}
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	return string(r[:n])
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
	conversations := len(p.recent)
	recent := 0
	pending := 0
	for _, list := range p.recent {
		recent += len(list)
	}
	for _, list := range p.pending {
		pending += len(list)
	}
	summaries := len(p.summaries)
	p.mu.Unlock()
	report.Details = map[string]any{
		"conversations":  conversations,
		"recent_entries": recent,
		"pending":        pending,
		"summaries":      summaries,
		"archive":        p.store != nil && p.cfg.ArchiveEnabled,
	}
	return report
}

var _ sdk.Plugin = (*Plugin)(nil)
var _ sdk.Reporter = (*Plugin)(nil)
var _ sdk.Observer = (*Plugin)(nil)
var _ sdk.ContextProvider = (*Plugin)(nil)
var _ sdk.ToolProvider = (*Plugin)(nil)
