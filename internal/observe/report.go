// Package observe 提供模块运行上报的轻量实现。
package observe

import (
	"sync"
	"time"

	"icarosu/internal/sdk"
)

// Tracker 线程安全地记录模块状态、计数器、最近活动与最近错误。
type Tracker struct {
	mu           sync.Mutex
	report       sdk.ModuleReport
	lastActivity time.Time
}

// New 创建一个 Tracker。
func New(id, kind string) *Tracker {
	return &Tracker{
		report: sdk.ModuleReport{
			ID:       id,
			Name:     id,
			Kind:     kind,
			Status:   "running",
			Health:   sdk.Healthy(),
			Counters: make(map[string]int64),
			Details:  make(map[string]any),
		},
	}
}

// Inc 增加计数器的值。
func (t *Tracker) Inc(name string, delta int64) {
	if t == nil || name == "" {
		return
	}
	t.mu.Lock()
	if t.report.Counters == nil {
		t.report.Counters = make(map[string]int64)
	}
	t.report.Counters[name] += delta
	t.mu.Unlock()
}

// Touch 更新最近活动时间。
func (t *Tracker) Touch() {
	if t == nil {
		return
	}
	now := time.Now()
	t.mu.Lock()
	t.lastActivity = now
	t.mu.Unlock()
}

// SetError 记录最近错误并更新时间。
func (t *Tracker) SetError(err error) {
	if t == nil || err == nil {
		return
	}
	now := time.Now()
	t.mu.Lock()
	t.report.LastError = err.Error()
	t.lastActivity = now
	t.mu.Unlock()
}

// SetErrorMessage 记录最近错误文本。
func (t *Tracker) SetErrorMessage(msg string) {
	if t == nil || msg == "" {
		return
	}
	now := time.Now()
	t.mu.Lock()
	t.report.LastError = msg
	t.lastActivity = now
	t.mu.Unlock()
}

// ClearError 清除最近错误。
func (t *Tracker) ClearError() {
	if t == nil {
		return
	}
	t.mu.Lock()
	t.report.LastError = ""
	t.mu.Unlock()
}

// SetStatus 设置模块状态与消息。
func (t *Tracker) SetStatus(status, message string) {
	if t == nil {
		return
	}
	t.mu.Lock()
	t.report.Status = status
	t.report.Message = message
	t.mu.Unlock()
}

// SetHealth 设置健康快照。
func (t *Tracker) SetHealth(h sdk.Health) {
	if t == nil {
		return
	}
	t.mu.Lock()
	t.report.Health = h
	t.mu.Unlock()
}

// SetDetail 设置单个详情字段。
func (t *Tracker) SetDetail(key string, value any) {
	if t == nil || key == "" {
		return
	}
	t.mu.Lock()
	if t.report.Details == nil {
		t.report.Details = make(map[string]any)
	}
	t.report.Details[key] = value
	t.mu.Unlock()
}

// SetDetails 批量设置详情字段。
func (t *Tracker) SetDetails(details map[string]any) {
	if t == nil || len(details) == 0 {
		return
	}
	t.mu.Lock()
	if t.report.Details == nil {
		t.report.Details = make(map[string]any)
	}
	for k, v := range details {
		t.report.Details[k] = v
	}
	t.mu.Unlock()
}

// MarkStart 记录模块启动时间并置为 running。
func (t *Tracker) MarkStart() {
	if t == nil {
		return
	}
	now := time.Now()
	t.mu.Lock()
	t.report.StartedAt = &now
	t.report.Status = "running"
	t.mu.Unlock()
}

// MarkStop 标记模块已停止。
func (t *Tracker) MarkStop() {
	if t == nil {
		return
	}
	t.mu.Lock()
	t.report.Status = "stopped"
	t.mu.Unlock()
}

// MarkDisabled 标记模块已禁用。
func (t *Tracker) MarkDisabled() {
	if t == nil {
		return
	}
	t.mu.Lock()
	t.report.Status = "disabled"
	t.mu.Unlock()
}

// Report 返回当前快照。
func (t *Tracker) Report() sdk.ModuleReport {
	if t == nil {
		return sdk.ModuleReport{}
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	out := t.report
	if len(t.report.Counters) > 0 {
		out.Counters = make(map[string]int64, len(t.report.Counters))
		for k, v := range t.report.Counters {
			out.Counters[k] = v
		}
	}
	if len(t.report.Details) > 0 {
		out.Details = make(map[string]any, len(t.report.Details))
		for k, v := range t.report.Details {
			out.Details[k] = v
		}
	}
	if !t.lastActivity.IsZero() {
		at := t.lastActivity
		out.LastActivity = &at
	}
	return out
}

// Snapshot 返回当前快照（Report 的别名）。
func (t *Tracker) Snapshot() sdk.ModuleReport { return t.Report() }
