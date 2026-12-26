package kernel_test

import (
	"bytes"
	"context"
	"log/slog"
	"strings"
	"testing"

	"icarosu/internal/kernel"
	"icarosu/internal/logger"
	"icarosu/internal/sdk"
	"icarosu/internal/sdk/testkit"
)

type reportingPlugin struct {
	report sdk.ModuleReport
}

func (p *reportingPlugin) ID() string { return "plugin.reporting" }
func (p *reportingPlugin) Report(ctx context.Context) sdk.ModuleReport {
	return p.report
}

func TestKernelModuleReportsCoverCoreAndPlugins(t *testing.T) {
	adapter := &plainAdapter{}
	k := kernel.New(kernel.Options{
		LLM:              &testkit.FakeLLM{Reply: "ok"},
		SchedulerWorkers: 2,
		SchedulerBuffer:  8,
	})
	rep := &reportingPlugin{report: sdk.ModuleReport{
		Counters:  map[string]int64{"calls": 3},
		Details:   map[string]any{"state": "ready"},
		LastError: "last problem",
	}}
	if err := k.Register(rep, &plainAdapterPlugin{adapter: adapter}); err != nil {
		t.Fatalf("Register: %v", err)
	}
	if err := k.Start(context.Background()); err != nil {
		t.Fatalf("Start: %v", err)
	}
	defer func() { _ = k.Stop(context.Background()) }()

	cancelJob := k.Runner().Go(context.Background(), sdk.Job{Name: "report-job"}, func(ctx context.Context) error {
		return nil
	})
	defer cancelJob()
	if _, err := k.HandleEvent(context.Background(), sdk.Event{
		ID:           "e1",
		Kind:         "message.created",
		Conversation: sdk.Conversation{ID: "qq:private:200", AdapterID: "plain", Kind: "private"},
		Actor:        sdk.Actor{ID: "qq:user:200", Name: "小明"},
		Self:         "qq:user:1",
		Parts:        []sdk.Part{{Type: sdk.PartText, Text: "hi"}},
	}); err != nil {
		t.Fatalf("HandleEvent: %v", err)
	}

	reports := k.ModuleReports(context.Background())
	byID := map[string]sdk.ModuleReport{}
	for _, r := range reports {
		byID[r.ID] = r
	}
	for _, id := range []string{"core.kernel", "core.scheduler", "core.tools", "core.actions", "core.runner", "core.agent", "plugin.reporting"} {
		if _, ok := byID[id]; !ok {
			t.Fatalf("missing report %q in %+v", id, reports)
		}
	}
	core := byID["core.kernel"]
	if core.Kind != "core" || core.Status != "running" || core.StartedAt == nil {
		t.Fatalf("unexpected kernel report: %+v", core)
	}
	if core.Counters["events_total"] < 1 || core.Counters["turns_total"] < 1 {
		t.Fatalf("expected event/turn counters: %+v", core.Counters)
	}
	if core.Details["plugins"] != 2 {
		t.Fatalf("expected 2 plugins in details: %+v", core.Details)
	}
	sched := byID["core.scheduler"]
	if sched.Status != "running" || sched.Details["workers"] != 2 || sched.Details["buffer"] != 8 {
		t.Fatalf("unexpected scheduler report: %+v", sched)
	}
	actions := byID["core.actions"]
	if actions.Counters["sent_total"] != 1 {
		t.Fatalf("unexpected actions report: %+v", actions)
	}
	runner := byID["core.runner"]
	if runner.Counters["started_total"] != 1 {
		t.Fatalf("unexpected runner report: %+v", runner)
	}
	plugin := byID["plugin.reporting"]
	if plugin.Kind != "plugin" || plugin.Status != "running" || plugin.Counters["calls"] != 3 || plugin.Details["state"] != "ready" || plugin.LastError != "last problem" {
		t.Fatalf("unexpected plugin report: %+v", plugin)
	}
	if plugin.StartedAt == nil {
		t.Fatalf("plugin StartedAt should come from kernel lifecycle: %+v", plugin)
	}
}

