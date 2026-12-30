package kernel_test

import (
	"context"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"icarosu/internal/kernel"
	"icarosu/internal/sdk"
)

type keyedTimerDecider struct {
	id    string
	turns chan<- sdk.EventID
	count atomic.Int64
}

func (p *keyedTimerDecider) ID() string { return p.id }

func (p *keyedTimerDecider) Decide(ctx context.Context, turn *sdk.Turn) (sdk.Decision, error) {
	p.count.Add(1)
	if p.turns != nil {
		select {
		case p.turns <- turn.Event.ID:
		default:
		}
	}
	return sdk.Decision{Kind: sdk.DecisionObserve, Reason: "keyed_timer_test"}, nil
}

func startKeyedTimerKernel(t *testing.T, turns chan<- sdk.EventID) *kernel.Kernel {
	t.Helper()
	k := kernel.New(kernel.Options{})
	if err := k.Register(&keyedTimerDecider{id: "decider.keyed-timer", turns: turns}); err != nil {
		t.Fatalf("Register: %v", err)
	}
	if err := k.Start(context.Background()); err != nil {
		t.Fatalf("Start: %v", err)
	}
	return k
}

func TestKernelImplementsKeyedEmitter(t *testing.T) {
	var _ sdk.KeyedEmitter = (*kernel.Kernel)(nil)
}

func TestKernelEmitAfterKeyedReplacesSameKey(t *testing.T) {
	turns := make(chan sdk.EventID, 4)
	k := startKeyedTimerKernel(t, turns)
	defer func() { _ = k.Stop(context.Background()) }()

	ctx := context.Background()
	oldEvent := sdk.Event{ID: "old", Conversation: sdk.Conversation{ID: "conv:1"}}
	newEvent := sdk.Event{ID: "new", Conversation: sdk.Conversation{ID: "conv:1"}}
	if err := k.EmitAfterKeyed(ctx, 120*time.Millisecond, oldEvent, "same-key"); err != nil {
		t.Fatalf("EmitAfterKeyed old: %v", err)
	}
	if err := k.EmitAfterKeyed(ctx, 20*time.Millisecond, newEvent, "same-key"); err != nil {
		t.Fatalf("EmitAfterKeyed new: %v", err)
	}

	select {
	case got := <-turns:
		if got != newEvent.ID {
			t.Fatalf("first delivered event = %q, want replacement %q", got, newEvent.ID)
		}
	case <-time.After(time.Second):
		t.Fatal("replacement event was not delivered")
	}
	select {
	case got := <-turns:
		t.Fatalf("replaced event was also delivered: %q", got)
	case <-time.After(160 * time.Millisecond):
	}
}

func TestKernelCancelDeferredOnlyAffectsTargetKey(t *testing.T) {
	turns := make(chan sdk.EventID, 4)
	k := startKeyedTimerKernel(t, turns)
	defer func() { _ = k.Stop(context.Background()) }()

	ctx := context.Background()
	canceled := sdk.Event{ID: "canceled", Conversation: sdk.Conversation{ID: "conv:1"}}
	kept := sdk.Event{ID: "kept", Conversation: sdk.Conversation{ID: "conv:1"}}
	if err := k.EmitAfterKeyed(ctx, 100*time.Millisecond, canceled, "cancel-key"); err != nil {
		t.Fatalf("EmitAfterKeyed canceled: %v", err)
	}
	if err := k.EmitAfterKeyed(ctx, 20*time.Millisecond, kept, "keep-key"); err != nil {
		t.Fatalf("EmitAfterKeyed kept: %v", err)
	}
	k.CancelDeferred("cancel-key")

	select {
	case got := <-turns:
		if got != kept.ID {
			t.Fatalf("delivered event = %q, want %q", got, kept.ID)
		}
	case <-time.After(time.Second):
		t.Fatal("unaffected keyed event was not delivered")
	}
	select {
	case got := <-turns:
		t.Fatalf("canceled keyed event was delivered: %q", got)
	case <-time.After(160 * time.Millisecond):
	}
}

func TestKernelStopDropsPendingKeyedTimer(t *testing.T) {
	turns := make(chan sdk.EventID, 1)
	k := startKeyedTimerKernel(t, turns)
	ev := sdk.Event{ID: "after-stop", Conversation: sdk.Conversation{ID: "conv:1"}}
	if err := k.EmitAfterKeyed(context.Background(), 80*time.Millisecond, ev, "stop-key"); err != nil {
		t.Fatalf("EmitAfterKeyed: %v", err)
	}
	if err := k.Stop(context.Background()); err != nil {
		t.Fatalf("Stop: %v", err)
	}
	select {
	case got := <-turns:
		t.Fatalf("event delivered after Stop: %q", got)
	case <-time.After(160 * time.Millisecond):
	}
}

