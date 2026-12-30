package kernel

import (
	"context"
	"testing"
	"time"

	"icarosu/internal/sdk"
)

func TestLegacyDelayedTimersRemoveThemselvesAfterFiring(t *testing.T) {
	k := New(Options{})
	k.openTimers()
	defer k.stopTimers()
	for i := 0; i < 32; i++ {
		if err := k.EmitAfter(context.Background(), time.Millisecond, sdk.Event{
			ID:   sdk.EventID("timer-cleanup-" + time.Now().Format("150405.000000")),
			Kind: "timer.fired",
		}); err != nil {
			t.Fatalf("EmitAfter %d: %v", i, err)
		}
	}
	deadline := time.Now().Add(2 * time.Second)
	for {
		k.timersMu.Lock()
		active := len(k.timers)
		k.timersMu.Unlock()
		if active == 0 {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("legacy lifecycle timers leaked: active=%d", active)
		}
		time.Sleep(5 * time.Millisecond)
	}
}
