package store

import (
	"fmt"
	"path/filepath"
	"testing"

	"icarosu/internal/config"
)

func BenchmarkPhase11FTSRecallDiagnostic(b *testing.B) {
	cfg := config.Default().Store
	cfg.DSN = filepath.Join(b.TempDir(), "bench-fts.db")
	st, err := Open(cfg)
	if err != nil {
		b.Fatalf("open store: %v", err)
	}
	b.Cleanup(func() { _ = st.Close() })
	const scope = "qq:group:bench-fts"
	for i := 0; i < 1000; i++ {
		if _, err := st.SaveMemoryItem(MemoryItemRecord{
			Scope: scope, Kind: MemoryKindFact,
			Content: fmt.Sprintf("phase11 alpha beta benchmark deployment checklist item %d", i),
			Tags:    []string{"bench", "deploy"}, Status: MemoryStatusActive, Confidence: 0.9, Strength: 1,
		}); err != nil {
			b.Fatalf("seed memory %d: %v", i, err)
		}
	}
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		res, err := st.SearchMemoryItems(MemorySearchOptions{
			Scope: scope, Query: "phase11 alpha beta", Status: MemoryStatusActive, Limit: 5, Diagnostic: true,
		})
		if err != nil || len(res.Items) == 0 {
			b.Fatalf("search failed: items=%d err=%v", len(res.Items), err)
		}
	}
}

func BenchmarkPhase11FTSRecallCore(b *testing.B) {
	cfg := config.Default().Store
	cfg.DSN = filepath.Join(b.TempDir(), "bench-fts-core.db")
	st, err := Open(cfg)
	if err != nil {
		b.Fatalf("open store: %v", err)
	}
	b.Cleanup(func() { _ = st.Close() })
	const scope = "qq:group:bench-fts-core"
	for i := 0; i < 1000; i++ {
		if _, err := st.SaveMemoryItem(MemoryItemRecord{
			Scope: scope, Kind: MemoryKindFact,
			Content: fmt.Sprintf("phase11 alpha beta benchmark deployment checklist item %d", i),
			Tags:    []string{"bench", "deploy"}, Status: MemoryStatusActive, Confidence: 0.9, Strength: 1,
		}); err != nil {
			b.Fatalf("seed memory %d: %v", i, err)
		}
	}
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		res, err := st.SearchMemoryItems(MemorySearchOptions{
			Scope: scope, Query: "phase11 alpha beta", Status: MemoryStatusActive, Limit: 5,
		})
		if err != nil || len(res.Items) == 0 {
			b.Fatalf("search failed: items=%d err=%v", len(res.Items), err)
		}
	}
}
