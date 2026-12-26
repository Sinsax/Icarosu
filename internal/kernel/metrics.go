package kernel

import "sync/atomic"

// Metrics 是内核运行指标。
type Metrics struct {
	Events        atomic.Int64
	EventsDup     atomic.Int64
	EventsDropped atomic.Int64

	Turns        atomic.Int64
	TurnErrors   atomic.Int64
	TurnsReply   atomic.Int64
	TurnsSilent  atomic.Int64
	TurnsObserve atomic.Int64
	TurnsDefer   atomic.Int64

	ToolCalls    atomic.Int64
	ToolErrors   atomic.Int64
	Actions      atomic.Int64
	ActionErrors atomic.Int64

	JobsStarted atomic.Int64
	JobsFailed  atomic.Int64
	JobsDropped atomic.Int64

	AgentTasks  atomic.Int64
	AgentErrors atomic.Int64

	SchedulerSubmitted atomic.Int64
	SchedulerProcessed atomic.Int64
	SchedulerDropped   atomic.Int64
}

func (m *Metrics) Snapshot() map[string]int64 {
	if m == nil {
		return map[string]int64{}
	}
	return map[string]int64{
		"events_total":              m.Events.Load(),
		"events_duplicate_total":    m.EventsDup.Load(),
		"events_dropped_total":      m.EventsDropped.Load(),
		"turns_total":               m.Turns.Load(),
		"turn_errors_total":         m.TurnErrors.Load(),
		"turns_reply_total":         m.TurnsReply.Load(),
		"turns_silent_total":        m.TurnsSilent.Load(),
		"turns_observe_total":       m.TurnsObserve.Load(),
		"turns_defer_total":         m.TurnsDefer.Load(),
		"tool_calls_total":          m.ToolCalls.Load(),
		"tool_errors_total":         m.ToolErrors.Load(),
		"actions_total":             m.Actions.Load(),
		"action_errors_total":       m.ActionErrors.Load(),
		"jobs_started_total":        m.JobsStarted.Load(),
		"jobs_failed_total":         m.JobsFailed.Load(),
		"jobs_dropped_total":        m.JobsDropped.Load(),
		"agent_tasks_total":         m.AgentTasks.Load(),
		"agent_errors_total":        m.AgentErrors.Load(),
		"scheduler_submitted_total": m.SchedulerSubmitted.Load(),
		"scheduler_processed_total": m.SchedulerProcessed.Load(),
		"scheduler_dropped_total":   m.SchedulerDropped.Load(),
	}
}
