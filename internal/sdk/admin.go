package sdk

import (
	"context"
	"encoding/json"
)

// PluginStatus 是内核暴露给管理界面的插件状态。
type PluginStatus struct {
	ID        string
	Name      string
	HasManual bool
	Enabled   bool
	Health    Health
}

// AdminView 是 interface 插件可读取的内核只读视图。
type AdminView interface {
	PluginStatuses() []PluginStatus
	PluginManual(id string) (string, bool)
	ToolManual(name string) (string, bool)
	ToolSchema(name string) (json.RawMessage, bool)
	Health(ctx context.Context) Health
	RecentTraces(limit int) []Trace
	Metrics() map[string]int64
}
