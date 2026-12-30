package runtime

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"icarosu/internal/config"
	"icarosu/internal/kernel"
	"icarosu/internal/sdk"
	"icarosu/internal/store"
)

type diagnosticMetricPlugin struct {
	id       string
	counters map[string]int64
}

func (p diagnosticMetricPlugin) ID() string { return p.id }
func (p diagnosticMetricPlugin) Report(ctx context.Context) sdk.ModuleReport {
	return sdk.ModuleReport{ID: p.id, Name: p.id, Kind: "plugin", Status: "running", Health: sdk.Healthy(), Counters: p.counters}
}

func TestDiagnosticTraceSanitizesIdentifiersAndText(t *testing.T) {
	var truncated bool
	summary := &sdk.SummaryHealth{
		SchemaVersion:     1,
		LastFailureCode:   "llm_error",
		LastFailureReason: "password=hunter2 Authorization: Bearer secret-bearer full-body-canary",
	}
	trace := sdk.Trace{
		TurnID: "turn-full-identifier", ConversationID: "qq:user:123456", ActorID: "actor-full-identifier",
		Decision: sdk.Decision{Kind: sdk.DecisionReply, Reason: "policy:用户说：这是私密正文}"},
		Tier:     "group", WorkingSummaryTokens: 120, WorkingRecentTokens: 80, StartedAt: time.Now(), LatencyMS: 12,
		Summary:   summary,
		Attention: &sdk.TraceAttention{Mode: "shadow", Signal: "random", WouldReason: "cooldown", FinalReason: "random"},
		MemoryRecall: &sdk.TraceMemoryRecall{
			QueryHash: "query-ref", QueryRunes: 4, Status: "active", Degraded: true,
			DegradedReason: "memory FTS virtual table is missing; password=detail-secret",
			Candidates: []sdk.TraceMemoryCandidate{{
				ID: "qq:user:987654321", Kind: "fact", Status: "active", Source: "qq:user:987654321",
				SourceEventID: "evt-full-identifier", WriteSource: "sk-abcdefghij",
				Score: 2, ScoreKind: "bm25", Selected: true, FilterReason: "selected",
			}},
		},
		ToolSelection: &sdk.TraceToolSelection{
			Selector: "combined", Kept: []string{"time_now"}, Limit: 8,
			Reasons: map[string]string{"time_now": "REASON_TEXT_CANARY chat-body"}, RankingReasons: map[string]string{"time_now": "secret-ranking-text"},
		},
		Tools:             []sdk.TraceTool{{Name: "memory_recall", OK: true, Error: "TOOL_ERROR_CANARY token=tool-secret"}},
		RecalledMemoryIDs: []string{"qq:user:987654321"},
		LLM:               []sdk.TraceLLM{{Round: 1, Error: "LLM_ERROR_CANARY password=llm-secret"}},
		Actions:           []sdk.TraceAction{{Adapter: "local", OK: false, Error: "ACTION_ERROR_CANARY Bearer action-secret"}},
		Errors:            []sdk.TraceError{{Stage: "turn", Code: "e", Message: "TRACE_ERROR_CANARY message-body-secret"}},
	}
	got := diagnosticTrace(trace, &truncated)
	if got.TurnRef == string(trace.TurnID) || got.ConversationRef == string(trace.ConversationID) ||
		got.ActorRef == string(trace.ActorID) || got.TurnRef == "" || got.ConversationRef == "" || got.ActorRef == "" {
		t.Fatalf("diagnostic trace leaked full identifiers: %+v", got)
	}
	if got.DecisionReason != "redacted_reason" || strings.Contains(got.DecisionReason, "私密正文") {
		t.Fatalf("decision reason leaked free-text content: %q", got.DecisionReason)
	}
	if got.Summary == nil || got.Summary.LastFailureReason != "" || got.Summary.LastFailureCode != "llm_error" {
		t.Fatalf("summary failure reason text must collapse to stable code: %+v", got.Summary)
	}
	if got.MemoryRecall == nil || got.MemoryRecall.DegradedReason != "fts_fallback" || got.MemoryRecall.Error != "" {
		t.Fatalf("memory recall degraded detail must collapse to stable code: %+v", got.MemoryRecall)
	}
	if len(got.MemoryRecall.Candidates) != 1 || got.MemoryRecall.Candidates[0].SourceEventID == "evt-full-identifier" ||
		got.MemoryRecall.Candidates[0].SourceEventID == "" || got.MemoryRecall.Candidates[0].ID == "qq:user:987654321" ||
		got.MemoryRecall.Candidates[0].Source != "other" || got.MemoryRecall.Candidates[0].WriteSource != "other" ||
		len(got.RecalledMemoryIDs) != 1 || got.RecalledMemoryIDs[0] == "qq:user:987654321" {
		t.Fatalf("memory candidate identifiers/source were not sanitized: candidates=%+v recalled=%v", got.MemoryRecall.Candidates, got.RecalledMemoryIDs)
	}
	if !truncated {
		t.Fatal("sanitization should mark snapshot truncated/redacted")
	}
	encoded, err := json.Marshal(got)
	if err != nil {
		t.Fatalf("marshal diagnostic trace: %v", err)
	}
	if got.ToolSelection == nil || got.ToolSelection.Reasons != nil || got.ToolSelection.RankingReasons != nil {
		t.Fatalf("tool selection free-text reasons must be omitted from snapshot: %+v", got.ToolSelection)
	}
	for _, canary := range []string{
		"hunter2", "secret-bearer", "full-body-canary", "tool-secret", "llm-secret",
		"action-secret", "message-body-secret", "TOOL_ERROR_CANARY", "LLM_ERROR_CANARY",
		"ACTION_ERROR_CANARY", "TRACE_ERROR_CANARY", "REASON_TEXT_CANARY", "chat-body", "secret-ranking-text",
		"qq:user:987654321", "sk-abcdefghij", "私密正文", "detail-secret",
	} {
		if strings.Contains(string(encoded), canary) {
			t.Fatalf("diagnostic trace JSON leaked %q: %s", canary, encoded)
		}
	}
}

