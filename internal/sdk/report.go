package sdk

import (
	"context"
	"time"
)

// ModuleReport 是模块/插件的运行上报快照。
type ModuleReport struct {
	ID           string           `json:"id"`
	Name         string           `json:"name,omitempty"`
	Kind         string           `json:"kind"`
	Status       string           `json:"status"`
	Message      string           `json:"message,omitempty"`
	Health       Health           `json:"health"`
	StartedAt    *time.Time       `json:"started_at,omitempty"`
	LastActivity *time.Time       `json:"last_activity,omitempty"`
	LastError    string           `json:"last_error,omitempty"`
	Counters     map[string]int64 `json:"counters,omitempty"`
	Details      map[string]any   `json:"details,omitempty"`
}

// Reporter 是可选接口：模块/插件暴露自己的运行状态与计数器。
type Reporter interface {
	Report(ctx context.Context) ModuleReport
}

// LogEntry 是暴露给管理界面的日志条目。
type LogEntry struct {
	Time    time.Time      `json:"time"`
	Level   string         `json:"level"`
	Module  string         `json:"module,omitempty"`
	Message string         `json:"message"`
	Line    string         `json:"line"`
	Fields  map[string]any `json:"fields,omitempty"`
}

// LogFilter 是日志查询过滤条件。Level 表示最低级别。
type LogFilter struct {
	Limit  int    `json:"limit"`
	Level  string `json:"level"`
	Module string `json:"module"`
	Search string `json:"search"`
}

// LogSource 是可选接口：暴露最近日志。
type LogSource interface {
	RecentLogs(filter LogFilter) []LogEntry
}

// ModuleView 是可选接口：暴露模块运行上报。
type ModuleView interface {
	ModuleReports(ctx context.Context) []ModuleReport
}

// AdapterStatus 是适配器的运行状态快照。
type AdapterStatus struct {
	ID           string           `json:"id"`
	Name         string           `json:"name,omitempty"`
	State        string           `json:"state"`
	Enabled      bool             `json:"enabled"`
	Connected    bool             `json:"connected"`
	StartedAt    *time.Time       `json:"started_at,omitempty"`
	LastActivity *time.Time       `json:"last_activity,omitempty"`
	LastError    string           `json:"last_error,omitempty"`
	Counters     map[string]int64 `json:"counters,omitempty"`
	Config       map[string]any   `json:"config,omitempty"`
}

// AdapterController 是可选接口：允许管理界面查看和控制适配器。
type AdapterController interface {
	AdapterStatuses() []AdapterStatus
	StartAdapter(ctx context.Context, id string) error
	StopAdapter(ctx context.Context, id string) error
	RestartAdapter(ctx context.Context, id string) error
	UpdateAdapterConfig(ctx context.Context, id string, patch map[string]any) (AdapterStatus, error)
}