func TestKernelMetricsRecordTurnDecisionAndDuplicates(t *testing.T) {
	adapter := &plainAdapter{}
	k := kernel.New(kernel.Options{LLM: &testkit.FakeLLM{Reply: "ok"}})
	if err := k.Register(&reportingPlugin{}, &plainAdapterPlugin{adapter: adapter}); err != nil {
		t.Fatalf("Register: %v", err)
	}
	if err := k.Start(context.Background()); err != nil {
		t.Fatalf("Start: %v", err)
	}
	defer func() { _ = k.Stop(context.Background()) }()

	ev := sdk.Event{
		ID:           "dup-1",
		Kind:         "message.created",
		Conversation: sdk.Conversation{ID: "qq:private:200", AdapterID: "plain", Kind: "private"},
		Actor:        sdk.Actor{ID: "qq:user:200", Name: "小明"},
		Self:         "qq:user:1",
		Parts:        []sdk.Part{{Type: sdk.PartText, Text: "hello"}},
	}
	if _, err := k.HandleEvent(context.Background(), ev); err != nil {
		t.Fatalf("HandleEvent: %v", err)
	}
	if _, err := k.HandleEvent(context.Background(), ev); err != nil {
		t.Fatalf("HandleEvent dup: %v", err)
	}
	metrics := k.Metrics()
	if metrics["events_total"] != 2 || metrics["events_duplicate_total"] != 1 {
		t.Fatalf("unexpected event metrics: %+v", metrics)
	}
	if metrics["turns_total"] != 1 || metrics["turns_reply_total"] != 1 {
		t.Fatalf("unexpected turn metrics: %+v", metrics)
	}
	if metrics["actions_total"] != 1 || metrics["action_errors_total"] != 0 {
		t.Fatalf("expected actions counter without adapter error: %+v", metrics)
	}
}

func TestSchedulerStatsAndLogs(t *testing.T) {
	var out bytes.Buffer
	log := slog.New(slog.NewTextHandler(&out, &slog.HandlerOptions{Level: slog.LevelDebug}))
	metrics := &kernel.Metrics{}
	done := make(chan struct{})
	s := kernel.NewSchedulerWithOptions(context.Background(), 1, 1, func(ctx context.Context, ev sdk.Event) error {
		close(done)
		return nil
	}, kernel.SchedulerOptions{Logger: log, Metrics: metrics})
	if err := s.Submit(context.Background(), sdk.Event{ID: "e1", Conversation: sdk.Conversation{ID: "c1"}}); err != nil {
		t.Fatalf("Submit: %v", err)
	}
	<-done
	if err := s.Close(context.Background()); err != nil {
		t.Fatalf("Close: %v", err)
	}
	stats := s.Stats()
	if stats.Submitted != 1 || stats.Processed != 1 || stats.Dropped != 0 {
		t.Fatalf("unexpected scheduler stats: %+v", stats)
	}
	if metrics.SchedulerSubmitted.Load() != 1 || metrics.SchedulerProcessed.Load() != 1 {
		t.Fatalf("unexpected metrics: %+v", metrics.Snapshot())
	}
	text := out.String()
	if !strings.Contains(text, "event submitted") || !strings.Contains(text, "event processed") {
		t.Fatalf("expected scheduler debug logs, got %q", text)
	}
}

func TestSchedulerBackpressureIncrementsDropped(t *testing.T) {
	var out bytes.Buffer
	log, buf := logger.NewRuntime("debug", &out, 100)
	block := make(chan struct{})
	started := make(chan struct{})
	s := kernel.NewSchedulerWithOptions(context.Background(), 1, 1, func(ctx context.Context, ev sdk.Event) error {
		if ev.ID == "e1" {
			close(started)
			<-block
		}
		return nil
	}, kernel.SchedulerOptions{Logger: log})
	defer func() {
		close(block)
		_ = s.Close(context.Background())
	}()
	if err := s.Submit(context.Background(), sdk.Event{ID: "e1", Conversation: sdk.Conversation{ID: "c1"}}); err != nil {
		t.Fatalf("Submit e1: %v", err)
	}
	<-started
	if err := s.Submit(context.Background(), sdk.Event{ID: "e2", Conversation: sdk.Conversation{ID: "c1"}}); err != nil {
		t.Fatalf("Submit e2: %v", err)
	}
	if err := s.Submit(context.Background(), sdk.Event{ID: "e3", Conversation: sdk.Conversation{ID: "c1"}}); err != kernel.ErrBackpressure {
		t.Fatalf("expected backpressure, got %v", err)
	}
	stats := s.Stats()
	if stats.Dropped != 1 {
		t.Fatalf("expected 1 dropped, got %+v", stats)
	}
	entries := buf.RecentEntries(0, "warn", "", "scheduler queue is full")
	if len(entries) == 0 {
		t.Fatalf("expected warn log for backpressure, got %+v", buf.RecentEntries(0, "", "", ""))
	}
}
