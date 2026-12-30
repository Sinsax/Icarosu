package runtime

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"icarosu/internal/config"
	"icarosu/internal/sdk"
	"icarosu/internal/store"
)

func TestAdminViewLearningAndMemoryRecallReviewQueries(t *testing.T) {
	cfg := config.Default()
	cfg.Store.DSN = filepath.Join(t.TempDir(), "review.db")
	st, err := store.Open(cfg.Store)
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	defer st.Close()

	if _, err := st.SaveLearningItem(store.LearningItemRecord{
		Scope: "scope:a", Kind: "skill", Title: "A", Content: "alpha skill", Status: "candidate", Confidence: 0.6, Tags: []string{"ops"},
	}); err != nil {
		t.Fatalf("SaveLearningItem A: %v", err)
	}
	if _, err := st.SaveLearningItem(store.LearningItemRecord{
		Scope: "scope:b", Kind: "jargon", Title: "B", Content: "beta jargon", Status: "active", Confidence: 0.8,
	}); err != nil {
		t.Fatalf("SaveLearningItem B: %v", err)
	}
	observedA := time.Date(2026, 6, 1, 10, 0, 0, 0, time.UTC)
	observedB := time.Date(2026, 6, 3, 10, 0, 0, 0, time.UTC)
	if _, err := st.SaveMemoryItem(store.MemoryItemRecord{
		Scope: "scope:a", Kind: "fact", Content: "deploy alpha", Strength: 0.9, Confidence: 0.8, Tags: []string{"deploy"},
		Status: store.MemoryStatusActive, SourceEventID: "evt-a", SourceMessageSeq: 7, WriteSource: "explicit",
		CreatedAt: observedA, ObservedAt: observedA, UpdatedAt: observedA,
	}); err != nil {
		t.Fatalf("SaveMemoryItem A: %v", err)
	}
	if _, err := st.SaveMemoryItem(store.MemoryItemRecord{
		Scope: "scope:b", Kind: "fact", Content: "deploy beta", Strength: 0.5, Confidence: 0.7, Tags: []string{"deploy"},
		Status: store.MemoryStatusArchived, SourceEventID: "evt-b", SourceMessageSeq: 9, WriteSource: "explicit",
		CreatedAt: observedB, ObservedAt: observedB, UpdatedAt: observedB,
	}); err != nil {
		t.Fatalf("SaveMemoryItem B: %v", err)
	}

	view := &adminView{store: st}
	ctx := context.Background()

	all, err := view.Learning(ctx, "", "", 0)
	if err != nil || len(all) != 2 {
		t.Fatalf("cross-scope learning: items=%+v err=%v", all, err)
	}
	filtered, err := view.Learning(ctx, " scope:a ", " candidate ", 999)
	if err != nil || len(filtered) != 1 || filtered[0].Scope != "scope:a" {
		t.Fatalf("filtered learning: items=%+v err=%v", filtered, err)
	}

	memories, err := view.RecallMemories(ctx, "", "deploy", "fact", 0)
	if err != nil || len(memories) != 2 {
		t.Fatalf("cross-scope recall: items=%+v err=%v", memories, err)
	}
	scoped, err := view.RecallMemories(ctx, " scope:b ", "deploy", " fact ", 999)
	if err != nil || len(scoped) != 1 || scoped[0].Scope != "scope:b" {
		t.Fatalf("scoped recall: items=%+v err=%v", scoped, err)
	}

	active, err := view.RecallMemoriesFiltered(ctx, sdk.MemoryRecallFilter{
		Query: "deploy", Kind: "fact", Status: store.MemoryStatusActive, Limit: 10,
	})
	if err != nil || len(active) != 1 || active[0].Scope != "scope:a" {
		t.Fatalf("active filtered recall: items=%+v err=%v", active, err)
	}
	if active[0].Status != store.MemoryStatusActive || active[0].SourceEventID != "evt-a" || active[0].SourceMessageSeq != 7 || active[0].WriteSource != "explicit" || !active[0].ObservedAt.Equal(observedA) || !active[0].UpdatedAt.Equal(observedA) || active[0].Score <= 0 || active[0].Snippet == "" {
		t.Fatalf("filtered recall metadata not populated: %+v", active[0])
	}

	byTime, err := view.RecallMemoriesFiltered(ctx, sdk.MemoryRecallFilter{
		Query: "deploy", Since: observedA.Add(-time.Hour), Until: observedA.Add(time.Hour), Limit: 10,
	})
	if err != nil || len(byTime) != 1 || byTime[0].Scope != "scope:a" {
		t.Fatalf("time filtered recall: items=%+v err=%v", byTime, err)
	}

	if _, err := view.RecallMemoriesFiltered(ctx, sdk.MemoryRecallFilter{Query: "deploy", Status: "bogus"}); err == nil {
		t.Fatal("invalid status should fail")
	}
	if _, err := view.RecallMemoriesFiltered(ctx, sdk.MemoryRecallFilter{Query: "deploy", Since: observedB, Until: observedA}); err == nil {
		t.Fatal("inverted time range should fail")
	}
}
