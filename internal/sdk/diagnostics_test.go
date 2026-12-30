package sdk

import (
	"encoding/json"
	"testing"
)

func TestTraceMemoryRecallIsOptionalAndBackwardCompatible(t *testing.T) {
	var legacy Trace
	if err := json.Unmarshal([]byte(`{"TurnID":"legacy-turn","ConversationID":"legacy-conv","Decision":{"kind":"reply","reason":"local"}}`), &legacy); err != nil {
		t.Fatalf("unmarshal legacy trace: %v", err)
	}
	if legacy.TurnID != "legacy-turn" || legacy.MemoryRecall != nil || legacy.Attention != nil || legacy.Summary != nil {
		t.Fatalf("legacy trace decoded unexpectedly: %+v", legacy)
	}
	current := Trace{
		TurnID: "turn-1", ConversationID: "conv-1",
		MemoryRecall: &TraceMemoryRecall{
			QueryHash: "0123456789ab", QueryRunes: 5, Status: "active",
			Candidates: []TraceMemoryCandidate{{ID: "mem-1", Selected: true, FilterReason: "selected"}},
		},
	}
	encoded, err := json.Marshal(current)
	if err != nil {
		t.Fatalf("marshal trace: %v", err)
	}
	var decoded Trace
	if err := json.Unmarshal(encoded, &decoded); err != nil {
		t.Fatalf("unmarshal current trace: %v", err)
	}
	if decoded.MemoryRecall == nil || len(decoded.MemoryRecall.Candidates) != 1 || decoded.MemoryRecall.Candidates[0].ID != "mem-1" {
		t.Fatalf("memory recall roundtrip mismatch: %+v", decoded.MemoryRecall)
	}
}
