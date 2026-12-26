package timeplugin

import (
	"context"
	_ "embed"
	"encoding/json"
	"time"

	"icarosu/internal/sdk"
)

//go:embed MANUAL.md
var manual string

//go:embed manuals/time_now.md
var timeNowManual string

//go:embed schemas/time_now.json
var timeNowSchema []byte

// Plugin 是最小示例插件：只暴露一个纯函数工具。
type Plugin struct {
	clock sdk.Clock
}

// New 创建时间插件。
func New() sdk.Plugin { return &Plugin{} }

func NewWithClock(clock sdk.Clock) sdk.Plugin { return &Plugin{clock: clock} }

func (p *Plugin) ID() string { return "tool.time" }

// Tools 实现 sdk.ToolProvider。
func (p *Plugin) Tools() []sdk.Tool {
	return []sdk.Tool{{
		Name:    "time_now",
		Summary: "获取当前日期和时间",
		Schema:  json.RawMessage(timeNowSchema),
		Manual:  timeNowManual,
		Execute: func(ctx context.Context, call sdk.ToolCall) (sdk.ToolResult, error) {
			now := time.Now()
			if p.clock != nil {
				now = p.clock.Now()
			}
			return sdk.Text(now.Format("2006-01-02 15:04:05 Monday")), nil
		},
	}}
}

var _ sdk.Plugin = (*Plugin)(nil)
var _ sdk.ToolProvider = (*Plugin)(nil)

// Manual 返回插件手册，供测试/文档使用。
func Manual() string { return manual }

func (p *Plugin) Manual() string { return manual }