func TestAdminViewDiagnosticSnapshotMissingSectionsAndMetricsAggregation(t *testing.T) {
	cfg := storeConfigForDiagnosticTest(t)
	st, err := store.Open(cfg)
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	defer st.Close()
	id, err := st.SaveMemoryItem(store.MemoryItemRecord{
		Scope: "qq:group:diag", Kind: store.MemoryKindFact, Content: "诊断审计条目", Status: store.MemoryStatusActive,
	})
	if err != nil {
		t.Fatalf("SaveMemoryItem: %v", err)
	}
	if _, err := st.ForgetMemory(sdk.MemoryTargetRequest{
		Scope: "qq:group:diag", TargetID: id, ActorID: "admin-full", ActorIsAdmin: true, Confirm: true, Reason: "诊断审计",
	}); err != nil {
		t.Fatalf("ForgetMemory: %v", err)
	}
	k := kernel.New(kernel.Options{})
	if err := k.Register(diagnosticMetricPlugin{id: "memory.tiered", counters: map[string]int64{
		"summarize_failures": 2, "summaries": 5, "recall_degraded": 1, "recall_misses": 3, "recall_errors": 4, "tool_recall_calls": 7,
	}}); err != nil {
		t.Fatalf("register memory metric plugin: %v", err)
	}
	if err := k.Register(diagnosticMetricPlugin{id: "drive.attention", counters: map[string]int64{
		"decisions": 9, "defer": 4, "budget_deferred": 2, "cooldown_deferred": 1, "shadow_divergence": 3,
	}}); err != nil {
		t.Fatalf("register attention metric plugin: %v", err)
	}
	view := &adminView{kernel: k, store: st}
	metrics := view.Metrics()
	for key, want := range map[string]int64{
		"memory_summary_failures_total": 2, "memory_summary_success_total": 5,
		"memory_recall_degraded_total": 1, "memory_recall_zero_total": 3,
		"memory_recall_errors_total": 4, "attention_defer_total": 4,
		"attention_budget_reject_total": 2, "attention_cooldown_reject_total": 1,
		"attention_shadow_divergence_total": 3, "cognitive_forgets_total": 1,
		"cognitive_audits_total": 1,
	} {
		if metrics[key] != want {
			t.Fatalf("metric %s = %d, want %d (all=%+v)", key, metrics[key], want, metrics)
		}
	}

	snapshot, err := view.DiagnosticSnapshot(context.Background(), sdk.DiagnosticRequest{ConversationID: "qq:group:diag"})
	if err != nil {
		t.Fatalf("DiagnosticSnapshot: %v", err)
	}
	if snapshot.ScopeRef == "qq:group:diag" || snapshot.ScopeRef == "" || snapshot.LatestTrace != nil {
		t.Fatalf("unexpected snapshot trace/scope: %+v", snapshot)
	}
	if len(snapshot.Audits) != 1 || snapshot.Audits[0].Scope == "qq:group:diag" || snapshot.Audits[0].ActorRef == "admin-full" {
		t.Fatalf("snapshot audits were not sanitized: %+v", snapshot.Audits)
	}
	if len(snapshot.Omitted) == 0 || !containsString(snapshot.Missing, "trace") || !containsString(snapshot.Missing, "working_set") {
		t.Fatalf("snapshot omission/missing markers = omitted=%v missing=%v", snapshot.Omitted, snapshot.Missing)
	}
	truncatedSnapshot, err := view.DiagnosticSnapshot(context.Background(), sdk.DiagnosticRequest{
		ConversationID: "qq:group:diag", AuditLimit: 999,
	})
	if err != nil || !truncatedSnapshot.AuditsTruncated || !truncatedSnapshot.Truncated || len(truncatedSnapshot.Audits) != 1 {
		t.Fatalf("audit limit truncation markers = snapshot=%+v err=%v", truncatedSnapshot, err)
	}
}

