package admin

import (
	"context"
	_ "embed"
	"encoding/json"
	"fmt"
	"log/slog"
	"strings"

	"icarosu/internal/observe"
	"icarosu/internal/sdk"
)

//go:embed MANUAL.md
var manual string

type Plugin struct {
	view    sdk.AdminView
	logger  *slog.Logger
	tracker *observe.Tracker
}

func New(view sdk.AdminView, logger *slog.Logger) sdk.Plugin {
	if logger == nil {
		logger = slog.Default()
	}
	logger = logger.With("module", "plugin", "plugin_id", "interface.admin")
	return &Plugin{view: view, logger: logger, tracker: observe.New("interface.admin", "plugin")}
}

func (p *Plugin) ID() string { return "interface.admin" }

func (p *Plugin) Tools() []sdk.Tool {
	schema := json.RawMessage("{\"type\":\"object\",\"properties\":{}}")
	return []sdk.Tool{
		{
			Name:      "admin_status",
			Summary:   "查看 Icarosu 运行时健康、插件与 Trace 概况",
			Schema:    schema,
			AdminOnly: true,
			Execute: func(ctx context.Context, call sdk.ToolCall) (sdk.ToolResult, error) {
				p.tracker.Inc("tool_status_calls", 1)
				p.tracker.Touch()
				if p.view == nil {
					return sdk.ToolResult{}, fmt.Errorf("admin view is not configured")
				}
				modules := []sdk.ModuleReport{}
				if mv, ok := p.view.(sdk.ModuleView); ok {
					modules = mv.ModuleReports(ctx)
				}
				return jsonResult(map[string]any{
					"health":  p.view.Health(ctx),
					"plugins": p.view.PluginStatuses(),
					"modules": modules,
					"traces":  len(p.view.RecentTraces(200)),
				})
			},
		},
		{
			Name:      "admin_plugins",
			Summary:   "列出插件状态",
			Schema:    schema,
			AdminOnly: true,
			Execute: func(ctx context.Context, call sdk.ToolCall) (sdk.ToolResult, error) {
				p.tracker.Inc("tool_plugins_calls", 1)
				p.tracker.Touch()
				if p.view == nil {
					return sdk.ToolResult{}, fmt.Errorf("admin view is not configured")
				}
				return jsonResult(p.view.PluginStatuses())
			},
		},
		{
			Name:      "read_manual",
			Summary:   "读取插件或工具手册，target 形如 plugin:persona.default / tool:time_now",
			Schema:    json.RawMessage("{\"type\":\"object\",\"properties\":{\"target\":{\"type\":\"string\"}},\"required\":[\"target\"]}"),
			AdminOnly: true,
			Execute: func(ctx context.Context, call sdk.ToolCall) (sdk.ToolResult, error) {
				if p.view == nil {
					return sdk.ToolResult{}, fmt.Errorf("admin view is not configured")
				}
				var args struct {
					Target string `json:"target"`
				}
				if err := json.Unmarshal(call.Arguments, &args); err != nil || args.Target == "" {
					return sdk.ToolResult{}, fmt.Errorf("target is required")
				}
				switch {
				case strings.HasPrefix(args.Target, "plugin:"):
					manual, ok := p.view.PluginManual(strings.TrimPrefix(args.Target, "plugin:"))
					if !ok {
						return sdk.ToolResult{}, fmt.Errorf("plugin manual not found")
					}
					return sdk.Text(manual), nil
				case strings.HasPrefix(args.Target, "tool:"):
					manual, ok := p.view.ToolManual(strings.TrimPrefix(args.Target, "tool:"))
					if !ok {
						return sdk.ToolResult{}, fmt.Errorf("tool manual not found")
					}
					return sdk.Text(manual), nil
				default:
					return sdk.ToolResult{}, fmt.Errorf("target must start with plugin: or tool:")
				}
			},
		},
		{
			Name:      "admin_modules",
			Summary:   "查看内核、服务与全部插件的运行上报（状态、计数器、最近活动与错误）",
			Schema:    schema,
			AdminOnly: true,
			Execute: func(ctx context.Context, call sdk.ToolCall) (sdk.ToolResult, error) {
				p.tracker.Inc("tool_modules_calls", 1)
				p.tracker.Touch()
				if p.view == nil {
					return sdk.ToolResult{}, fmt.Errorf("admin view is not configured")
				}
				mv, ok := p.view.(sdk.ModuleView)
				if !ok {
					return sdk.ToolResult{}, fmt.Errorf("module view is not available")
				}
				return jsonResult(mv.ModuleReports(ctx))
			},
		},
		{
			Name:      "admin_logs",
			Summary:   "查询最近结构化日志，支持 limit / level / module / search 过滤",
			Schema:    json.RawMessage("{\"type\":\"object\",\"properties\":{\"limit\":{\"type\":\"integer\"},\"level\":{\"type\":\"string\"},\"module\":{\"type\":\"string\"},\"search\":{\"type\":\"string\"}}}"),
			AdminOnly: true,
			Execute: func(ctx context.Context, call sdk.ToolCall) (sdk.ToolResult, error) {
				p.tracker.Inc("tool_logs_calls", 1)
				p.tracker.Touch()
				if p.view == nil {
					return sdk.ToolResult{}, fmt.Errorf("admin view is not configured")
				}
				ls, ok := p.view.(sdk.LogSource)
				if !ok {
					return sdk.ToolResult{}, fmt.Errorf("log source is not available")
				}
				filter := sdk.LogFilter{Limit: 50}
				if len(call.Arguments) > 0 {
					if err := json.Unmarshal(call.Arguments, &filter); err != nil {
						return sdk.ToolResult{}, fmt.Errorf("invalid arguments: %w", err)
					}
				}
				if filter.Limit <= 0 {
					filter.Limit = 50
				}
				if filter.Limit > 500 {
					filter.Limit = 500
				}
				return jsonResult(ls.RecentLogs(filter))
			},
		},
		{
			Name:      "admin_adapters",
			Summary:   "查看已装配适配器的状态、统计与脱敏配置",
			Schema:    schema,
			AdminOnly: true,
			Execute: func(ctx context.Context, call sdk.ToolCall) (sdk.ToolResult, error) {
				p.tracker.Inc("tool_adapters_calls", 1)
				p.tracker.Touch()
				if p.view == nil {
					return sdk.ToolResult{}, fmt.Errorf("admin view is not configured")
				}
				ac, ok := p.view.(sdk.AdapterController)
				if !ok {
					return sdk.ToolResult{}, fmt.Errorf("adapter controller is not available")
				}
				return jsonResult(ac.AdapterStatuses())
			},
		},
		{
			Name:      "admin_traces",
			Summary:   "查看最近回合 Trace",
			Schema:    json.RawMessage("{\"type\":\"object\",\"properties\":{\"limit\":{\"type\":\"integer\"}}}"),
			AdminOnly: true,
			Execute: func(ctx context.Context, call sdk.ToolCall) (sdk.ToolResult, error) {
				p.tracker.Inc("tool_traces_calls", 1)
				p.tracker.Touch()
				if p.view == nil {
					return sdk.ToolResult{}, fmt.Errorf("admin view is not configured")
				}
				limit := 5
				if len(call.Arguments) > 0 {
					var args struct {
						Limit int `json:"limit"`
					}
					if err := json.Unmarshal(call.Arguments, &args); err == nil && args.Limit > 0 {
						limit = args.Limit
					}
				}
				return jsonResult(p.view.RecentTraces(limit))
			},
		},
		{
			Name:      "admin_emotion",
			Summary:   "查询指定会话的当前情绪 PAD 快照（管理员调试）",
			Schema:    json.RawMessage(`{"type":"object","properties":{"conversation_id":{"type":"string"}},"required":["conversation_id"]}`),
			AdminOnly: true,
			Execute: func(ctx context.Context, call sdk.ToolCall) (sdk.ToolResult, error) {
				p.tracker.Inc("tool_emotion_calls", 1)
				p.tracker.Touch()
				cv, err := p.cognitiveView()
				if err != nil {
					return sdk.ToolResult{}, err
				}
				var args struct {
					ConversationID string `json:"conversation_id"`
				}
				if err := json.Unmarshal(call.Arguments, &args); err != nil || strings.TrimSpace(args.ConversationID) == "" {
					return sdk.ToolResult{}, fmt.Errorf("conversation_id is required")
				}
				state, err := cv.Emotion(ctx, sdk.ConversationID(strings.TrimSpace(args.ConversationID)))
				if err != nil {
					return sdk.ToolResult{}, err
				}
				return jsonResult(state)
			},
		},
		{
			Name:      "admin_working_set",
			Summary:   "查询指定会话的短期工作区快照（最近窗口、摘要、热工具/记忆）",
			Schema:    json.RawMessage(`{"type":"object","properties":{"conversation_id":{"type":"string"}},"required":["conversation_id"]}`),
			AdminOnly: true,
			Execute: func(ctx context.Context, call sdk.ToolCall) (sdk.ToolResult, error) {
				p.tracker.Inc("tool_working_set_calls", 1)
				p.tracker.Touch()
				cv, err := p.cognitiveView()
				if err != nil {
					return sdk.ToolResult{}, err
				}
				var args struct {
					ConversationID string `json:"conversation_id"`
				}
				if err := json.Unmarshal(call.Arguments, &args); err != nil || strings.TrimSpace(args.ConversationID) == "" {
					return sdk.ToolResult{}, fmt.Errorf("conversation_id is required")
				}
				workingSet, err := cv.WorkingSet(ctx, sdk.ConversationID(strings.TrimSpace(args.ConversationID)))
				if err != nil {
					return sdk.ToolResult{}, err
				}
				return jsonResult(workingSet)
			},
		},
		{
			Name:      "admin_learning",
			Summary:   "查看学习条目审核列表，可按 scope/status 过滤；省略 scope 时跨会话列出",
			Schema:    json.RawMessage(`{"type":"object","properties":{"scope":{"type":"string"},"status":{"type":"string","enum":["candidate","active","pinned","archived"]},"limit":{"type":"integer","minimum":1,"maximum":200}}}`),
			AdminOnly: true,
			Execute: func(ctx context.Context, call sdk.ToolCall) (sdk.ToolResult, error) {
				p.tracker.Inc("tool_learning_calls", 1)
				p.tracker.Touch()
				cv, err := p.cognitiveView()
				if err != nil {
					return sdk.ToolResult{}, err
				}
				args := struct {
					Scope  string `json:"scope"`
					Status string `json:"status"`
					Limit  int    `json:"limit"`
				}{Limit: 50}
				if len(call.Arguments) > 0 {
					if err := json.Unmarshal(call.Arguments, &args); err != nil {
						return sdk.ToolResult{}, fmt.Errorf("invalid arguments: %w", err)
					}
				}
				if args.Limit <= 0 {
					args.Limit = 50
				}
				if args.Limit > 200 {
					args.Limit = 200
				}
				items, err := cv.Learning(ctx, strings.TrimSpace(args.Scope), strings.TrimSpace(args.Status), args.Limit)
				if err != nil {
					return sdk.ToolResult{}, err
				}
				if items == nil {
					items = []sdk.LearningItem{}
				}
				return jsonResult(items)
			},
		},
		{
			Name:      "admin_memory_recall",
			Summary:   "调试长期记忆召回：按 scope/关键词/kind 检索，scope 为空时跨会话查看",
			Schema:    json.RawMessage(`{"type":"object","properties":{"scope":{"type":"string"},"query":{"type":"string"},"kind":{"type":"string"},"limit":{"type":"integer","minimum":1,"maximum":100}},"required":["query"]}`),
			AdminOnly: true,
			Execute: func(ctx context.Context, call sdk.ToolCall) (sdk.ToolResult, error) {
				p.tracker.Inc("tool_memory_recall_calls", 1)
				p.tracker.Touch()
				mv, ok := p.view.(sdk.MemoryRecallView)
				if !ok {
					return sdk.ToolResult{}, fmt.Errorf("memory recall view is not available")
				}
				var args struct {
					Scope string `json:"scope"`
					Query string `json:"query"`
					Kind  string `json:"kind"`
					Limit int    `json:"limit"`
				}
				if err := json.Unmarshal(call.Arguments, &args); err != nil || strings.TrimSpace(args.Query) == "" {
					return sdk.ToolResult{}, fmt.Errorf("query is required")
				}
				if args.Limit <= 0 {
					args.Limit = 10
				}
				if args.Limit > 100 {
					args.Limit = 100
				}
				items, err := mv.RecallMemories(ctx, strings.TrimSpace(args.Scope), strings.TrimSpace(args.Query), strings.TrimSpace(args.Kind), args.Limit)
				if err != nil {
					return sdk.ToolResult{}, err
				}
				if items == nil {
					items = []sdk.MemoryItem{}
				}
				return jsonResult(items)
			},
		},
	}
}

func (p *Plugin) cognitiveView() (sdk.CognitiveView, error) {
	if p.view == nil {
		return nil, fmt.Errorf("admin view is not configured")
	}
	view, ok := p.view.(sdk.CognitiveView)
	if !ok {
		return nil, fmt.Errorf("cognitive view is not available")
	}
	return view, nil
}

func (p *Plugin) Manual() string { return manual }

// Report 实现 sdk.Reporter。
func (p *Plugin) Report(ctx context.Context) sdk.ModuleReport {
	report := p.tracker.Report()
	report.Details = map[string]any{"tools": 11}
	return report
}

func jsonResult(v any) (sdk.ToolResult, error) {
	data, err := json.Marshal(v)
	if err != nil {
		return sdk.ToolResult{}, err
	}
	return sdk.Text(string(data)), nil
}

var _ sdk.Plugin = (*Plugin)(nil)
var _ sdk.ToolProvider = (*Plugin)(nil)
var _ sdk.Reporter = (*Plugin)(nil)
