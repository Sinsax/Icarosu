package tiered_test

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	_ "modernc.org/sqlite"

	"icarosu/internal/config"
	"icarosu/internal/plugins/memory/tiered"
	"icarosu/internal/sdk"
	"icarosu/internal/store"
)

const phase10NoRecallText = "没想起来相关的事。别硬编，可以自然地问一句或承认走神。"

func openPhase10DiagnosticStore(t *testing.T) (*store.Store, string) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "phase10.db")
	st, err := store.Open(config.StoreConfig{Driver: "sqlite", DSN: path})
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })
	return st, path
}

func phase10DiagnosticArgs(t *testing.T, args map[string]any) []byte {
	t.Helper()
	encoded, err := json.Marshal(args)
	if err != nil {
		t.Fatalf("marshal tool args: %v", err)
	}
	return encoded
}

func phase10DiagnosticTool(t *testing.T, p sdk.Plugin, name string) sdk.Tool {
	t.Helper()
	provider, ok := p.(sdk.ToolProvider)
	if !ok {
		t.Fatalf("plugin does not expose tools")
	}
	for _, tool := range provider.Tools() {
		if tool.Name == name {
			return tool
		}
	}
	t.Fatalf("tool %q not found", name)
	return sdk.Tool{}
}

func phase10AfterTurn(t *testing.T, p sdk.Plugin, conv sdk.Conversation, turnID sdk.TurnID, trace *sdk.Trace) {
	t.Helper()
	hook, ok := p.(sdk.TurnHook)
	if !ok {
		t.Fatalf("plugin does not implement TurnHook")
	}
	turn := &sdk.Turn{ID: turnID, Event: sdk.Event{Conversation: conv}, Trace: trace}
	res := sdk.TurnResult{TurnID: turnID, Trace: trace}
	if err := hook.AfterTurn(context.Background(), turn, res); err != nil {
		t.Fatalf("AfterTurn: %v", err)
	}
}

func phase10QueryHash(query string) string {
	sum := sha256.Sum256([]byte(strings.TrimSpace(query)))
	return fmt.Sprintf("%x", sum[:6])
}

func phase10SaveMemory(t *testing.T, st *store.Store, item store.MemoryItemRecord) string {
	t.Helper()
	id, err := st.SaveMemoryItem(item)
	if err != nil {
		t.Fatalf("SaveMemoryItem(%q): %v", item.ID, err)
	}
	return id
}

func phase10FindTraceCandidate(t *testing.T, candidates []sdk.TraceMemoryCandidate, id string) sdk.TraceMemoryCandidate {
	t.Helper()
	for _, candidate := range candidates {
		if candidate.ID == id {
			return candidate
		}
	}
	t.Fatalf("trace candidate %q not found in %+v", id, candidates)
	return sdk.TraceMemoryCandidate{}
}

func phase10AssertTraceDiagnosticRedacted(t *testing.T, value any, forbidden ...string) {
	t.Helper()
	raw, err := json.Marshal(value)
	if err != nil {
		t.Fatalf("marshal diagnostic trace: %v", err)
	}
	phase10AssertNoForbiddenJSONKeys(t, raw, "content", "snippet", "query")
	for _, needle := range forbidden {
		if needle == "" {
			continue
		}
		if strings.Contains(string(raw), needle) {
			t.Fatalf("diagnostic trace JSON leaked %q: %s", needle, raw)
		}
	}
}

