package tiered_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"icarosu/internal/plugins/memory/tiered"
	"icarosu/internal/sdk"
	"icarosu/internal/sdk/testkit"
	"icarosu/internal/store"
)

type degradedFailureMemoryStore struct {
	tiered.Store
	result store.MemorySearchResult
	err    error
}

func (s *degradedFailureMemoryStore) SearchMemoryItems(opts store.MemorySearchOptions) (store.MemorySearchResult, error) {
	return s.result, s.err
}

func TestMemoryRecallFallbackFailureReportsDegradedAndIncrementsMetrics(t *testing.T) {
	st := openTestStore(t)
	base := &degradedFailureMemoryStore{
		Store: st,
		result: store.MemorySearchResult{
			Degraded: true, DegradedReason: "memory FTS query failed; used LIKE fallback: forced",
		},
		err: errors.New("memory FTS query failed; LIKE fallback failed: forced"),
	}
	p := tiered.NewWithClock(base, testConfig(), nil, testkit.NewFakeClock(time.Now()), nil)
	recall := toolByName(t, p, "memory_recall")
	conv := sdk.Conversation{ID: "qq:group:phase10-degraded-failure", Kind: "group"}
	trace := &sdk.Trace{}
	turn := &sdk.Turn{ID: "turn-degraded-failure", Event: sdk.Event{Conversation: conv}, Trace: trace}
	if _, err := recall.Execute(context.Background(), sdk.ToolCall{
		TurnID: turn.ID, Conversation: conv, Arguments: []byte(`{"query":"degraded fallback"}`),
	}); err == nil {
		t.Fatal("expected store error")
	}
	if err := p.(sdk.TurnHook).AfterTurn(context.Background(), turn, sdk.TurnResult{TurnID: turn.ID, Trace: trace}); err != nil {
		t.Fatalf("AfterTurn: %v", err)
	}
	diag := trace.MemoryRecall
	if diag == nil || !diag.Degraded || diag.DegradedReason == "" || diag.Error != "store_error" {
		t.Fatalf("fallback failure diagnostic = %+v", diag)
	}
	report := p.(sdk.Reporter).Report(context.Background())
	if report.Counters["recall_errors"] != 1 || report.Counters["recall_degraded"] != 1 {
		t.Fatalf("fallback failure metrics = %+v", report.Counters)
	}
}
