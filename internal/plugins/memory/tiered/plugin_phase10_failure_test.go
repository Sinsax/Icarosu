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

func TestFailedTurnStillAttachesAndConsumesMemoryRecallDiagnostics(t *testing.T) {
	st, _ := openPhase8Store(t)
	base := time.Date(2026, 10, 5, 9, 0, 0, 0, time.UTC)
	p := tiered.NewWithClock(st, testConfig(), nil, testkit.NewFakeClock(base), nil)
	conv := sdk.Conversation{ID: "qq:group:phase10-failed-turn", Kind: "group"}
	id, err := st.SaveMemoryItem(store.MemoryItemRecord{
		Scope: string(conv.ID), Kind: store.MemoryKindFact, Content: "失败回合也需要看到召回诊断",
		Status: store.MemoryStatusActive, Source: "explicit", Confidence: 0.9, Strength: 1,
	})
	if err != nil {
		t.Fatalf("save memory: %v", err)
	}
	recall := toolByName(t, p, "memory_recall")
	trace := &sdk.Trace{}
	turn := &sdk.Turn{ID: "turn-failed-recall", Event: sdk.Event{Conversation: conv}, Trace: trace}
	if _, err := recall.Execute(context.Background(), sdk.ToolCall{
		TurnID: turn.ID, Conversation: conv, Arguments: []byte(`{"query":"失败回合 召回诊断"}`),
	}); err != nil {
		t.Fatalf("memory_recall: %v", err)
	}
	res := sdk.TurnResult{TurnID: turn.ID, Trace: trace, Err: errors.New("later LLM failed")}
	if err := p.(sdk.TurnHook).AfterTurn(context.Background(), turn, res); err != nil {
		t.Fatalf("AfterTurn failed turn: %v", err)
	}
	if trace.MemoryRecall == nil || trace.MemoryRecall.ZeroResult {
		t.Fatalf("failed turn lost memory recall diagnostic: %+v", trace.MemoryRecall)
	}
	if len(trace.RecalledMemoryIDs) != 1 || trace.RecalledMemoryIDs[0] != id {
		t.Fatalf("failed turn lost recalled IDs: %v", trace.RecalledMemoryIDs)
	}
	item, _ := st.GetMemoryItem(id)
	if item.UseCount != 0 || item.SuccessCount != 0 {
		t.Fatalf("failed turn must not write memory feedback: %+v", item)
	}
	// 模拟同一 TurnID 再次执行：p.recalls 中记录已被消费，不应重复挂载诊断。
	trace.MemoryRecall = nil
	trace.RecalledMemoryIDs = nil
	if err := p.(sdk.TurnHook).AfterTurn(context.Background(), turn, res); err != nil {
		t.Fatalf("second failed AfterTurn: %v", err)
	}
	if trace.MemoryRecall != nil || len(trace.RecalledMemoryIDs) != 0 {
		t.Fatalf("failed turn recall record was not consumed: recall=%+v ids=%v", trace.MemoryRecall, trace.RecalledMemoryIDs)
	}
}
