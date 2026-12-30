package store

import (
	"encoding/json"
	"fmt"
	"reflect"
	"strings"
	"testing"
	"time"
)

type phase10DiagnosticFixture struct {
	item MemoryItemRecord
	id   string
}

func TestPhase10MemorySearchDiagnosticsCoversSelectedAndFilteredReasons(t *testing.T) {
	st := openTestStore(t)
	scope := "qq:group:phase10-diagnostics-matrix"
	base := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)
	since := base
	until := base.Add(24 * time.Hour)

	fixtures := []struct {
		name string
		item MemoryItemRecord
	}{
		{
			name: "selected",
			item: MemoryItemRecord{
				ID: "mem_p10_selected", Scope: scope, Kind: MemoryKindFact,
				Content: "PHASE10_CONTENT_SELECTED aurora aurora aurora aurora aurora",
				Status:  MemoryStatusActive, Source: "manual", SourceEventID: "evt-p10-selected",
				SourceMessageSeq: 11, WriteSource: "phase10_seed", ObservedAt: base.Add(10 * time.Hour),
				CreatedAt: base.Add(10 * time.Hour), UpdatedAt: base.Add(10 * time.Hour), Strength: 2,
			},
		},
		{
			name: "filtered_status",
			item: MemoryItemRecord{
				ID: "mem_p10_status", Scope: scope, Kind: MemoryKindFact,
				Content: "PHASE10_CONTENT_STATUS aurora archived", Status: MemoryStatusArchived,
				Source: "manual", SourceEventID: "evt-p10-status", SourceMessageSeq: 12,
				WriteSource: "phase10_seed", ObservedAt: base.Add(9 * time.Hour),
				CreatedAt: base.Add(9 * time.Hour), UpdatedAt: base.Add(9 * time.Hour), Strength: 1,
			},
		},
		{
			name: "filtered_kind",
			item: MemoryItemRecord{
				ID: "mem_p10_kind", Scope: scope, Kind: MemoryKindPreference,
				Content: "PHASE10_CONTENT_KIND aurora preference", Status: MemoryStatusActive,
				Source: "manual", SourceEventID: "evt-p10-kind", SourceMessageSeq: 13,
				WriteSource: "phase10_seed", ObservedAt: base.Add(8 * time.Hour),
				CreatedAt: base.Add(8 * time.Hour), UpdatedAt: base.Add(8 * time.Hour), Strength: 1,
			},
		},
		{
			name: "filtered_time",
			item: MemoryItemRecord{
				ID: "mem_p10_time", Scope: scope, Kind: MemoryKindFact,
				Content: "PHASE10_CONTENT_TIME aurora old", Status: MemoryStatusActive,
				Source: "manual", SourceEventID: "evt-p10-time", SourceMessageSeq: 14,
				WriteSource: "phase10_seed", ObservedAt: base.Add(-48 * time.Hour),
				CreatedAt: base.Add(-48 * time.Hour), UpdatedAt: base.Add(-48 * time.Hour), Strength: 1,
			},
		},
		{
			name: "filtered_query",
			item: MemoryItemRecord{
				ID: "mem_p10_query", Scope: scope, Kind: MemoryKindFact,
				Content: "PHASE10_CONTENT_QUERY unrelated crabapple", Status: MemoryStatusActive,
				Source: "manual", SourceEventID: "evt-p10-query", SourceMessageSeq: 15,
				WriteSource: "phase10_seed", ObservedAt: base.Add(7 * time.Hour),
				CreatedAt: base.Add(7 * time.Hour), UpdatedAt: base.Add(7 * time.Hour), Strength: 1,
			},
		},
		{
			name: "filtered_rank_or_limit",
			item: MemoryItemRecord{
				ID: "mem_p10_rank", Scope: scope, Kind: MemoryKindFact,
				Content: "PHASE10_CONTENT_RANK aurora secondary filler token text", Status: MemoryStatusActive,
				Source: "manual", SourceEventID: "evt-p10-rank", SourceMessageSeq: 16,
				WriteSource: "phase10_seed", ObservedAt: base.Add(6 * time.Hour),
				CreatedAt: base.Add(6 * time.Hour), UpdatedAt: base.Add(6 * time.Hour), Strength: 1,
			},
		},
	}

	byID := make(map[string]phase10DiagnosticFixture, len(fixtures))
	for _, fixture := range fixtures {
		item := fixture.item
		id, err := st.SaveMemoryItem(item)
		if err != nil {
			t.Fatalf("SaveMemoryItem(%s): %v", fixture.name, err)
		}
		item.ID = id
		byID[id] = phase10DiagnosticFixture{item: item, id: id}
	}

	opts := MemorySearchOptions{
		Scope: scope, Query: "aurora", Kind: MemoryKindFact, Status: MemoryStatusActive,
		Since: since, Until: until, Limit: 1, Diagnostic: true,
	}
	res, err := st.SearchMemoryItems(opts)
	if err != nil {
		t.Fatalf("SearchMemoryItems(diagnostic): %v", err)
	}
	selectedID := "mem_p10_selected"
	if len(res.Items) != 1 || res.Items[0].ID != selectedID {
		t.Fatalf("selected items = %v, want [%s]", memoryResultIDs(res.Items), selectedID)
	}
	if res.CandidatesTruncated {
		t.Fatal("small candidate set unexpectedly marked truncated")
	}

	wantReasons := map[string]string{
		"mem_p10_selected": "selected",
		"mem_p10_status":   "filtered_status",
		"mem_p10_kind":     "filtered_kind",
		"mem_p10_time":     "filtered_time",
		"mem_p10_query":    "filtered_query",
		"mem_p10_rank":     "filtered_rank_or_limit",
	}
	if len(res.Candidates) != len(wantReasons) {
		t.Fatalf("candidate count = %d, want %d: %+v", len(res.Candidates), len(wantReasons), res.Candidates)
	}
	wantCounts := map[string]int{
		"selected":               1,
		"filtered_status":        1,
		"filtered_kind":          1,
		"filtered_time":          1,
		"filtered_query":         1,
		"filtered_rank_or_limit": 1,
	}
	if len(res.CandidateFilterCounts) != len(wantCounts) {
		t.Fatalf("filter counts = %+v, want %+v", res.CandidateFilterCounts, wantCounts)
	}
	for reason, want := range wantCounts {
		if got := res.CandidateFilterCounts[reason]; got != want {
			t.Fatalf("filter count %q = %d, want %d (all=%+v)", reason, got, want, res.CandidateFilterCounts)
		}
	}

	seen := make(map[string]bool, len(res.Candidates))
	for _, candidate := range res.Candidates {
		if seen[candidate.ID] {
			t.Fatalf("duplicate diagnostic candidate %q", candidate.ID)
		}
		seen[candidate.ID] = true
		wantReason, ok := wantReasons[candidate.ID]
		if !ok {
			t.Fatalf("unexpected diagnostic candidate %q: %+v", candidate.ID, candidate)
		}
		if candidate.FilterReason != wantReason {
			t.Fatalf("candidate %s reason = %q, want %q", candidate.ID, candidate.FilterReason, wantReason)
		}
		if candidate.Selected != (wantReason == "selected") {
			t.Fatalf("candidate %s selected = %v for reason %q", candidate.ID, candidate.Selected, candidate.FilterReason)
		}
		fixture := byID[candidate.ID]
		if candidate.Kind != fixture.item.Kind || candidate.Status != fixture.item.Status ||
			candidate.Source != fixture.item.Source || candidate.SourceEventID != fixture.item.SourceEventID ||
			candidate.SourceMessageSeq != fixture.item.SourceMessageSeq || candidate.WriteSource != fixture.item.WriteSource ||
			!candidate.ObservedAt.Equal(fixture.item.ObservedAt) {
			t.Fatalf("candidate metadata mismatch for %s: got %+v, fixture %+v", candidate.ID, candidate, fixture.item)
		}
		if candidate.FilterReason == "filtered_query" {
			if candidate.Score != 0 {
				t.Fatalf("non-matching candidate score = %v, want 0", candidate.Score)
			}
		} else if candidate.Score <= 0 {
			t.Fatalf("matching candidate %s score = %v, want > 0", candidate.ID, candidate.Score)
		}
	}
	selectedCandidate := findPhase10StoreCandidate(t, res.Candidates, selectedID)
	if selectedCandidate.Score <= 0 {
		t.Fatalf("selected candidate score = %v, want > 0", selectedCandidate.Score)
	}

	// Diagnostic=false 必须完全关闭诊断快照，且不改变正常检索结果。
	opts.Diagnostic = false
	plain, err := st.SearchMemoryItems(opts)
	if err != nil {
		t.Fatalf("SearchMemoryItems(non-diagnostic): %v", err)
	}
	if len(plain.Items) != 1 || plain.Items[0].ID != selectedID {
		t.Fatalf("non-diagnostic items = %v, want [%s]", memoryResultIDs(plain.Items), selectedID)
	}
	if plain.Candidates != nil || plain.CandidateFilterCounts != nil || plain.CandidatesTruncated {
		t.Fatalf("Diagnostic=false leaked diagnostic data: candidates=%+v truncated=%v counts=%+v",
			plain.Candidates, plain.CandidatesTruncated, plain.CandidateFilterCounts)
	}

	// 编译期字段约束 + 序列化审计：候选快照不能承载正文、片段或查询原文。
	candidateType := reflect.TypeOf(MemorySearchCandidate{})
	for i := 0; i < candidateType.NumField(); i++ {
		switch candidateType.Field(i).Name {
		case "Content", "Snippet", "Query":
			t.Fatalf("MemorySearchCandidate unexpectedly exposes sensitive field %q", candidateType.Field(i).Name)
		}
	}
	encoded, err := json.Marshal(res.Candidates)
	if err != nil {
		t.Fatalf("marshal diagnostic candidates: %v", err)
	}
	phase10AssertNoForbiddenJSONKeys(t, encoded, "content", "snippet", "query")
	for _, forbidden := range []string{"aurora", "PHASE10_CONTENT_SELECTED", "PHASE10_CONTENT_STATUS", "PHASE10_CONTENT_RANK"} {
		if strings.Contains(string(encoded), forbidden) {
			t.Fatalf("diagnostic candidate JSON leaked %q: %s", forbidden, encoded)
		}
	}
}

