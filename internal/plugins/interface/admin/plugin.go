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
	}
}

func (p *Plugin) Manual() string { return manual }

// Report 实现 sdk.Reporter。
func (p *Plugin) Report(ctx context.Context) sdk.ModuleReport {
	report := p.tracker.Report()
	report.Details = map[string]any{"tools": 7}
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
