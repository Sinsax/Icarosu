package kernel

import (
	"context"
	"time"

	"icarosu/internal/sdk"
)

// ModuleReports 实现 sdk.ModuleView，返回内核、服务与全部插件的运行上报。
func (k *Kernel) ModuleReports(ctx context.Context) []sdk.ModuleReport {
	now := time.Now()
	metrics := k.metrics.Snapshot()

	k.engineMu.RLock()
	engineReady := k.engine != nil
	k.engineMu.RUnlock()
	k.schedMu.RLock()
	sched := k.scheduler
	k.schedMu.RUnlock()
	k.traceMu.Lock()
	traceCount := len(k.traces)
	k.traceMu.Unlock()
	k.healthMu.Lock()
	health := k.aggregateHealthLocked(ctx)
	k.healthMu.Unlock()

	reports := []sdk.ModuleReport{{
		ID:           "core.kernel",
		Name:         "kernel",
		Kind:         "core",
		Status:       statusFromBool(k.started),
		Health:       health,
		StartedAt:    timePtr(k.startedAt),
		LastActivity: &now,
		Counters:     metrics,
		Details: map[string]any{
			"started":            k.started,
			"engine":             engineReady,
			"plugins":            len(k.reg.order),
			"adapters":           len(k.actions.List()),
			"traces":             traceCount,
			"trace_limit":        k.traceLimit,
			"max_context_tokens": k.opts.MaxContextTokens,
		},
	}}

	schedDetails := map[string]any{
		"workers": k.opts.SchedulerWorkers,
		"buffer":  k.opts.SchedulerBuffer,
		"running": sched != nil,
	}
	schedStatus := "stopped"
	if sched != nil {
		schedStatus = "running"
		schedDetails["queues"] = sched.QueueCount()
		schedDetails["queued_events"] = sched.QueuedEvents()
	}
	schedCounters := map[string]int64{
		"submitted_total": metrics["scheduler_submitted_total"],
		"processed_total": metrics["scheduler_processed_total"],
		"dropped_total":   metrics["scheduler_dropped_total"],
	}
	if sched != nil {
		snap := sched.Stats()
		schedCounters["submitted_total"] = snap.Submitted
		schedCounters["processed_total"] = snap.Processed
		schedCounters["dropped_total"] = snap.Dropped
	}
	reports = append(reports, sdk.ModuleReport{
		ID:       "core.scheduler",
		Name:     "scheduler",
		Kind:     "core",
		Status:   schedStatus,
		Health:   sdk.Healthy(),
		Counters: schedCounters,
		Details:  schedDetails,
	})

	toolDetails := map[string]any{}
	toolStats := k.tools.StatsSnapshot()
	for name, st := range toolStats {
		toolDetails[name] = map[string]any{"calls": st.calls, "errors": st.errors, "last_error": st.last}
	}
	reports = append(reports, sdk.ModuleReport{
		ID:     "core.tools",
		Name:   "tools",
		Kind:   "core",
		Status: statusFromBool(k.started),
		Health: sdk.Healthy(),
		Counters: map[string]int64{
			"calls_total":  metrics["tool_calls_total"],
			"errors_total": metrics["tool_errors_total"],
		},
		Details: map[string]any{
			"count": len(k.tools.Names()),
			"tools": toolDetails,
		},
	})

	adapters := k.actions.List()
	adapterIDs := make([]string, 0, len(adapters))
	for _, a := range adapters {
		adapterIDs = append(adapterIDs, a.ID())
	}
	reports = append(reports, sdk.ModuleReport{
		ID:     "core.actions",
		Name:   "actions",
		Kind:   "core",
		Status: statusFromBool(k.started),
		Health: sdk.Healthy(),
		Counters: map[string]int64{
			"sent_total":   metrics["actions_total"],
			"errors_total": metrics["action_errors_total"],
		},
		Details: map[string]any{
			"adapters": adapterIDs,
		},
	})

	runnerCounters := map[string]int64{
		"started_total": metrics["jobs_started_total"],
		"failed_total":  metrics["jobs_failed_total"],
		"dropped_total": metrics["jobs_dropped_total"],
	}
	runnerDetails := map[string]any{"workers": k.opts.RunnerWorkers}
	if k.runner != nil {
		runnerDetails["inflight"] = k.runner.inflightCount()
	}
	reports = append(reports, sdk.ModuleReport{
		ID:       "core.runner",
		Name:     "runner",
		Kind:     "core",
		Status:   statusFromBool(k.started),
		Health:   sdk.Healthy(),
		Counters: runnerCounters,
		Details:  runnerDetails,
	})

	reports = append(reports, sdk.ModuleReport{
		ID:     "core.agent",
		Name:   "agent",
		Kind:   "core",
		Status: statusFromBool(k.started),
		Health: sdk.Healthy(),
		Counters: map[string]int64{
			"tasks_total":  metrics["agent_tasks_total"],
			"errors_total": metrics["agent_errors_total"],
		},
	})

	for _, id := range k.reg.order {
		rec := k.reg.records[id]
		if rec == nil {
			continue
		}
		report := sdk.ModuleReport{
			ID:        id,
			Name:      pluginName(rec.plugin),
			Kind:      "plugin",
			Status:    statusFromBool(rec.running),
			Health:    k.getHealth(id),
			StartedAt: timePtr(rec.startedAt),
			LastError: rec.lastError,
		}
		if reporter, ok := rec.plugin.(sdk.Reporter); ok {
			sub := reporter.Report(ctx)
			if sub.Status != "" {
				report.Status = sub.Status
			}
			if !rec.running && report.Status == "running" {
				report.Status = "stopped"
			}
			if sub.Message != "" {
				report.Message = sub.Message
			}
			// 内核记录的健康状态（启动失败/健康检查）优先；内核健康时允许插件上报降级/错误。
			if report.Health.Status == sdk.HealthOK && sub.Health.Status != "" {
				report.Health = sub.Health
			}
			if sub.LastActivity != nil {
				report.LastActivity = sub.LastActivity
			}
			if sub.LastError != "" {
				report.LastError = sub.LastError
			}
			if len(sub.Counters) > 0 {
				report.Counters = sub.Counters
			}
			if len(sub.Details) > 0 {
				report.Details = sub.Details
			}
		}
		reports = append(reports, report)
	}
	return reports
}

func (k *Kernel) aggregateHealthLocked(ctx context.Context) sdk.Health {
	overall := sdk.Healthy()
	for _, id := range k.reg.order {
		rec := k.reg.records[id]
		if rec == nil {
			continue
		}
		h := k.callHealth(ctx, rec.plugin)
		switch h.Status {
		case sdk.HealthFailed:
			overall = sdk.Health{Status: sdk.HealthFailed, Message: "plugin " + id + " failed", CheckedAt: k.opts.Clock.Now()}
		case sdk.HealthDegraded:
			if overall.Status == sdk.HealthOK {
				overall = sdk.Health{Status: sdk.HealthDegraded, Message: "plugin " + id + " degraded", CheckedAt: k.opts.Clock.Now()}
			}
		}
	}
	return overall
}

func statusFromBool(running bool) string {
	if running {
		return "running"
	}
	return "stopped"
}

func timePtr(t time.Time) *time.Time {
	if t.IsZero() {
		return nil
	}
	return &t
}

var _ sdk.ModuleView = (*Kernel)(nil)
