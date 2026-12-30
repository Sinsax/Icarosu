package store

import (
	"testing"
)

func TestMemorySearchDiagnosticsMatchRawTagJSONAndASCIIOnlyCaseSemantics(t *testing.T) {
	st, _ := openGovernanceStore(t)
	scope := "qq:group:diagnostic-consistency"
	bracketID := saveGovernanceMemory(t, st, MemoryItemRecord{
		Scope: scope, Kind: MemoryKindFact, Content: "第一条标签标点诊断", Tags: []string{"["},
		Status: MemoryStatusActive, Source: "explicit", WriteSource: "explicit", Confidence: 0.9,
	})
	secondID := saveGovernanceMemory(t, st, MemoryItemRecord{
		Scope: scope, Kind: MemoryKindFact, Content: "第二条标签标点诊断", Tags: []string{"["},
		Status: MemoryStatusActive, Source: "explicit", WriteSource: "explicit", Confidence: 0.8,
	})
	res, err := st.SearchMemoryItems(MemorySearchOptions{
		Scope: scope, Query: "[", Status: MemoryStatusActive, Limit: 1, Diagnostic: true,
	})
	if err != nil || len(res.Items) != 1 || (res.Items[0].ID != bracketID && res.Items[0].ID != secondID) {
		t.Fatalf("bracket tag search = items=%+v err=%v", res.Items, err)
	}
	selectedID := res.Items[0].ID
	var selected, filtered *MemorySearchCandidate
	for i := range res.Candidates {
		switch res.Candidates[i].ID {
		case selectedID:
			selected = &res.Candidates[i]
		case bracketID:
			if selectedID != bracketID {
				filtered = &res.Candidates[i]
			}
		case secondID:
			if selectedID != secondID {
				filtered = &res.Candidates[i]
			}
		}
	}
	if selected == nil || filtered == nil || selected.ScoreKind != "term_frequency" || filtered.ScoreKind != "term_frequency" ||
		filtered.FilterReason != "filtered_rank_or_limit" || filtered.Score <= 0 {
		t.Fatalf("raw tags JSON diagnostic mismatch: selected=%+v filtered=%+v counts=%+v", selected, filtered, res.CandidateFilterCounts)
	}

	unicodeID := saveGovernanceMemory(t, st, MemoryItemRecord{
		Scope: scope, Kind: MemoryKindFact, Content: "Ä", Status: MemoryStatusActive, Source: "explicit",
	})
	res, err = st.SearchMemoryItems(MemorySearchOptions{
		Scope: scope, Query: "ä", Status: MemoryStatusActive, Limit: 5, Diagnostic: true,
	})
	if err != nil || len(res.Items) != 0 {
		t.Fatalf("SQLite ASCII-only LIKE should not match Ä/ä: items=%+v err=%v", res.Items, err)
	}
	for _, candidate := range res.Candidates {
		if candidate.ID == unicodeID {
			if candidate.FilterReason != "filtered_query" || candidate.Score != 0 {
				t.Fatalf("Unicode case diagnostic mismatch: %+v", candidate)
			}
			return
		}
	}
	t.Fatalf("unicode candidate missing from diagnostics: %+v", res.Candidates)
}

func TestMemorySearchDiagnosticsDistinguishesBM25AndTermFrequencyScoreKinds(t *testing.T) {
	st, _ := openGovernanceStore(t)
	scope := "qq:group:diagnostic-score-kind"
	id := saveGovernanceMemory(t, st, MemoryItemRecord{
		Scope: scope, Kind: MemoryKindFact, Content: "alpha beta gamma deployment", Status: MemoryStatusActive,
	})
	res, err := st.SearchMemoryItems(MemorySearchOptions{
		Scope: scope, Query: "alpha gamma", Status: MemoryStatusActive, Limit: 5, Diagnostic: true,
	})
	if err != nil || len(res.Items) != 1 || res.Items[0].ID != id {
		t.Fatalf("long query search = items=%+v err=%v", res.Items, err)
	}
	if len(res.Candidates) == 0 || !res.Candidates[0].Selected || res.Candidates[0].ScoreKind != "bm25" || res.Candidates[0].Score <= 0 {
		t.Fatalf("long FTS diagnostic score kind = %+v degraded=%v", res.Candidates, res.Degraded)
	}
	res, err = st.SearchMemoryItems(MemorySearchOptions{
		Scope: scope, Query: "al", Status: MemoryStatusActive, Limit: 5, Diagnostic: true,
	})
	if err != nil || len(res.Items) != 1 {
		t.Fatalf("short LIKE search = items=%+v err=%v", res.Items, err)
	}
	if len(res.Candidates) == 0 || res.Candidates[0].ScoreKind != "term_frequency" {
		t.Fatalf("short query diagnostic score kind = %+v", res.Candidates)
	}
}

func TestSearchMemoryItemsPreservesDegradedStateWhenLikeFallbackAlsoFails(t *testing.T) {
	st, _ := openGovernanceStore(t)
	if _, err := st.SaveMemoryItem(MemoryItemRecord{
		Scope: "qq:group:diagnostic-failure", Kind: MemoryKindFact, Content: "FTS 降级与回退同时失败",
		Status: MemoryStatusActive,
	}); err != nil {
		t.Fatalf("save item: %v", err)
	}
	// 去掉 memory_items 主表后，触发器随之删除且 LIKE 回退也必然失败；结果仍必须保留降级状态。
	if _, err := st.db.Exec(`DROP TABLE memory_items`); err != nil {
		t.Fatalf("drop memory_items: %v", err)
	}
	res, err := st.SearchMemoryItems(MemorySearchOptions{
		Scope: "qq:group:diagnostic-failure", Query: "FTS 降级", Status: MemoryStatusActive, Diagnostic: true,
	})
	if err == nil {
		t.Fatal("expected LIKE fallback failure")
	}
	if !res.Degraded || res.DegradedReason == "" {
		t.Fatalf("fallback failure lost degraded state: %+v err=%v", res, err)
	}
}