func storeConfigForDiagnosticTest(t *testing.T) config.StoreConfig {
	t.Helper()
	cfg := config.Default().Store
	cfg.DSN = t.TempDir() + "/diagnostic.db"
	return cfg
}

func containsString(values []string, target string) bool {
	for _, value := range values {
		if value == target {
			return true
		}
	}
	return false
}

func TestSanitizeDiagnosticAuditHashesRecordIDsAndKeepsActorRefCorrelation(t *testing.T) {
	var truncated bool
	const actorRef = "0123456789ab"
	audit := sdk.CognitiveAudit{
		ID: 9, Domain: "memory", Action: "correct", Scope: "qq:user:987654321",
		TargetID: "qq:user:111111111", RelatedID: "qq:user:222222222", SupersedesID: "qq:user:111111111",
		BeforeStatus: "active", AfterStatus: "active", SourceEventID: "qq:user:333333333",
		ActorRef: actorRef, Reason: "用户原文：这是私密正文 token=secret",
	}
	got := sanitizeDiagnosticAudit(audit, &truncated)
	if got.Scope == audit.Scope || got.TargetID == audit.TargetID || got.RelatedID == audit.RelatedID ||
		got.SupersedesID == audit.SupersedesID || got.SourceEventID == audit.SourceEventID ||
		got.TargetID == "" || got.RelatedID == "" || got.SupersedesID == "" {
		t.Fatalf("audit identifiers were not hashed: %+v", got)
	}
	if got.ActorRef != actorRef {
		t.Fatalf("audit ActorRef should keep the stored 12-hex correlation hash: %q", got.ActorRef)
	}
	numeric := sanitizeDiagnosticAudit(sdk.CognitiveAudit{ActorRef: "123456789012"}, &truncated)
	if numeric.ActorRef == "123456789012" || len(numeric.ActorRef) != 12 {
		t.Fatalf("numeric 12-digit raw actor ID must be rehashed: %+v", numeric)
	}
	if got.Reason != "" || !truncated {
		t.Fatalf("free-text audit reason must be omitted with truncation marker: %+v truncated=%v", got, truncated)
	}
	encoded, _ := json.Marshal(got)
	for _, canary := range []string{"qq:user:", "987654321", "私密正文", "token=secret"} {
		if strings.Contains(string(encoded), canary) {
			t.Fatalf("sanitized audit JSON leaked %q: %s", canary, encoded)
		}
	}
}