func phase10AssertTraceTypesDoNotExposeBodies(t *testing.T) {
	t.Helper()
	for _, typ := range []reflect.Type{
		reflect.TypeOf(sdk.TraceMemoryRecall{}),
		reflect.TypeOf(sdk.TraceMemoryCandidate{}),
	} {
		for i := 0; i < typ.NumField(); i++ {
			switch typ.Field(i).Name {
			case "Content", "Snippet", "Query":
				t.Fatalf("%s unexpectedly exposes sensitive field %q", typ.Name(), typ.Field(i).Name)
			}
		}
	}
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

func TestPhase10MemoryRecallTraceCandidatesFiltersAndRedaction(t *testing.T) {
	st, _ := openPhase10DiagnosticStore(t)
	scope := "qq:group:phase10-recall-trace"
	base := time.Date(2026, 6, 10, 9, 0, 0, 0, time.UTC)
	since := base
	until := base.Add(24 * time.Hour)

	type fixture struct {
		item store.MemoryItemRecord
	}
	fixtures := []fixture{
		{item: store.MemoryItemRecord{
			ID: "mem_p10_trace_selected", Scope: scope, Kind: store.MemoryKindFact,
			Content: "PHASE10_TRACE_CONTENT_SELECTED cobaltwave cobaltwave cobaltwave cobaltwave cobaltwave",
			Status:  store.MemoryStatusActive, Source: "phase10_manual", SourceEventID: "evt-p10-trace-selected",
			SourceMessageSeq: 21, WriteSource: "phase10_trace_seed", ObservedAt: base.Add(10 * time.Hour),
			CreatedAt: base.Add(10 * time.Hour), UpdatedAt: base.Add(10 * time.Hour), Strength: 2,
		}},
		{item: store.MemoryItemRecord{
			ID: "mem_p10_trace_status", Scope: scope, Kind: store.MemoryKindFact,
			Content: "PHASE10_TRACE_CONTENT_STATUS cobaltwave archived", Status: store.MemoryStatusArchived,
			Source: "phase10_manual", SourceEventID: "evt-p10-trace-status", SourceMessageSeq: 22,
			WriteSource: "phase10_trace_seed", ObservedAt: base.Add(9 * time.Hour),
			CreatedAt: base.Add(9 * time.Hour), UpdatedAt: base.Add(9 * time.Hour), Strength: 1,
		}},
		{item: store.MemoryItemRecord{
			ID: "mem_p10_trace_kind", Scope: scope, Kind: store.MemoryKindPreference,
			Content: "PHASE10_TRACE_CONTENT_KIND cobaltwave preference", Status: store.MemoryStatusActive,
			Source: "phase10_manual", SourceEventID: "evt-p10-trace-kind", SourceMessageSeq: 23,
			WriteSource: "phase10_trace_seed", ObservedAt: base.Add(8 * time.Hour),
			CreatedAt: base.Add(8 * time.Hour), UpdatedAt: base.Add(8 * time.Hour), Strength: 1,
		}},
		{item: store.MemoryItemRecord{
			ID: "mem_p10_trace_time", Scope: scope, Kind: store.MemoryKindFact,
			Content: "PHASE10_TRACE_CONTENT_TIME cobaltwave old", Status: store.MemoryStatusActive,
			Source: "phase10_manual", SourceEventID: "evt-p10-trace-time", SourceMessageSeq: 24,
			WriteSource: "phase10_trace_seed", ObservedAt: base.Add(-48 * time.Hour),
			CreatedAt: base.Add(-48 * time.Hour), UpdatedAt: base.Add(-48 * time.Hour), Strength: 1,
		}},
		{item: store.MemoryItemRecord{
			ID: "mem_p10_trace_query", Scope: scope, Kind: store.MemoryKindFact,
			Content: "PHASE10_TRACE_CONTENT_QUERY unrelatedwalrus", Status: store.MemoryStatusActive,
			Source: "phase10_manual", SourceEventID: "evt-p10-trace-query", SourceMessageSeq: 25,
			WriteSource: "phase10_trace_seed", ObservedAt: base.Add(7 * time.Hour),
			CreatedAt: base.Add(7 * time.Hour), UpdatedAt: base.Add(7 * time.Hour), Strength: 1,
		}},
		{item: store.MemoryItemRecord{
			ID: "mem_p10_trace_rank", Scope: scope, Kind: store.MemoryKindFact,
			Content: "PHASE10_TRACE_CONTENT_RANK cobaltwave secondary filler token text", Status: store.MemoryStatusActive,
			Source: "phase10_manual", SourceEventID: "evt-p10-trace-rank", SourceMessageSeq: 26,
			WriteSource: "phase10_trace_seed", ObservedAt: base.Add(6 * time.Hour),
			CreatedAt: base.Add(6 * time.Hour), UpdatedAt: base.Add(6 * time.Hour), Strength: 1,
		}},
	}
	for _, fixture := range fixtures {
		item := fixture.item
		id := phase10SaveMemory(t, st, item)
		if id != item.ID {
			t.Fatalf("saved id = %q, want %q", id, item.ID)
		}
	}

	p := tiered.NewWithStore(st, tiered.DefaultConfig(), nil, nil)
	recall := phase10DiagnosticTool(t, p, "memory_recall")
	conv := sdk.Conversation{ID: sdk.ConversationID(scope), Kind: "group"}
	turnID := sdk.TurnID("turn-p10-trace")
	query := "  cobaltwave  "
	args := phase10DiagnosticArgs(t, map[string]any{
		"query": query, "kind": "fact", "since": since.Format(time.RFC3339Nano),
		"until": until.Format(time.RFC3339Nano), "limit": 1,
	})
	res, err := recall.Execute(context.Background(), sdk.ToolCall{
		TurnID: turnID, Conversation: conv, Arguments: args,
	})
	if err != nil {
		t.Fatalf("memory_recall: %v", err)
	}
	if !strings.Contains(res.Text, "PHASE10_TRACE_CONTENT_SELECTED") {
		t.Fatalf("recall text missing selected memory: %q", res.Text)
	}
	var recalledIDs []string
	if err := json.Unmarshal([]byte(res.Meta["recalled_memory_ids"]), &recalledIDs); err != nil {
		t.Fatalf("decode recalled ids: %v meta=%+v", err, res.Meta)
	}
	if len(recalledIDs) != 1 || recalledIDs[0] != "mem_p10_trace_selected" {
		t.Fatalf("recalled ids = %v, want selected only", recalledIDs)
	}

	trace := &sdk.Trace{Tools: []sdk.TraceTool{{Name: "memory_recall", OK: true}}}
	phase10AfterTurn(t, p, conv, turnID, trace)
	diag := trace.MemoryRecall
	if diag == nil {
		t.Fatal("AfterTurn did not populate trace.MemoryRecall")
	}
	if diag.QueryHash != phase10QueryHash(query) || diag.QueryHash == strings.TrimSpace(query) {
		t.Fatalf("query hash = %q, want redacted hash of %q", diag.QueryHash, strings.TrimSpace(query))
	}
	if diag.QueryRunes != utf8.RuneCountInString(strings.TrimSpace(query)) {
		t.Fatalf("query runes = %d, want %d", diag.QueryRunes, utf8.RuneCountInString(strings.TrimSpace(query)))
	}
	if diag.Kind != "fact" || diag.Status != store.MemoryStatusActive || diag.Limit != 1 ||
		!diag.Since.Equal(since) || !diag.Until.Equal(until) {
		t.Fatalf("diagnostic filters mismatch: %+v", diag)
	}
	if diag.Degraded || diag.ZeroResult || diag.Error != "" || diag.CandidateTruncated {
		t.Fatalf("unexpected diagnostic state: %+v", diag)
	}

	wantReasons := map[string]string{
		"mem_p10_trace_selected": "selected",
		"mem_p10_trace_status":   "filtered_status",
		"mem_p10_trace_kind":     "filtered_kind",
		"mem_p10_trace_time":     "filtered_time",
		"mem_p10_trace_query":    "filtered_query",
		"mem_p10_trace_rank":     "filtered_rank_or_limit",
	}
	if len(diag.Candidates) != len(wantReasons) {
		t.Fatalf("trace candidates = %d, want %d: %+v", len(diag.Candidates), len(wantReasons), diag.Candidates)
	}
	for _, candidate := range diag.Candidates {
		want, ok := wantReasons[candidate.ID]
		if !ok {
			t.Fatalf("unexpected trace candidate: %+v", candidate)
		}
		if candidate.FilterReason != want || candidate.Selected != (want == "selected") {
			t.Fatalf("candidate %s = %+v, want reason %q", candidate.ID, candidate, want)
		}
		if candidate.Source != "phase10_manual" || candidate.WriteSource != "phase10_trace_seed" {
			t.Fatalf("candidate provenance lost for %s: %+v", candidate.ID, candidate)
		}
		if candidate.Status == "" || candidate.Kind == "" || candidate.ObservedAt.IsZero() {
			t.Fatalf("candidate metadata incomplete: %+v", candidate)
		}
		if want == "filtered_query" {
			if candidate.Score != 0 {
				t.Fatalf("filtered_query candidate score = %v, want 0", candidate.Score)
			}
		} else if candidate.Score <= 0 {
			t.Fatalf("matching candidate %s score = %v, want > 0", candidate.ID, candidate.Score)
		}
	}
	selected := phase10FindTraceCandidate(t, diag.Candidates, "mem_p10_trace_selected")
	if selected.SourceEventID != "evt-p10-trace-selected" || selected.SourceMessageSeq != 21 || selected.Score <= 0 {
		t.Fatalf("selected candidate provenance/score mismatch: %+v", selected)
	}
	if len(trace.RecalledMemoryIDs) != 1 || trace.RecalledMemoryIDs[0] != "mem_p10_trace_selected" {
		t.Fatalf("trace recalled ids = %v, want selected only", trace.RecalledMemoryIDs)
	}

	phase10AssertTraceTypesDoNotExposeBodies(t)
	phase10AssertTraceDiagnosticRedacted(t, trace,
		"cobaltwave", "PHASE10_TRACE_CONTENT_SELECTED", "PHASE10_TRACE_CONTENT_STATUS", "PHASE10_TRACE_CONTENT_RANK")
}

func TestPhase10MemoryRecallZeroResultTrace(t *testing.T) {
	st, _ := openPhase10DiagnosticStore(t)
	scope := "qq:group:phase10-zero-result"
	id := phase10SaveMemory(t, st, store.MemoryItemRecord{
		ID: "mem_p10_zero_guard", Scope: scope, Kind: store.MemoryKindFact,
		Content: "PHASE10_ZERO_CONTENT_GUARD unrelatedwalrus", Status: store.MemoryStatusActive,
		Source: "phase10_manual", SourceEventID: "evt-p10-zero-guard", SourceMessageSeq: 31,
		WriteSource: "phase10_zero_seed", ObservedAt: time.Date(2026, 6, 11, 9, 0, 0, 0, time.UTC),
		CreatedAt: time.Date(2026, 6, 11, 9, 0, 0, 0, time.UTC),
	})
	p := tiered.NewWithStore(st, tiered.DefaultConfig(), nil, nil)
	recall := phase10DiagnosticTool(t, p, "memory_recall")
	conv := sdk.Conversation{ID: sdk.ConversationID(scope), Kind: "group"}
	turnID := sdk.TurnID("turn-p10-zero")
	query := "zeroabsorbprobe"
	res, err := recall.Execute(context.Background(), sdk.ToolCall{
		TurnID: turnID, Conversation: conv,
		Arguments: phase10DiagnosticArgs(t, map[string]any{"query": query, "limit": 3}),
	})
	if err != nil {
		t.Fatalf("zero-result recall: %v", err)
	}
	if res.Text != phase10NoRecallText {
		t.Fatalf("zero-result text = %q, want %q", res.Text, phase10NoRecallText)
	}

	trace := &sdk.Trace{Tools: []sdk.TraceTool{{Name: "memory_recall", OK: true}}}
	phase10AfterTurn(t, p, conv, turnID, trace)
	diag := trace.MemoryRecall
	if diag == nil {
		t.Fatal("zero-result call did not record trace.MemoryRecall")
	}
	if !diag.ZeroResult || diag.Error != "" || diag.Degraded || diag.CandidateTruncated {
		t.Fatalf("zero-result diagnostic state mismatch: %+v", diag)
	}
	if diag.QueryHash != phase10QueryHash(query) || diag.QueryRunes != utf8.RuneCountInString(query) ||
		diag.Limit != 3 || diag.Status != store.MemoryStatusActive {
		t.Fatalf("zero-result diagnostic metadata mismatch: %+v", diag)
	}
	if len(diag.Candidates) != 1 {
		t.Fatalf("zero-result candidates = %+v, want one filtered_query candidate", diag.Candidates)
	}
	candidate := diag.Candidates[0]
	if candidate.ID != id || candidate.Selected || candidate.FilterReason != "filtered_query" || candidate.Score != 0 {
		t.Fatalf("zero-result candidate = %+v, want filtered_query for %s", candidate, id)
	}
	if len(trace.RecalledMemoryIDs) != 0 {
		t.Fatalf("zero-result trace recalled ids = %v, want empty", trace.RecalledMemoryIDs)
	}
	phase10AssertTraceDiagnosticRedacted(t, trace, query, "PHASE10_ZERO_CONTENT_GUARD")
}

func TestPhase10MemoryRecallDegradedFTSStillRecordsDiagnosticTrace(t *testing.T) {
	st, path := openPhase10DiagnosticStore(t)
	scope := "qq:group:phase10-degraded-trace"
	id := phase10SaveMemory(t, st, store.MemoryItemRecord{
		ID: "mem_p10_degraded", Scope: scope, Kind: store.MemoryKindFact,
		Content: "PHASE10_DEGRADED_CONTENT signalbeacon", Status: store.MemoryStatusActive,
		Source: "phase10_manual", SourceEventID: "evt-p10-degraded", SourceMessageSeq: 41,
		WriteSource: "phase10_degraded_seed", ObservedAt: time.Date(2026, 6, 12, 9, 0, 0, 0, time.UTC),
		CreatedAt: time.Date(2026, 6, 12, 9, 0, 0, 0, time.UTC), Strength: 1,
	})
	raw, err := sql.Open("sqlite", "file:"+path+"?_pragma=busy_timeout(5000)")
	if err != nil {
		t.Fatalf("open raw sqlite: %v", err)
	}
	for _, stmt := range []string{
		`DROP TRIGGER IF EXISTS memory_items_fts_ai`,
		`DROP TRIGGER IF EXISTS memory_items_fts_ad`,
		`DROP TRIGGER IF EXISTS memory_items_fts_au`,
		`DROP TABLE IF EXISTS memory_items_fts`,
	} {
		if _, err := raw.Exec(stmt); err != nil {
			_ = raw.Close()
			t.Fatalf("drop FTS object %q: %v", stmt, err)
		}
	}
	if err := raw.Close(); err != nil {
		t.Fatalf("close raw sqlite: %v", err)
	}

	p := tiered.NewWithStore(st, tiered.DefaultConfig(), nil, nil)
	recall := phase10DiagnosticTool(t, p, "memory_recall")
	conv := sdk.Conversation{ID: sdk.ConversationID(scope), Kind: "group"}
	turnID := sdk.TurnID("turn-p10-degraded")
	query := "signalbeacon"
	res, err := recall.Execute(context.Background(), sdk.ToolCall{
		TurnID: turnID, Conversation: conv,
		Arguments: phase10DiagnosticArgs(t, map[string]any{"query": query, "limit": 5}),
	})
	if err != nil {
		t.Fatalf("degraded recall: %v", err)
	}
	if strings.TrimSpace(res.Meta["recall_degraded"]) == "" {
		t.Fatalf("degraded recall did not expose recall_degraded meta: %+v", res.Meta)
	}
	if !strings.Contains(res.Text, "PHASE10_DEGRADED_CONTENT") {
		t.Fatalf("degraded recall lost memory: %q", res.Text)
	}

	trace := &sdk.Trace{Tools: []sdk.TraceTool{{Name: "memory_recall", OK: true}}}
	phase10AfterTurn(t, p, conv, turnID, trace)
	diag := trace.MemoryRecall
	if diag == nil {
		t.Fatal("degraded recall did not record trace.MemoryRecall")
	}
	if !diag.Degraded || strings.TrimSpace(diag.DegradedReason) == "" || diag.Error != "" || diag.ZeroResult {
		t.Fatalf("degraded diagnostic state mismatch: %+v", diag)
	}
	if diag.QueryHash != phase10QueryHash(query) || diag.QueryRunes != utf8.RuneCountInString(query) {
		t.Fatalf("degraded query metadata mismatch: %+v", diag)
	}
	selected := phase10FindTraceCandidate(t, diag.Candidates, id)
	if !selected.Selected || selected.FilterReason != "selected" || selected.Score <= 0 {
		t.Fatalf("degraded selected candidate = %+v", selected)
	}
	if got := p.(sdk.Reporter).Report(context.Background()).Counters["recall_degraded"]; got != 1 {
		t.Fatalf("recall_degraded counter = %d, want 1", got)
	}
	phase10AssertTraceDiagnosticRedacted(t, trace, query, "PHASE10_DEGRADED_CONTENT")
}

func TestPhase10MemoryRecallStoreErrorUsesLegacyStoreInterface(t *testing.T) {
	realStore, _ := openPhase10DiagnosticStore(t)
	searchErr := errors.New("phase10 scripted search failure")
	legacy := &phase10LegacyErrorStore{base: realStore, searchErr: searchErr}
	p := tiered.NewWithStore(legacy, tiered.DefaultConfig(), nil, nil)
	recall := phase10DiagnosticTool(t, p, "memory_recall")
	conv := sdk.Conversation{ID: "qq:group:phase10-store-error", Kind: "group"}
	turnID := sdk.TurnID("turn-p10-store-error")
	query := "errorprobe9182"
	_, err := recall.Execute(context.Background(), sdk.ToolCall{
		TurnID: turnID, Conversation: conv,
		Arguments: phase10DiagnosticArgs(t, map[string]any{"query": query, "limit": 2}),
	})
	if !errors.Is(err, searchErr) {
		t.Fatalf("recall error = %v, want scripted error", err)
	}
	if legacy.searchCalls != 1 {
		t.Fatalf("legacy store search calls = %d, want 1", legacy.searchCalls)
	}
	if !legacy.lastSearch.Diagnostic || legacy.lastSearch.Scope != string(conv.ID) ||
		legacy.lastSearch.Query != query || legacy.lastSearch.Status != store.MemoryStatusActive ||
		legacy.lastSearch.Limit != 2 {
		t.Fatalf("recall search options = %+v", legacy.lastSearch)
	}

	trace := &sdk.Trace{}
	phase10AfterTurn(t, p, conv, turnID, trace)
	diag := trace.MemoryRecall
	if diag == nil {
		t.Fatal("store error did not record trace.MemoryRecall")
	}
	if diag.Error != "store_error" || diag.QueryHash != phase10QueryHash(query) ||
		diag.QueryRunes != utf8.RuneCountInString(query) || diag.Limit != 2 ||
		diag.Status != store.MemoryStatusActive || len(diag.Candidates) != 0 {
		t.Fatalf("store-error diagnostic mismatch: %+v", diag)
	}
	if len(trace.RecalledMemoryIDs) != 0 {
		t.Fatalf("store error recalled ids = %v, want empty", trace.RecalledMemoryIDs)
	}
	phase10AssertTraceDiagnosticRedacted(t, trace, query)
}

func TestPhase10MemoryRecallBudgetTruncationMarksFilteredBudget(t *testing.T) {
	st, _ := openPhase10DiagnosticStore(t)
	scope := "qq:group:phase10-budget"
	base := time.Date(2026, 6, 13, 9, 0, 0, 0, time.UTC)
	primaryID := phase10SaveMemory(t, st, store.MemoryItemRecord{
		ID: "mem_p10_budget_primary", Scope: scope, Kind: store.MemoryKindFact,
		Content: "PHASE10_BUDGET_CONTENT_PRIMARY budgetsignal budgetsignal budgetsignal",
		Status:  store.MemoryStatusActive, Source: "phase10_manual", SourceEventID: "evt-p10-budget-primary",
		SourceMessageSeq: 51, WriteSource: "phase10_budget_seed", ObservedAt: base,
		CreatedAt: base, UpdatedAt: base, Strength: 2,
	})
	secondaryID := phase10SaveMemory(t, st, store.MemoryItemRecord{
		ID: "mem_p10_budget_secondary", Scope: scope, Kind: store.MemoryKindFact,
		Content: "PHASE10_BUDGET_CONTENT_SECONDARY budgetsignal filler token text",
		Status:  store.MemoryStatusActive, Source: "phase10_manual", SourceEventID: "evt-p10-budget-secondary",
		SourceMessageSeq: 52, WriteSource: "phase10_budget_seed", ObservedAt: base.Add(time.Minute),
		CreatedAt: base.Add(time.Minute), UpdatedAt: base.Add(time.Minute), Strength: 1,
	})
	cfg := tiered.DefaultConfig()
	cfg.LongTerm.RecallBudgetTokens = 5
	p := tiered.NewWithStore(st, cfg, nil, nil)
	recall := phase10DiagnosticTool(t, p, "memory_recall")
	conv := sdk.Conversation{ID: sdk.ConversationID(scope), Kind: "group"}
	turnID := sdk.TurnID("turn-p10-budget")
	query := "budgetsignal"
	res, err := recall.Execute(context.Background(), sdk.ToolCall{
		TurnID: turnID, Conversation: conv,
		Arguments: phase10DiagnosticArgs(t, map[string]any{"query": query, "limit": 2}),
	})
	if err != nil {
		t.Fatalf("budget recall: %v", err)
	}
	if !strings.Contains(res.Text, "PHASE10_BUDGET_CONTENT_PRIMARY") || strings.Contains(res.Text, "PHASE10_BUDGET_CONTENT_SECONDARY") {
		t.Fatalf("budget recall text = %q, want primary only", res.Text)
	}
	var ids []string
	if err := json.Unmarshal([]byte(res.Meta["recalled_memory_ids"]), &ids); err != nil {
		t.Fatalf("decode budget recalled ids: %v meta=%+v", err, res.Meta)
	}
	if len(ids) != 1 || ids[0] != primaryID {
		t.Fatalf("budget recalled ids = %v, want [%s]", ids, primaryID)
	}

	trace := &sdk.Trace{Tools: []sdk.TraceTool{{Name: "memory_recall", OK: true}}}
	phase10AfterTurn(t, p, conv, turnID, trace)
	diag := trace.MemoryRecall
	if diag == nil {
		t.Fatal("budget truncation did not record trace.MemoryRecall")
	}
	if diag.ZeroResult || diag.Error != "" || diag.Degraded || diag.CandidateTruncated {
		t.Fatalf("budget diagnostic state mismatch: %+v", diag)
	}
	if len(diag.Candidates) != 2 {
		t.Fatalf("budget candidates = %+v, want primary and secondary", diag.Candidates)
	}
	primary := phase10FindTraceCandidate(t, diag.Candidates, primaryID)
	secondary := phase10FindTraceCandidate(t, diag.Candidates, secondaryID)
	if !primary.Selected || primary.FilterReason != "selected" {
		t.Fatalf("primary candidate = %+v, want selected", primary)
	}
	if secondary.Selected || secondary.FilterReason != "filtered_budget" {
		t.Fatalf("secondary candidate = %+v, want filtered_budget", secondary)
	}
	if len(trace.RecalledMemoryIDs) != 1 || trace.RecalledMemoryIDs[0] != primaryID {
		t.Fatalf("budget trace recalled ids = %v, want [%s]", trace.RecalledMemoryIDs, primaryID)
	}
	phase10AssertTraceDiagnosticRedacted(t, trace,
		query, "PHASE10_BUDGET_CONTENT_PRIMARY", "PHASE10_BUDGET_CONTENT_SECONDARY")
}

func TestPhase10MemoryRecallMultipleCallsKeepFinalDiagnosticAndAllIDs(t *testing.T) {
	st, _ := openPhase10DiagnosticStore(t)
	scope := "qq:group:phase10-multi-recall"
	base := time.Date(2026, 6, 14, 9, 0, 0, 0, time.UTC)
	alphaID := phase10SaveMemory(t, st, store.MemoryItemRecord{
		ID: "mem_p10_multi_alpha", Scope: scope, Kind: store.MemoryKindFact,
		Content: "PHASE10_MULTI_CONTENT_ALPHA alphawave10", Status: store.MemoryStatusActive,
		Source: "phase10_manual", SourceEventID: "evt-p10-multi-alpha", SourceMessageSeq: 61,
		WriteSource: "phase10_multi_seed", ObservedAt: base, CreatedAt: base, UpdatedAt: base,
	})
	betaID := phase10SaveMemory(t, st, store.MemoryItemRecord{
		ID: "mem_p10_multi_beta", Scope: scope, Kind: store.MemoryKindFact,
		Content: "PHASE10_MULTI_CONTENT_BETA betawave10", Status: store.MemoryStatusActive,
		Source: "phase10_manual", SourceEventID: "evt-p10-multi-beta", SourceMessageSeq: 62,
		WriteSource: "phase10_multi_seed", ObservedAt: base.Add(time.Minute),
		CreatedAt: base.Add(time.Minute), UpdatedAt: base.Add(time.Minute),
	})
	p := tiered.NewWithStore(st, tiered.DefaultConfig(), nil, nil)
	recall := phase10DiagnosticTool(t, p, "memory_recall")
	conv := sdk.Conversation{ID: sdk.ConversationID(scope), Kind: "group"}
	turnID := sdk.TurnID("turn-p10-multi")
	for _, query := range []string{"alphawave10", "betawave10"} {
		if _, err := recall.Execute(context.Background(), sdk.ToolCall{
			TurnID: turnID, Conversation: conv,
			Arguments: phase10DiagnosticArgs(t, map[string]any{"query": query, "limit": 1}),
		}); err != nil {
			t.Fatalf("memory_recall(%q): %v", query, err)
		}
	}

	trace := &sdk.Trace{Tools: []sdk.TraceTool{{Name: "memory_recall", OK: true}}}
	phase10AfterTurn(t, p, conv, turnID, trace)
	diag := trace.MemoryRecall
	if diag == nil {
		t.Fatal("multiple recalls lost final trace.MemoryRecall")
	}
	if diag.QueryHash != phase10QueryHash("betawave10") ||
		diag.QueryRunes != utf8.RuneCountInString("betawave10") {
		t.Fatalf("final diagnostic should reflect last recall, got %+v", diag)
	}
	selected := phase10FindTraceCandidate(t, diag.Candidates, betaID)
	if !selected.Selected || selected.FilterReason != "selected" {
		t.Fatalf("final diagnostic selected candidate = %+v, want beta", selected)
	}
	if alpha := phase10FindTraceCandidate(t, diag.Candidates, alphaID); alpha.Selected || alpha.FilterReason != "filtered_query" {
		t.Fatalf("alpha candidate in final diagnostic = %+v, want filtered_query", alpha)
	}
	seen := map[string]bool{}
	for _, id := range trace.RecalledMemoryIDs {
		seen[id] = true
	}
	if len(seen) != 2 || !seen[alphaID] || !seen[betaID] {
		t.Fatalf("multi-recall ids = %v, want both %s and %s", trace.RecalledMemoryIDs, alphaID, betaID)
	}
	phase10AssertTraceDiagnosticRedacted(t, trace,
		"alphawave10", "betawave10", "PHASE10_MULTI_CONTENT_ALPHA", "PHASE10_MULTI_CONTENT_BETA")
}

// phase10LegacyErrorStore deliberately wraps only tiered.Store's original method set
// instead of embedding *store.Store. This keeps the Phase 10 diagnostics test honest:
// the plugin must continue to work with legacy stores that do not expose optional
// governance/diagnostic extension interfaces.
type phase10LegacyErrorStore struct {
	base        tiered.Store
	searchErr   error
	searchCalls int
	lastSearch  store.MemorySearchOptions
}

var _ tiered.Store = (*phase10LegacyErrorStore)(nil)

func (s *phase10LegacyErrorStore) AppendConversationMessage(msg store.ConversationMessageRecord) (int64, error) {
	return s.base.AppendConversationMessage(msg)
}

func (s *phase10LegacyErrorStore) ListConversationMessagesAfter(conversationID string, afterSeq uint64, limit int) ([]store.ConversationMessageRecord, error) {
	return s.base.ListConversationMessagesAfter(conversationID, afterSeq, limit)
}

func (s *phase10LegacyErrorStore) ListConversationMessages(conversationID string) ([]store.ConversationMessageRecord, error) {
	return s.base.ListConversationMessages(conversationID)
}

func (s *phase10LegacyErrorStore) DeleteConversationMessagesUpTo(conversationID string, uptoSeq uint64) (int64, error) {
	return s.base.DeleteConversationMessagesUpTo(conversationID, uptoSeq)
}

func (s *phase10LegacyErrorStore) FindConversationMessageSeq(conversationID, eventID, role string) (int, error) {
	return s.base.FindConversationMessageSeq(conversationID, eventID, role)
}

func (s *phase10LegacyErrorStore) GetConversationState(conversationID string) (store.ConversationStateRecord, error) {
	return s.base.GetConversationState(conversationID)
}

func (s *phase10LegacyErrorStore) SaveConversationState(state store.ConversationStateRecord) error {
	return s.base.SaveConversationState(state)
}

func (s *phase10LegacyErrorStore) SaveMemoryItem(item store.MemoryItemRecord) (string, error) {
	return s.base.SaveMemoryItem(item)
}

func (s *phase10LegacyErrorStore) SearchMemoryItems(opts store.MemorySearchOptions) (store.MemorySearchResult, error) {
	s.searchCalls++
	s.lastSearch = opts
	if s.searchErr != nil {
		return store.MemorySearchResult{}, s.searchErr
	}
	return s.base.SearchMemoryItems(opts)
}

func (s *phase10LegacyErrorStore) ListAllMemoryItems(scope string) ([]store.MemoryItemRecord, error) {
	return s.base.ListAllMemoryItems(scope)
}

func (s *phase10LegacyErrorStore) RecordMemoryFeedback(id string, success bool, strengthDelta, salienceDelta float64) error {
	return s.base.RecordMemoryFeedback(id, success, strengthDelta, salienceDelta)
}

func (s *phase10LegacyErrorStore) RecordToolUsage(scope, tool string, success bool, at time.Time) error {
	return s.base.RecordToolUsage(scope, tool, success, at)
}

func (s *phase10LegacyErrorStore) ListToolUsage(scope string, limit int) ([]store.ToolUsageRecord, error) {
	return s.base.ListToolUsage(scope, limit)
}