func TestKernelStopRejectsConcurrentEmitAfterKeyed(t *testing.T) {
	turns := make(chan sdk.EventID, 256)
	k := startKeyedTimerKernel(t, turns)

	start := make(chan struct{})
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func(worker int) {
			defer wg.Done()
			<-start
			for j := 0; j < 100; j++ {
				ev := sdk.Event{
					ID:           sdk.EventID("race-" + string(rune('a'+worker)) + "-" + string(rune('A'+j%26))),
					Conversation: sdk.Conversation{ID: "conv:race"},
				}
				_ = k.EmitAfterKeyed(context.Background(), 80*time.Millisecond, ev, "race-key")
			}
		}(i)
	}
	close(start)
	time.Sleep(2 * time.Millisecond)
	if err := k.Stop(context.Background()); err != nil {
		t.Fatalf("Stop: %v", err)
	}
	if err := k.EmitAfterKeyed(context.Background(), time.Millisecond, sdk.Event{ID: "closed", Conversation: sdk.Conversation{ID: "conv:race"}}, "closed-key"); err == nil {
		t.Fatal("EmitAfterKeyed succeeded after Stop")
	}
	wg.Wait()
	time.Sleep(160 * time.Millisecond)
	select {
	case got := <-turns:
		t.Fatalf("event delivered after Stop: %q", got)
	default:
	}
}

func TestKernelStopStartDoesNotReviveOldKeyedTimer(t *testing.T) {
	turns := make(chan sdk.EventID, 4)
	k := startKeyedTimerKernel(t, turns)
	oldEvent := sdk.Event{ID: "old-lifecycle", Conversation: sdk.Conversation{ID: "conv:lifecycle"}}
	if err := k.EmitAfterKeyed(context.Background(), 80*time.Millisecond, oldEvent, "lifecycle-key"); err != nil {
		t.Fatalf("EmitAfterKeyed: %v", err)
	}
	if err := k.Stop(context.Background()); err != nil {
		t.Fatalf("Stop: %v", err)
	}
	if err := k.Start(context.Background()); err != nil {
		t.Fatalf("Start: %v", err)
	}
	defer func() { _ = k.Stop(context.Background()) }()

	select {
	case got := <-turns:
		t.Fatalf("old lifecycle timer delivered into restarted kernel: %q", got)
	case <-time.After(180 * time.Millisecond):
	}
}

func TestKernelStopReturnsAndDropsPendingTimer(t *testing.T) {
	turns := make(chan sdk.EventID, 1)
	k := startKeyedTimerKernel(t, turns)
	ev := sdk.Event{ID: "unkeyed-after-stop", Conversation: sdk.Conversation{ID: "conv:unkeyed"}}
	if err := k.EmitAfter(context.Background(), 10*time.Second, ev); err != nil {
		t.Fatalf("EmitAfter: %v", err)
	}
	done := make(chan error, 1)
	go func() { done <- k.Stop(context.Background()) }()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("Stop: %v", err)
		}
	case <-time.After(time.Second):
		t.Fatal("Stop blocked on a cancelled unkeyed timer")
	}
	select {
	case got := <-turns:
		t.Fatalf("event delivered after Stop: %q", got)
	case <-time.After(50 * time.Millisecond):
	}
}

func TestKernelStopRejectsConcurrentEmitAfter(t *testing.T) {
	turns := make(chan sdk.EventID, 256)
	k := startKeyedTimerKernel(t, turns)
	start := make(chan struct{})
	installed := make(chan struct{})
	var once sync.Once
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func(worker int) {
			defer wg.Done()
			<-start
			for j := 0; j < 100; j++ {
				ev := sdk.Event{
					ID:           sdk.EventID("unkeyed-race-" + string(rune('a'+worker)) + "-" + string(rune('A'+j%26))),
					Conversation: sdk.Conversation{ID: "conv:unkeyed-race"},
				}
				if err := k.EmitAfter(context.Background(), 80*time.Millisecond, ev); err == nil {
					once.Do(func() { close(installed) })
				}
			}
		}(i)
	}
	close(start)
	select {
	case <-installed:
	case <-time.After(time.Second):
		t.Fatal("no concurrent EmitAfter registration succeeded")
	}
	done := make(chan error, 1)
	go func() { done <- k.Stop(context.Background()) }()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("Stop: %v", err)
		}
	case <-time.After(time.Second):
		t.Fatal("Stop blocked while EmitAfter registrations raced with it")
	}
	if err := k.EmitAfter(context.Background(), time.Millisecond, sdk.Event{ID: "closed-unkeyed", Conversation: sdk.Conversation{ID: "conv:unkeyed-race"}}); err == nil {
		t.Fatal("EmitAfter succeeded after Stop")
	}
	wg.Wait()
	time.Sleep(120 * time.Millisecond)
	select {
	case got := <-turns:
		t.Fatalf("event delivered after Stop: %q", got)
	default:
	}
}

func TestKernelStopStartDoesNotReviveOldTimer(t *testing.T) {
	turns := make(chan sdk.EventID, 4)
	k := startKeyedTimerKernel(t, turns)
	oldEvent := sdk.Event{ID: "old-unkeyed-lifecycle", Conversation: sdk.Conversation{ID: "conv:unkeyed-lifecycle"}}
	if err := k.EmitAfter(context.Background(), 80*time.Millisecond, oldEvent); err != nil {
		t.Fatalf("EmitAfter: %v", err)
	}
	if err := k.Stop(context.Background()); err != nil {
		t.Fatalf("Stop: %v", err)
	}
	if err := k.Start(context.Background()); err != nil {
		t.Fatalf("Start: %v", err)
	}
	defer func() { _ = k.Stop(context.Background()) }()
	select {
	case got := <-turns:
		t.Fatalf("old lifecycle unkeyed timer delivered into restarted kernel: %q", got)
	case <-time.After(180 * time.Millisecond):
	}
}
