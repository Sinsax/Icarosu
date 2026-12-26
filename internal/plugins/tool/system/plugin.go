package system

import (
	"context"
	"encoding/json"

	"icarosu/internal/observe"
	"icarosu/internal/sdk"
)

type Plugin struct {
	tracker *observe.Tracker
}

func New() sdk.Plugin {
	tracker := observe.New("tool.system", "plugin")
	tracker.SetDetail("tools", 1)
	return &Plugin{tracker: tracker}
}

func (p *Plugin) ID() string { return "tool.system" }

func (p *Plugin) Tools() []sdk.Tool {
	return []sdk.Tool{{
		Name:    "system_ping",
		Summary: "连通性测试，返回 pong",
		Schema:  json.RawMessage("{\"type\":\"object\",\"properties\":{}}"),
		Execute: func(ctx context.Context, call sdk.ToolCall) (sdk.ToolResult, error) {
			p.tracker.Inc("calls", 1)
			p.tracker.Touch()
			return sdk.Text("pong"), nil
		},
	}}
}

// Report 实现 sdk.Reporter。
func (p *Plugin) Report(ctx context.Context) sdk.ModuleReport { return p.tracker.Report() }

var _ sdk.Plugin = (*Plugin)(nil)
var _ sdk.Reporter = (*Plugin)(nil)
var _ sdk.ToolProvider = (*Plugin)(nil)
