package attention_test

import (
	"context"
	"reflect"
	"testing"
	"time"

	"icarosu/internal/kernel"
	"icarosu/internal/plugins/drive/attention"
	"icarosu/internal/sdk"
	"icarosu/internal/sdk/testkit"
)

func startAttentionKernel(t *testing.T, p sdk.Plugin) *kernel.Kernel {
	t.Helper()
	k := kernel.New(kernel.Options{LLM: &testkit.FakeLLM{Reply: "ok"}})
	if err := k.Register(p); err != nil {
		t.Fatalf("Register: %v", err)
	}
	if err := k.Start(context.Background()); err != nil {
		t.Fatalf("Start: %v", err)
	}
	t.Cleanup(func() { _ = k.Stop(context.Background()) })
	return k
}

func TestKernelAttentionHardTriggerCancelsPendingDeferredReplay(t *testing.T) {
	clock := testkit.NewFakeClock(time.Unix(1000, 0))
	p := attention.NewWithOptions(attention.Config{
		Keywords:                       []string{"伊卡洛斯"},
		Mode:                           attention.ModeActive,
		RandomProbability:              1,
		RandomCooldownSeconds:          1,
		MaxConsecutiveProactiveReplies: 10,
		ProactiveStreakResetSeconds:    60,
		ProactiveWindowSeconds:         60,
		ProactiveWindowBudget:          10,
		MaxDeferAttempts:               3,
	}, attention.Options{Clock: clock, Random: &sequenceRandom{values: []float64{0}}})

	seed := groupEvent("seed-hard-cancel", "conv:hard-cancel")
	if d, err := p.(sdk.Decider).Decide(context.Background(), &sdk.Turn{Event: seed, Trace: &sdk.Trace{}}); err != nil || d.Kind != sdk.DecisionReply {
		t.Fatalf("seed Decide: decision=%+v err=%v", d, err)
	}
	clock.Advance(900 * time.Millisecond)
	k := startAttentionKernel(t, p)

	soft := groupEvent("soft-hard-cancel", "conv:hard-cancel")
	res, err := k.HandleEvent(context.Background(), soft)
	if err != nil {
		t.Fatalf("soft HandleEvent: %v", err)
	}
	if res.Decision.Kind != sdk.DecisionDefer || res.Decision.Defer == nil || res.Decision.Defer.CancelKey == "" {
		t.Fatalf("expected keyed defer, got %+v", res.Decision)
	}

	hard := groupEvent("hard-cancel", "conv:hard-cancel")
	hard.Parts = []sdk.Part{{Type: sdk.PartText, Text: "伊卡洛斯在吗"}}
	hardRes, err := k.HandleEvent(context.Background(), hard)
	if err != nil {
		t.Fatalf("hard HandleEvent: %v", err)
	}
	if hardRes.Decision.Kind != sdk.DecisionReply || len(hardRes.Decision.CancelDeferrals) != 1 {
		t.Fatalf("hard trigger did not cancel pending deferral: %+v", hardRes.Decision)
	}

	time.Sleep(180 * time.Millisecond)
	if traces := k.RecentTraces(10); len(traces) != 2 {
		t.Fatalf("cancelled deferred replay reached kernel: got %d traces", len(traces))
	}
}

func TestKernelAttentionDefersReplayIsBoundedAndReportMatchesTerminalDecision(t *testing.T) {
	clock := testkit.NewFakeClock(time.Unix(2000, 0))
	p := attention.NewWithOptions(attention.Config{
		Mode:                           attention.ModeActive,
		RandomProbability:              1,
		RandomCooldownSeconds:          1,
		MaxConsecutiveProactiveReplies: 10,
		ProactiveStreakResetSeconds:    60,
		ProactiveWindowSeconds:         60,
		ProactiveWindowBudget:          10,
		MaxDeferAttempts:               2,
	}, attention.Options{Clock: clock, Random: &sequenceRandom{values: []float64{0}}})

	seed := groupEvent("seed-bounded", "conv:bounded")
	if d, err := p.(sdk.Decider).Decide(context.Background(), &sdk.Turn{Event: seed, Trace: &sdk.Trace{}}); err != nil || d.Kind != sdk.DecisionReply {
		t.Fatalf("seed Decide: decision=%+v err=%v", d, err)
	}
	clock.Advance(900 * time.Millisecond)
	k := startAttentionKernel(t, p)

	res, err := k.HandleEvent(context.Background(), groupEvent("bounded", "conv:bounded"))
	if err != nil || res.Decision.Kind != sdk.DecisionDefer {
		t.Fatalf("initial HandleEvent: decision=%+v err=%v", res.Decision, err)
	}

	deadline := time.Now().Add(2 * time.Second)
	for len(k.RecentTraces(10)) < 3 && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	time.Sleep(180 * time.Millisecond)
	traces := k.RecentTraces(10)
	if len(traces) != 3 {
		t.Fatalf("expected bounded 2 deferred replays (3 total traces), got %d", len(traces))
	}
	last := traces[0]
	if last.Decision.Kind != sdk.DecisionObserve || last.Decision.Reason != "defer_max_attempts" {
		t.Fatalf("terminal deferred decision = %+v", last.Decision)
	}
	if last.Attention == nil || last.Attention.FinalDecision != sdk.DecisionObserve || last.Attention.FinalReason != "defer_max_attempts" {
		t.Fatalf("attention terminal trace not synchronized: %+v", last.Attention)
	}
	report := p.(sdk.Reporter).Report(context.Background())
	if report.Details["last_decision"] != string(sdk.DecisionObserve) || report.Details["last_reason"] != "defer_max_attempts" {
		t.Fatalf("report does not match terminal plugin decision: %+v", report.Details)
	}
}