type diagnosticSummaryProvider struct {
	workingCalls  int
	readOnlyCalls int
	summaryCalls  int
	summary       *sdk.SummaryHealth
}

func (p *diagnosticSummaryProvider) WorkingSet(ctx context.Context, convID sdk.ConversationID) (sdk.WorkingSet, error) {
	p.workingCalls++
	return sdk.WorkingSet{ConversationID: convID, SummaryHealth: p.summary}, nil
}

func (p *diagnosticSummaryProvider) SummaryHealth(ctx context.Context, convID sdk.ConversationID) (*sdk.SummaryHealth, error) {
	p.summaryCalls++
	return p.summary, nil
}

func (p *diagnosticSummaryProvider) WorkingSetReadOnly(ctx context.Context, convID sdk.ConversationID) (sdk.WorkingSet, error) {
	p.readOnlyCalls++
	return sdk.WorkingSet{ConversationID: convID, SummaryHealth: p.summary}, nil
}

func TestDiagnosticSnapshotUsesReadOnlySummaryHealthWithoutTriggeringWorkingSet(t *testing.T) {
	provider := &diagnosticSummaryProvider{summary: &sdk.SummaryHealth{
		SchemaVersion: 1, SummaryUpTo: 12, PendingMessages: 3, ConsecutiveFailures: 1,
		LastFailureCode: "llm_error", LastFailureReason: "raw provider body should be omitted",
	}}
	view := &adminView{working: provider}
	snapshot, err := view.DiagnosticSnapshot(context.Background(), sdk.DiagnosticRequest{ConversationID: "qq:group:readonly-summary"})
	if err != nil {
		t.Fatalf("DiagnosticSnapshot: %v", err)
	}
	if provider.summaryCalls != 1 || provider.workingCalls != 0 {
		t.Fatalf("snapshot must use read-only SummaryHealth only: summary=%d working=%d", provider.summaryCalls, provider.workingCalls)
	}
	if snapshot.Summary == nil || snapshot.Summary.SummaryUpTo != 12 || snapshot.Summary.LastFailureCode != "llm_error" ||
		snapshot.Summary.LastFailureReason != "" || !snapshot.Truncated {
		t.Fatalf("unexpected sanitized summary health: %+v truncated=%v", snapshot.Summary, snapshot.Truncated)
	}
}

func TestAdminViewWorkingSetUsesReadOnlyProvider(t *testing.T) {
	cfg := storeConfigForDiagnosticTest(t)
	st, err := store.Open(cfg)
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	defer st.Close()
	provider := &diagnosticSummaryProvider{summary: &sdk.SummaryHealth{SchemaVersion: 1}}
	view := &adminView{store: st, working: provider}
	ws, err := view.WorkingSet(context.Background(), "qq:group:working-readonly")
	if err != nil || ws.ConversationID != "qq:group:working-readonly" {
		t.Fatalf("WorkingSet = %+v err=%v", ws, err)
	}
	if provider.readOnlyCalls != 1 || provider.workingCalls != 0 {
		t.Fatalf("admin view must use read-only working set: readOnly=%d working=%d", provider.readOnlyCalls, provider.workingCalls)
	}
}
