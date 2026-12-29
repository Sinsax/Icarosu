package runtime

import (
	"context"
	"path/filepath"
	"testing"

	"icarosu/internal/config"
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
		Scope: "scope:b", Kind: "fact", Title: "B", Content: "beta fact", Status: "active", Confidence: 0.8,
	}); err != nil {
		t.Fatalf("SaveLearningItem B: %v", err)
	}
	if _, err := st.SaveMemoryItem(store.MemoryItemRecord{
		Scope: "scope:a", Kind: "fact", Content: "deploy alpha", Strength: 0.9, Confidence: 0.8, Tags: []string{"deploy"},
	}); err != nil {
		t.Fatalf("SaveMemoryItem A: %v", err)
	}
	if _, err := st.SaveMemoryItem(store.MemoryItemRecord{
		Scope: "scope:b", Kind: "fact", Content: "deploy beta", Strength: 0.5, Confidence: 0.7, Tags: []string{"deploy"},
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
}