func TestKernelAttentionShadowDoesNotChangeActionSequence(t *testing.T) {
	type actionSummary struct {
		decision sdk.DecisionKind
		reason   string
		actions  int
		texts    []string
	}
	run := func(mode string) ([]actionSummary, []*sdk.TraceAttention) {
		clock := testkit.NewFakeClock(time.Unix(3000, 0))
		p := attention.NewWithOptions(attention.Config{
			Keywords:                       []string{"伊卡洛斯"},
			Mode:                           mode,
			RandomProbability:              1,
			RandomCooldownSeconds:          1,
			MaxConsecutiveProactiveReplies: 10,
			ProactiveStreakResetSeconds:    60,
			ProactiveWindowSeconds:         60,
			ProactiveWindowBudget:          1,
			MaxDeferAttempts:               3,
		}, attention.Options{Clock: clock, Random: &sequenceRandom{values: []float64{0}}})
		k := startAttentionKernel(t, p)
		events := []sdk.Event{
			groupEvent("shadow-1", "conv:shadow"),
			groupEvent("shadow-2", "conv:shadow"),
			groupEvent("shadow-3", "conv:shadow"),
		}
		events[2].Parts = []sdk.Part{{Type: sdk.PartText, Text: "伊卡洛斯在吗"}}
		out := make([]actionSummary, 0, len(events))
		attentionTraces := make([]*sdk.TraceAttention, 0, len(events))
		for i, ev := range events {
			if i == 1 {
				clock.Advance(2 * time.Second)
			}
			res, err := k.HandleEvent(context.Background(), ev)
			if err != nil {
				t.Fatalf("HandleEvent(%s): %v", ev.ID, err)
			}
			summary := actionSummary{decision: res.Decision.Kind, reason: res.Decision.Reason, actions: len(res.Actions)}
			for _, action := range res.Actions {
				for _, part := range action.Parts {
					summary.texts = append(summary.texts, part.Text)
				}
			}
			out = append(out, summary)
			if res.Trace != nil && res.Trace.Attention != nil {
				copy := *res.Trace.Attention
				attentionTraces = append(attentionTraces, &copy)
			}
		}
		return out, attentionTraces
	}

	offActions, _ := run(attention.ModeOff)
	shadowActions, shadowTraces := run(attention.ModeShadow)
	if !reflect.DeepEqual(offActions, shadowActions) {
		t.Fatalf("shadow changed action sequence:\noff=%+v\nshadow=%+v", offActions, shadowActions)
	}
	if len(shadowTraces) != 3 || shadowTraces[1].WouldDecision != sdk.DecisionDefer ||
		shadowTraces[1].WouldReason != "proactive_window_budget" || shadowTraces[1].FinalDecision != sdk.DecisionReply {
		t.Fatalf("shadow did not record virtual divergence: %+v", shadowTraces)
	}
}

func TestKernelAttentionOffDeferredTimerDoesNotBlockStop(t *testing.T) {
	clock := testkit.NewFakeClock(time.Unix(4000, 0))
	p := attention.NewWithOptions(attention.Config{
		Mode:                  attention.ModeOff,
		RandomProbability:     1,
		RandomCooldownSeconds: 60,
	}, attention.Options{Clock: clock, Random: &sequenceRandom{values: []float64{0}}})
	k := kernel.New(kernel.Options{LLM: &testkit.FakeLLM{Reply: "ok"}})
	if err := k.Register(p); err != nil {
		t.Fatalf("Register: %v", err)
	}
	if err := k.Start(context.Background()); err != nil {
		t.Fatalf("Start: %v", err)
	}
	first, err := k.HandleEvent(context.Background(), groupEvent("off-seed", "conv:off-stop"))
	if err != nil || first.Decision.Kind != sdk.DecisionReply {
		t.Fatalf("seed HandleEvent: decision=%+v err=%v", first.Decision, err)
	}
	second, err := k.HandleEvent(context.Background(), groupEvent("off-deferred", "conv:off-stop"))
	if err != nil || second.Decision.Kind != sdk.DecisionDefer || second.Decision.Defer == nil || second.Decision.Defer.CancelKey != "" {
		t.Fatalf("expected legacy unkeyed defer, got decision=%+v err=%v", second.Decision, err)
	}
	done := make(chan error, 1)
	go func() { done <- k.Stop(context.Background()) }()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("Stop: %v", err)
		}
	case <-time.After(time.Second):
		t.Fatal("default off attention deferred timer blocked Kernel Stop")
	}
	if traces := k.RecentTraces(10); len(traces) != 2 {
		t.Fatalf("legacy deferred replay reached kernel after Stop: got %d traces", len(traces))
	}
}