func TestPhase10MemorySearchDiagnosticsCandidateCapsAndTruncation(t *testing.T) {
	t.Run("filtered scan and candidate cap", func(t *testing.T) {
		st := openTestStore(t)
		scope := "qq:group:phase10-diagnostic-cap"
		base := time.Date(2026, 6, 2, 12, 0, 0, 0, time.UTC)
		total := maxMemoryDiagnosticScan + 5
		for i := 0; i < total; i++ {
			id := fmt.Sprintf("mem_p10_cap_%03d", i)
			_, err := st.SaveMemoryItem(MemoryItemRecord{
				ID: id, Scope: scope, Kind: MemoryKindFact,
				Content: fmt.Sprintf("PHASE10_CAP_CONTENT_%03d quietneedle", i), Status: MemoryStatusArchived,
				Source: "manual", SourceEventID: fmt.Sprintf("evt-p10-cap-%03d", i), SourceMessageSeq: i + 1,
				WriteSource: "phase10_cap", ObservedAt: base.Add(time.Duration(i) * time.Second),
				CreatedAt: base.Add(time.Duration(i) * time.Second), UpdatedAt: base.Add(time.Duration(i) * time.Second),
			})
			if err != nil {
				t.Fatalf("SaveMemoryItem(%d): %v", i, err)
			}
		}

		res, err := st.SearchMemoryItems(MemorySearchOptions{
			Scope: scope, Query: "quietneedle", Status: MemoryStatusActive, Limit: 5, Diagnostic: true,
		})
		if err != nil {
			t.Fatalf("SearchMemoryItems cap: %v", err)
		}
		if len(res.Items) != 0 {
			t.Fatalf("filtered query returned items: %v", memoryResultIDs(res.Items))
		}
		if !res.CandidatesTruncated {
			t.Fatal("candidate truncation flag is false despite exceeding scan/candidate caps")
		}
		if len(res.Candidates) != maxMemoryCandidates {
			t.Fatalf("candidates len = %d, want cap %d", len(res.Candidates), maxMemoryCandidates)
		}
		if got := res.CandidateFilterCounts["filtered_status"]; got != maxMemoryDiagnosticScan {
			t.Fatalf("filtered_status count = %d, want scanned cap %d (all=%+v)", got, maxMemoryDiagnosticScan, res.CandidateFilterCounts)
		}
		for _, candidate := range res.Candidates {
			if candidate.FilterReason != "filtered_status" || candidate.Selected {
				t.Fatalf("unexpected capped candidate: %+v", candidate)
			}
		}
	})

	t.Run("selected candidates also honor cap", func(t *testing.T) {
		st := openTestStore(t)
		scope := "qq:group:phase10-diagnostic-selected-cap"
		base := time.Date(2026, 6, 3, 12, 0, 0, 0, time.UTC)
		limit := maxMemoryCandidates + 1
		for i := 0; i < limit; i++ {
			id := fmt.Sprintf("mem_p10_selected_cap_%03d", i)
			_, err := st.SaveMemoryItem(MemoryItemRecord{
				ID: id, Scope: scope, Kind: MemoryKindFact,
				Content: fmt.Sprintf("oversample row %03d", i), Status: MemoryStatusActive,
				Source: "manual", SourceEventID: fmt.Sprintf("evt-p10-selcap-%03d", i), SourceMessageSeq: i + 1,
				WriteSource: "phase10_cap", ObservedAt: base.Add(time.Duration(i) * time.Second),
				CreatedAt: base.Add(time.Duration(i) * time.Second), UpdatedAt: base.Add(time.Duration(i) * time.Second),
				Strength: 1,
			})
			if err != nil {
				t.Fatalf("SaveMemoryItem(%d): %v", i, err)
			}
		}
		res, err := st.SearchMemoryItems(MemorySearchOptions{
			Scope: scope, Query: "oversample", Status: MemoryStatusActive, Limit: limit, Diagnostic: true,
		})
		if err != nil {
			t.Fatalf("SearchMemoryItems selected cap: %v", err)
		}
		if len(res.Items) != limit {
			t.Fatalf("items len = %d, want %d", len(res.Items), limit)
		}
		if !res.CandidatesTruncated {
			t.Fatal("selected candidate truncation flag is false")
		}
		if len(res.Candidates) != maxMemoryCandidates {
			t.Fatalf("selected candidates len = %d, want cap %d", len(res.Candidates), maxMemoryCandidates)
		}
		if got := res.CandidateFilterCounts["selected"]; got != limit {
			t.Fatalf("selected count = %d, want %d", got, limit)
		}
		for _, candidate := range res.Candidates {
			if !candidate.Selected || candidate.FilterReason != "selected" {
				t.Fatalf("unexpected selected candidate: %+v", candidate)
			}
		}
	})
}

func findPhase10StoreCandidate(t *testing.T, candidates []MemorySearchCandidate, id string) MemorySearchCandidate {
	t.Helper()
	for _, candidate := range candidates {
		if candidate.ID == id {
			return candidate
		}
	}
	t.Fatalf("candidate %q not found in %+v", id, candidates)
	return MemorySearchCandidate{}
}

func phase10AssertNoForbiddenJSONKeys(t *testing.T, raw []byte, forbidden ...string) {
	t.Helper()
	var decoded any
	if err := json.Unmarshal(raw, &decoded); err != nil {
		t.Fatalf("unmarshal diagnostic JSON %s: %v", raw, err)
	}
	var walk func(any)
	walk = func(node any) {
		switch value := node.(type) {
		case map[string]any:
			for key, child := range value {
				for _, blocked := range forbidden {
					if strings.EqualFold(key, blocked) {
						t.Fatalf("diagnostic JSON unexpectedly contains forbidden key %q: %s", key, raw)
					}
				}
				walk(child)
			}
		case []any:
			for _, child := range value {
				walk(child)
			}
		}
	}
	walk(decoded)
}
