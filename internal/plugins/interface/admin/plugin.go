package admin

import (
	"context"
	_ "embed"
	"encoding/json"
	"fmt"
	"log/slog"
	"strings"
	"time"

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
			Schema:    json.RawMessage(`{"type":"object","properties":{"scope":{"type":"string"},"status":{"type":"string","enum":["candidate","active","pinned","archived","superseded","deleted"]},"limit":{"type":"integer","minimum":1,"maximum":200}}}`),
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
			Summary:   "调试长期记忆召回：按 scope/关键词/kind/status/时间范围检索，scope 为空时跨会话查看",
			Schema:    json.RawMessage(`{"type":"object","properties":{"scope":{"type":"string"},"query":{"type":"string"},"kind":{"type":"string"},"status":{"type":"string","enum":["active","superseded","archived","deleted"]},"since":{"type":"string","format":"date-time"},"until":{"type":"string","format":"date-time"},"limit":{"type":"integer","minimum":1,"maximum":100}},"required":["query"]}`),
			AdminOnly: true,
			Execute: func(ctx context.Context, call sdk.ToolCall) (sdk.ToolResult, error) {
				p.tracker.Inc("tool_memory_recall_calls", 1)
				p.tracker.Touch()
				mv, ok := p.view.(sdk.MemoryRecallView)
				if !ok {
					return sdk.ToolResult{}, fmt.Errorf("memory recall view is not available")
				}
				var args struct {
					Scope  string  `json:"scope"`
					Query  string  `json:"query"`
					Kind   string  `json:"kind"`
					Status *string `json:"status"`
					Since  *string `json:"since"`
					Until  *string `json:"until"`
					Limit  int     `json:"limit"`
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
				scope := strings.TrimSpace(args.Scope)
				query := strings.TrimSpace(args.Query)
				kind := strings.TrimSpace(args.Kind)
				advanced := args.Status != nil || args.Since != nil || args.Until != nil
				var items []sdk.MemoryItem
				var err error
				if advanced {
					fv, ok := p.view.(sdk.MemoryRecallFilterView)
					if !ok {
						return sdk.ToolResult{}, fmt.Errorf("memory recall filtered view is not available")
					}
					filter := sdk.MemoryRecallFilter{
						Scope: scope,
						Query: query,
						Kind:  kind,
						Limit: args.Limit,
					}
					if args.Status != nil {
						filter.Status = strings.ToLower(strings.TrimSpace(*args.Status))
						switch filter.Status {
						case "", "active", "superseded", "archived", "deleted":
						default:
							return sdk.ToolResult{}, fmt.Errorf("invalid memory status %q; allowed statuses are active, superseded, archived, deleted", filter.Status)
						}
					}
					if args.Since != nil {
						if raw := strings.TrimSpace(*args.Since); raw != "" {
							parsed, err := time.Parse(time.RFC3339, raw)
							if err != nil {
								return sdk.ToolResult{}, fmt.Errorf("invalid since time %q: use RFC3339: %w", raw, err)
							}
							filter.Since = parsed
						}
					}
					if args.Until != nil {
						if raw := strings.TrimSpace(*args.Until); raw != "" {
							parsed, err := time.Parse(time.RFC3339, raw)
							if err != nil {
								return sdk.ToolResult{}, fmt.Errorf("invalid until time %q: use RFC3339: %w", raw, err)
							}
							filter.Until = parsed
						}
					}
					if !filter.Since.IsZero() && !filter.Until.IsZero() && filter.Since.After(filter.Until) {
						return sdk.ToolResult{}, fmt.Errorf("invalid time range: since is after until")
					}
					items, err = fv.RecallMemoriesFiltered(ctx, filter)
				} else {
					items, err = mv.RecallMemories(ctx, scope, query, kind, args.Limit)
				}
				if err != nil {
					return sdk.ToolResult{}, err
				}
				if items == nil {
					items = []sdk.MemoryItem{}
				}
				return jsonResult(items)
			},
		},
		{
			Name:    "memory_correct",
			Summary: "纠偏长期记忆：创建引用 supersedes 的新条目并标记旧条目，支持 dry_run 预览与显式确认",
			Schema: json.RawMessage(`{"type":"object","properties":{` +
				`"target_id":{"type":"string"},"id":{"type":"string"},"scope":{"type":"string"},` +
				`"content":{"type":"string"},"kind":{"type":"string","enum":["fact","preference","episode","profile"]},` +
				`"tags":{"type":"array","items":{"type":"string"}},"source":{"type":"string"},` +
				`"confidence":{"type":"number","minimum":0,"maximum":1},"strength":{"type":"number","minimum":0,"maximum":2},` +
				`"frozen":{"type":"boolean"},"reason":{"type":"string"},"cross_scope":{"type":"boolean"},` +
				`"source_event_id":{"type":"string"},"source_message_seq":{"type":"integer","minimum":0},` +
				`"dry_run":{"type":"boolean"},"confirm":{"type":"boolean"}},` +
				`"required":["content"]}`),
			AdminOnly: true,
			Execute: func(ctx context.Context, call sdk.ToolCall) (sdk.ToolResult, error) {
				p.tracker.Inc("tool_memory_correct_calls", 1)
				p.tracker.Touch()
				mv, ok := p.view.(sdk.MemoryGovernance)
				if !ok {
					return sdk.ToolResult{}, fmt.Errorf("memory governance view is not available")
				}
				var args struct {
					TargetID         string   `json:"target_id"`
					ID               string   `json:"id"`
					Scope            string   `json:"scope"`
					Content          string   `json:"content"`
					Kind             string   `json:"kind"`
					Tags             []string `json:"tags"`
					Source           string   `json:"source"`
					Confidence       float64  `json:"confidence"`
					Strength         float64  `json:"strength"`
					Frozen           bool     `json:"frozen"`
					Reason           string   `json:"reason"`
					CrossScope       bool     `json:"cross_scope"`
					SourceEventID    string   `json:"source_event_id"`
					SourceMessageSeq int      `json:"source_message_seq"`
					DryRun           bool     `json:"dry_run"`
					Confirm          bool     `json:"confirm"`
				}
				if err := json.Unmarshal(call.Arguments, &args); err != nil {
					return sdk.ToolResult{}, fmt.Errorf("invalid memory_correct arguments: %w", err)
				}
				targetID, err := adminTargetID(args.TargetID, args.ID)
				if err != nil {
					return sdk.ToolResult{}, err
				}
				if strings.TrimSpace(args.Content) == "" {
					return sdk.ToolResult{}, fmt.Errorf("content is required")
				}
				scope, err := adminScope(args.Scope, call)
				if err != nil {
					return sdk.ToolResult{}, err
				}
				if err := validateAdminGovernance(call, scope, args.CrossScope, args.DryRun, args.Confirm); err != nil {
					return sdk.ToolResult{}, err
				}
				result, err := mv.CorrectMemory(ctx, sdk.MemoryGovernanceRequest{
					Scope: scope, TargetID: targetID, Content: strings.TrimSpace(args.Content),
					Kind: args.Kind, Tags: args.Tags, Source: args.Source, Confidence: args.Confidence,
					Strength: args.Strength, Frozen: args.Frozen, Reason: args.Reason,
					ActorID: string(call.Actor.ID), ActorIsAdmin: call.Actor.IsAdmin,
					SourceEventID: strings.TrimSpace(args.SourceEventID), SourceMessageSeq: args.SourceMessageSeq,
					CrossScope: args.CrossScope, DryRun: args.DryRun, Confirm: args.Confirm,
				})
				if err != nil {
					return sdk.ToolResult{}, err
				}
				return jsonResult(result)
			},
		},
		{
			Name:    "memory_forget",
			Summary: "软删除长期记忆（保留 tombstone），支持 dry_run 预览与显式确认",
			Schema: json.RawMessage(`{"type":"object","properties":{` +
				`"target_id":{"type":"string"},"id":{"type":"string"},"scope":{"type":"string"},` +
				`"reason":{"type":"string"},"cross_scope":{"type":"boolean"},` +
				`"dry_run":{"type":"boolean"},"confirm":{"type":"boolean"}}}`),
			AdminOnly: true,
			Execute: func(ctx context.Context, call sdk.ToolCall) (sdk.ToolResult, error) {
				p.tracker.Inc("tool_memory_forget_calls", 1)
				p.tracker.Touch()
				mv, ok := p.view.(sdk.MemoryGovernance)
				if !ok {
					return sdk.ToolResult{}, fmt.Errorf("memory governance view is not available")
				}
				var args struct {
					TargetID   string `json:"target_id"`
					ID         string `json:"id"`
					Scope      string `json:"scope"`
					Reason     string `json:"reason"`
					CrossScope bool   `json:"cross_scope"`
					DryRun     bool   `json:"dry_run"`
					Confirm    bool   `json:"confirm"`
				}
				if err := json.Unmarshal(call.Arguments, &args); err != nil {
					return sdk.ToolResult{}, fmt.Errorf("invalid memory_forget arguments: %w", err)
				}
				targetID, err := adminTargetID(args.TargetID, args.ID)
				if err != nil {
					return sdk.ToolResult{}, err
				}
				scope, err := adminScope(args.Scope, call)
				if err != nil {
					return sdk.ToolResult{}, err
				}
				if err := validateAdminGovernance(call, scope, args.CrossScope, args.DryRun, args.Confirm); err != nil {
					return sdk.ToolResult{}, err
				}
				result, err := mv.ForgetMemory(ctx, sdk.MemoryTargetRequest{
					Scope: scope, TargetID: targetID, Reason: args.Reason,
					ActorID: string(call.Actor.ID), ActorIsAdmin: call.Actor.IsAdmin,
					CrossScope: args.CrossScope, DryRun: args.DryRun, Confirm: args.Confirm,
				})
				if err != nil {
					return sdk.ToolResult{}, err
				}
				return jsonResult(result)
			},
		},
		{
			Name:    "memory_restore",
			Summary: "恢复 archived/superseded/deleted 长期记忆，检测双活与内容冲突",
			Schema: json.RawMessage(`{"type":"object","properties":{` +
				`"target_id":{"type":"string"},"id":{"type":"string"},"scope":{"type":"string"},` +
				`"reason":{"type":"string"},"cross_scope":{"type":"boolean"},` +
				`"dry_run":{"type":"boolean"},"confirm":{"type":"boolean"}}}`),
			AdminOnly: true,
			Execute: func(ctx context.Context, call sdk.ToolCall) (sdk.ToolResult, error) {
				p.tracker.Inc("tool_memory_restore_calls", 1)
				p.tracker.Touch()
				mv, ok := p.view.(sdk.MemoryGovernance)
				if !ok {
					return sdk.ToolResult{}, fmt.Errorf("memory governance view is not available")
				}
				var args struct {
					TargetID   string `json:"target_id"`
					ID         string `json:"id"`
					Scope      string `json:"scope"`
					Reason     string `json:"reason"`
					CrossScope bool   `json:"cross_scope"`
					DryRun     bool   `json:"dry_run"`
					Confirm    bool   `json:"confirm"`
				}
				if err := json.Unmarshal(call.Arguments, &args); err != nil {
					return sdk.ToolResult{}, fmt.Errorf("invalid memory_restore arguments: %w", err)
				}
				targetID, err := adminTargetID(args.TargetID, args.ID)
				if err != nil {
					return sdk.ToolResult{}, err
				}
				scope, err := adminScope(args.Scope, call)
				if err != nil {
					return sdk.ToolResult{}, err
				}
				if err := validateAdminGovernance(call, scope, args.CrossScope, args.DryRun, args.Confirm); err != nil {
					return sdk.ToolResult{}, err
				}
				result, err := mv.RestoreMemory(ctx, sdk.MemoryTargetRequest{
					Scope: scope, TargetID: targetID, Reason: args.Reason,
					ActorID: string(call.Actor.ID), ActorIsAdmin: call.Actor.IsAdmin,
					CrossScope: args.CrossScope, DryRun: args.DryRun, Confirm: args.Confirm,
				})
				if err != nil {
					return sdk.ToolResult{}, err
				}
				return jsonResult(result)
			},
		},
		{
			Name:    "learning_correct",
			Summary: "纠偏学习条目：创建引用 supersedes 的新条目并标记旧条目，记录审计与来源",
			Schema: json.RawMessage(`{"type":"object","properties":{` +
				`"target_id":{"type":"string"},"id":{"type":"string"},"scope":{"type":"string"},` +
				`"kind":{"type":"string","enum":["expression","jargon","skill"]},"title":{"type":"string"},` +
				`"content":{"type":"string"},"trigger":{"type":"string"},"tool_hints":{"type":"array","items":{"type":"string"}},` +
				`"tags":{"type":"array","items":{"type":"string"}},"confidence":{"type":"number","minimum":0,"maximum":1},` +
				`"status":{"type":"string","enum":["candidate","active","pinned"]},"frozen":{"type":"boolean"},` +
				`"reason":{"type":"string"},"cross_scope":{"type":"boolean"},` +
				`"source_event_id":{"type":"string"},"source_message_seq":{"type":"integer","minimum":0},` +
				`"dry_run":{"type":"boolean"},"confirm":{"type":"boolean"}}}`),
			AdminOnly: true,
			Execute: func(ctx context.Context, call sdk.ToolCall) (sdk.ToolResult, error) {
				p.tracker.Inc("tool_learning_correct_calls", 1)
				p.tracker.Touch()
				lv, ok := p.view.(sdk.LearningGovernance)
				if !ok {
					return sdk.ToolResult{}, fmt.Errorf("learning governance view is not available")
				}
				var args struct {
					TargetID         string   `json:"target_id"`
					ID               string   `json:"id"`
					Scope            string   `json:"scope"`
					Kind             string   `json:"kind"`
					Title            string   `json:"title"`
					Content          string   `json:"content"`
					Trigger          string   `json:"trigger"`
					ToolHints        []string `json:"tool_hints"`
					Tags             []string `json:"tags"`
					Confidence       float64  `json:"confidence"`
					Status           string   `json:"status"`
					Frozen           bool     `json:"frozen"`
					Reason           string   `json:"reason"`
					CrossScope       bool     `json:"cross_scope"`
					SourceEventID    string   `json:"source_event_id"`
					SourceMessageSeq int      `json:"source_message_seq"`
					DryRun           bool     `json:"dry_run"`
					Confirm          bool     `json:"confirm"`
				}
				if err := json.Unmarshal(call.Arguments, &args); err != nil {
					return sdk.ToolResult{}, fmt.Errorf("invalid learning_correct arguments: %w", err)
				}
				targetID, err := adminTargetID(args.TargetID, args.ID)
				if err != nil {
					return sdk.ToolResult{}, err
				}
				scope, err := adminScope(args.Scope, call)
				if err != nil {
					return sdk.ToolResult{}, err
				}
				if err := validateAdminGovernance(call, scope, args.CrossScope, args.DryRun, args.Confirm); err != nil {
					return sdk.ToolResult{}, err
				}
				result, err := lv.CorrectLearning(ctx, sdk.LearningCorrectionRequest{
					Scope: scope, TargetID: targetID, Kind: args.Kind, Title: args.Title,
					Content: strings.TrimSpace(args.Content), Trigger: args.Trigger,
					ToolHints: args.ToolHints, Tags: args.Tags, Confidence: args.Confidence,
					Status: args.Status, Frozen: args.Frozen, Reason: args.Reason,
					ActorID: string(call.Actor.ID), ActorIsAdmin: call.Actor.IsAdmin,
					SourceEventID: strings.TrimSpace(args.SourceEventID), SourceMessageSeq: args.SourceMessageSeq,
					CrossScope: args.CrossScope, DryRun: args.DryRun, Confirm: args.Confirm,
				})
				if err != nil {
					return sdk.ToolResult{}, err
				}
				return jsonResult(result)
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
	report.Details = map[string]any{"tools": len(p.Tools())}
	return report
}

func adminTargetID(targetID, id string) (string, error) {
	targetID = strings.TrimSpace(targetID)
	id = strings.TrimSpace(id)
	if targetID != "" && id != "" && targetID != id {
		return "", fmt.Errorf("target_id and id must match when both are provided")
	}
	if targetID != "" {
		return targetID, nil
	}
	if id != "" {
		return id, nil
	}
	return "", fmt.Errorf("target_id is required")
}

func adminScope(scope string, call sdk.ToolCall) (string, error) {
	scope = strings.TrimSpace(scope)
	if scope == "" {
		scope = strings.TrimSpace(string(call.Conversation.ID))
	}
	if scope == "" {
		return "", fmt.Errorf("scope is required when the conversation has no id")
	}
	return scope, nil
}

func validateAdminGovernance(call sdk.ToolCall, scope string, crossScope, dryRun, confirm bool) error {
	if crossScope && !call.Actor.IsAdmin {
		return fmt.Errorf("cross-scope cognitive writes require an administrator")
	}
	conversationScope := strings.TrimSpace(string(call.Conversation.ID))
	if conversationScope != "" && scope != conversationScope && (!crossScope || !call.Actor.IsAdmin) {
		return fmt.Errorf("scope differs from the current conversation; set cross_scope=true as an administrator")
	}
	if !dryRun && !confirm {
		return fmt.Errorf("explicit confirm=true is required; use dry_run=true to preview")
	}
	return nil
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
