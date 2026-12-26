package system

import (
	"context"
	"encoding/json"

	"icarosu/internal/sdk"
)

type Plugin struct{}

func New() sdk.Plugin { return &Plugin{} }

func (p *Plugin) ID() string { return "tool.system" }

func (p *Plugin) Tools() []sdk.Tool {
	return []sdk.Tool{{
		Name:    "system_ping",
		Summary: "连通性测试，返回 pong",
		Schema:  json.RawMessage("{\"type\":\"object\",\"properties\":{}}"),
		Execute: func(ctx context.Context, call sdk.ToolCall) (sdk.ToolResult, error) {
			return sdk.Text("pong"), nil
		},
	}}
}

var _ sdk.Plugin = (*Plugin)(nil)
var _ sdk.ToolProvider = (*Plugin)(nil)
