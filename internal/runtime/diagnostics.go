package runtime

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"regexp"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"icarosu/internal/sdk"
)

const (
	defaultDiagnosticAuditLimit = 20
	maxDiagnosticAuditLimit     = 100
	maxDiagnosticCodeRunes      = 80
)

var (
	diagnosticKnownTokenPattern = regexp.MustCompile(`(?i)\b(?:sk|pk|gh[pousr]|github_pat|glpat|xox[baprs])[-_][A-Za-z0-9_-]{8,}\b|\bAKIA[0-9A-Z]{16}\b`)
	diagnosticHexRefPattern     = regexp.MustCompile(`^[0-9a-f]{12}$`)
	diagnosticMemoryKinds       = stringSet("fact", "preference", "episode", "profile", "expression", "jargon", "skill")
	diagnosticStatuses          = stringSet("active", "superseded", "archived", "deleted", "candidate", "pinned")
	diagnosticDecisions         = stringSet("reply", "silent", "observe", "defer")
	diagnosticModes             = stringSet("off", "shadow", "active")
	diagnosticSignals           = stringSet("private", "local", "group", "channel", "thread", "at_bot", "keyword", "agent_result", "non_message", "random", "none", "defer_cancelled")
	diagnosticBudgetResults     = stringSet("within_budget", "probability_miss", "cooldown", "consecutive_limit", "window_budget", "hard_trigger", "not_applicable", "legacy_random", "defer_cancelled")
	diagnosticReasons           = stringSet("reply", "silent", "observe", "defer", "local", "private", "group", "channel", "thread", "agent_result", "non_message", "at_bot", "keyword", "random", "random_cooldown", "proactive_streak", "proactive_window_budget", "not_addressed", "defer_cancelled", "defer_max_attempts", "defer_unavailable", "defer_without_schedule", "duplicate", "hook_error", "decider_error", "empty_turn", "output_policy", "hard_trigger", "cooldown")
	diagnosticFilterReasons     = stringSet("selected", "filtered_status", "filtered_kind", "filtered_time", "filtered_query", "filtered_rank_or_limit", "filtered_limit", "filtered_budget", "filtered_unsafe")
	diagnosticFailureCodes      = stringSet("input_budget", "empty", "invalid_json", "schema_invalid", "too_long", "timeout", "cancelled", "batch_stale", "store_error", "llm_error")
	diagnosticRecallErrors      = stringSet("store_error", "invalid_query", "invalid_filter", "invalid_scope", "invalid_time", "store_unavailable", "invalid_arguments")
	diagnosticScoreKinds        = stringSet("bm25", "term_frequency", "store_score", "none")
	diagnosticAuditDomains      = stringSet("memory", "learning")
	diagnosticAuditActions      = stringSet("correct", "forget", "restore", "teach", "review", "save", "extract")
	diagnosticSources           = stringSet("explicit", "chat", "conversation", "legacy", "migration", "test", "seed")
	diagnosticWriteSources      = stringSet("direct", "explicit", "legacy", "auto_extract", "skill_extract", "manual_teach", "governance_correct", "memory_save", "test", "seed")
)

func stringSet(values ...string) map[string]bool {
	out := make(map[string]bool, len(values))
	for _, value := range values {
		out[value] = true
	}
	return out
}

func addCognitionPluginMetrics(metrics map[string]int64, reports []sdk.ModuleReport) {
	for _, report := range reports {
		switch report.ID {
		case "memory.tiered":
			metrics["memory_summary_attempts_total"] = report.Counters["summarize_attempts"]
			metrics["memory_summary_success_total"] = report.Counters["summaries"]
			metrics["memory_summary_failures_total"] = report.Counters["summarize_failures"]
			metrics["memory_recall_calls_total"] = report.Counters["tool_recall_calls"]
			metrics["memory_recall_degraded_total"] = report.Counters["recall_degraded"]
			metrics["memory_recall_zero_total"] = report.Counters["recall_misses"]
			metrics["memory_recall_errors_total"] = report.Counters["recall_errors"]
		case "drive.attention":
			metrics["attention_decisions_total"] = report.Counters["decisions"]
			metrics["attention_defer_total"] = report.Counters["defer"]
			metrics["attention_budget_reject_total"] = report.Counters["budget_deferred"]
			metrics["attention_cooldown_reject_total"] = report.Counters["cooldown_deferred"]
			metrics["attention_shadow_divergence_total"] = report.Counters["shadow_divergence"]
		}
	}
}

// DiagnosticSnapshot 实现只读脱敏诊断包：只导出摘要/注意力/召回决策元数据与审计摘要，
// 明确剔除聊天正文、工具输出、日志正文、prompt、密钥与完整标识；诊断查询不触发摘要。
func (v *adminView) DiagnosticSnapshot(ctx context.Context, req sdk.DiagnosticRequest) (sdk.DiagnosticSnapshot, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return sdk.DiagnosticSnapshot{}, err
	}
	convID := strings.TrimSpace(string(req.ConversationID))
	if len([]rune(convID)) > 256 {
		return sdk.DiagnosticSnapshot{}, fmt.Errorf("conversation id is too long")
	}
	for _, r := range convID {
		if r == 0 || unicode.IsControl(r) {
			return sdk.DiagnosticSnapshot{}, fmt.Errorf("conversation id contains invalid control characters")
		}
	}
	snapshot := sdk.DiagnosticSnapshot{
		GeneratedAt: time.Now().UTC(),
		Metrics:     v.Metrics(),
		Omitted: []string{
			"chat_text", "message_content", "memory_content", "tool_outputs", "raw_logs",
			"prompts", "secrets", "full_user_identifiers", "tool_selection_reason_texts",
			"summary_failure_reason_text", "memory_recall_degraded_detail", "audit_reason_free_text",
		},
	}
	if convID != "" {
		snapshot.ScopeRef = diagnosticRef(convID)
	}
	if v.kernel != nil {
		snapshot.HealthStatus = string(v.kernel.Health(ctx).Status)
	}

	var latestTrace *sdk.Trace
	if v.kernel != nil {
		for _, trace := range v.kernel.RecentTraces(200) {
			if convID == "" || strings.TrimSpace(string(trace.ConversationID)) == convID {
				copyTrace := trace
				latestTrace = &copyTrace
				break
			}
		}
	}
	var workingSummary *sdk.SummaryHealth
	if convID != "" {
		view, ok := v.working.(sdk.SummaryHealthView)
		if !ok {
			snapshot.Missing = append(snapshot.Missing, "working_set")
		} else {
			health, err := view.SummaryHealth(ctx, sdk.ConversationID(convID))
			if err != nil {
				snapshot.Missing = append(snapshot.Missing, "working_set")
			} else {
				workingSummary = health
			}
		}
	}
	if latestTrace != nil {
		snapshot.LatestTrace = diagnosticTrace(*latestTrace, &snapshot.Truncated)
	} else {
		snapshot.Missing = append(snapshot.Missing, "trace", "attention", "memory_recall")
	}
	if workingSummary != nil {
		snapshot.Summary, _ = sanitizeSummaryHealth(workingSummary, &snapshot.Truncated)
	} else if snapshot.LatestTrace != nil && snapshot.LatestTrace.Summary != nil {
		snapshot.Summary = snapshot.LatestTrace.Summary
	}
	if snapshot.Summary == nil {
		snapshot.Missing = append(snapshot.Missing, "summary_health")
	}
	if snapshot.LatestTrace != nil {
		if snapshot.LatestTrace.Attention == nil {
			snapshot.Missing = append(snapshot.Missing, "attention")
		}
		if snapshot.LatestTrace.MemoryRecall == nil {
			snapshot.Missing = append(snapshot.Missing, "memory_recall")
		}
	}

	requestedLimit := req.AuditLimit
	if requestedLimit <= 0 {
		requestedLimit = defaultDiagnosticAuditLimit
	}
	limit := requestedLimit
	if limit > maxDiagnosticAuditLimit {
		limit = maxDiagnosticAuditLimit
		snapshot.AuditsTruncated = true
	}
	if v.store == nil {
		snapshot.Missing = append(snapshot.Missing, "audits")
	} else {
		audits, err := v.store.ListCognitiveAudits(sdk.CognitiveAuditFilter{Scope: convID, Limit: limit + 1})
		if err != nil {
			snapshot.Missing = append(snapshot.Missing, "audits")
		} else {
			if len(audits) > limit {
				audits = audits[:limit]
				snapshot.AuditsTruncated = true
			}
			snapshot.Audits = make([]sdk.CognitiveAudit, 0, len(audits))
			for _, audit := range audits {
				snapshot.Audits = append(snapshot.Audits, sanitizeDiagnosticAudit(audit, &snapshot.Truncated))
			}
		}
	}
	if snapshot.AuditsTruncated {
		snapshot.Truncated = true
	}
	return snapshot, nil
}

func diagnosticTrace(trace sdk.Trace, truncated *bool) *sdk.DiagnosticTrace {
	out := &sdk.DiagnosticTrace{
		TurnRef:              diagnosticRef(string(trace.TurnID)),
		ConversationRef:      diagnosticRef(string(trace.ConversationID)),
		ActorRef:             diagnosticRef(string(trace.ActorID)),
		Decision:             sdk.DecisionKind(diagnosticEnum(string(trace.Decision.Kind), diagnosticDecisions, "unknown", truncated)),
		DecisionReason:       diagnosticEnum(trace.Decision.Reason, diagnosticReasons, "redacted_reason", truncated),
		StartedAt:            trace.StartedAt,
		LatencyMS:            trace.LatencyMS,
		Tier:                 diagnosticEnum(trace.Tier, stringSet("group", "private", "local", "channel", "thread"), "other", truncated),
		WorkingSummaryTokens: trace.WorkingSummaryTokens,
		WorkingRecentTokens:  trace.WorkingRecentTokens,
		Attention:            sanitizeDiagnosticAttention(trace.Attention, truncated),
		MemoryRecall:         sanitizeDiagnosticMemoryRecall(trace.MemoryRecall, truncated),
		ToolSelection:        sanitizeDiagnosticToolSelection(trace.ToolSelection, truncated),
		ToolCount:            len(trace.Tools),
		LLMCount:             len(trace.LLM),
		ActionCount:          len(trace.Actions),
		ErrorCount:           len(trace.Errors),
	}
	for _, id := range trace.RecalledMemoryIDs {
		if ref := diagnosticRef(id); ref != "" {
			out.RecalledMemoryIDs = append(out.RecalledMemoryIDs, ref)
		}
	}
	out.Summary, _ = sanitizeSummaryHealth(trace.Summary, truncated)
	if trace.MemoryRecall != nil && trace.MemoryRecall.CandidateTruncated {
		*truncated = true
	}
	return out
}

func sanitizeSummaryHealth(in *sdk.SummaryHealth, truncated *bool) (*sdk.SummaryHealth, bool) {
	if in == nil {
		return nil, false
	}
	out := *in
	before := *truncated
	out.LastFailureCode = diagnosticEnum(out.LastFailureCode, diagnosticFailureCodes, "unknown", truncated)
	if strings.TrimSpace(out.LastFailureReason) != "" {
		// 原始原因可能来自模型/provider 错误文本；诊断快照只保留稳定 code。
		*truncated = true
	}
	out.LastFailureReason = ""
	return &out, *truncated != before
}

func sanitizeDiagnosticAttention(in *sdk.TraceAttention, truncated *bool) *sdk.TraceAttention {
	if in == nil {
		return nil
	}
	out := *in
	out.Mode = diagnosticEnum(out.Mode, diagnosticModes, "unknown", truncated)
	out.Signal = diagnosticEnum(out.Signal, diagnosticSignals, "other", truncated)
	out.BudgetResult = diagnosticEnum(out.BudgetResult, diagnosticBudgetResults, "unknown", truncated)
	out.WouldDecision = sdk.DecisionKind(diagnosticEnum(string(out.WouldDecision), diagnosticDecisions, "unknown", truncated))
	out.WouldReason = diagnosticEnum(out.WouldReason, diagnosticReasons, "redacted_reason", truncated)
	out.FinalDecision = sdk.DecisionKind(diagnosticEnum(string(out.FinalDecision), diagnosticDecisions, "unknown", truncated))
	out.FinalReason = diagnosticEnum(out.FinalReason, diagnosticReasons, "redacted_reason", truncated)
	return &out
}

func sanitizeDiagnosticMemoryRecall(in *sdk.TraceMemoryRecall, truncated *bool) *sdk.TraceMemoryRecall {
	if in == nil {
		return nil
	}
	out := *in
	if out.QueryHash != "" && !diagnosticHexRefPattern.MatchString(strings.ToLower(out.QueryHash)) {
		out.QueryHash = diagnosticRef(out.QueryHash)
	}
	out.Kind = diagnosticEnum(out.Kind, diagnosticMemoryKinds, "unknown", truncated)
	out.Status = diagnosticEnum(out.Status, diagnosticStatuses, "unknown", truncated)
	if in.Degraded {
		if strings.TrimSpace(in.DegradedReason) != "" {
			*truncated = true
		}
		out.DegradedReason = "fts_fallback"
	} else {
		out.DegradedReason = ""
	}
	out.Error = diagnosticEnum(out.Error, diagnosticRecallErrors, "unknown_error", truncated)
	out.Candidates = make([]sdk.TraceMemoryCandidate, 0, len(in.Candidates))
	for _, candidate := range in.Candidates {
		out.Candidates = append(out.Candidates, sdk.TraceMemoryCandidate{
			ID:               diagnosticRef(candidate.ID),
			Kind:             diagnosticEnum(candidate.Kind, diagnosticMemoryKinds, "unknown", truncated),
			Status:           diagnosticEnum(candidate.Status, diagnosticStatuses, "unknown", truncated),
			Source:           diagnosticSource(candidate.Source, truncated),
			SourceEventID:    diagnosticRef(candidate.SourceEventID),
			SourceMessageSeq: candidate.SourceMessageSeq,
			WriteSource:      diagnosticWriteSource(candidate.WriteSource, truncated),
			ObservedAt:       candidate.ObservedAt,
			Score:            candidate.Score,
			ScoreKind:        diagnosticEnum(candidate.ScoreKind, diagnosticScoreKinds, "unknown", truncated),
			Selected:         candidate.Selected,
			FilterReason:     diagnosticEnum(candidate.FilterReason, diagnosticFilterReasons, "unknown", truncated),
		})
	}
	return &out
}

func sanitizeDiagnosticToolSelection(in *sdk.TraceToolSelection, truncated *bool) *sdk.TraceToolSelection {
	if in == nil {
		return nil
	}
	out := *in
	out.Selector = diagnosticCodeText(out.Selector, truncated)
	out.Kept = make([]string, 0, len(in.Kept))
	for _, name := range in.Kept {
		out.Kept = append(out.Kept, diagnosticCodeText(name, truncated))
	}
	out.Dropped = make([]string, 0, len(in.Dropped))
	for _, name := range in.Dropped {
		out.Dropped = append(out.Dropped, diagnosticCodeText(name, truncated))
	}
	// Reasons/RankingReasons 是插件自由文本，默认诊断快照不导出。
	out.Reasons = nil
	out.RankingReasons = nil
	return &out
}

func sanitizeDiagnosticAudit(audit sdk.CognitiveAudit, truncated *bool) sdk.CognitiveAudit {
	out := audit
	out.Domain = diagnosticEnum(out.Domain, diagnosticAuditDomains, "other", truncated)
	out.Action = diagnosticEnum(out.Action, diagnosticAuditActions, "other", truncated)
	out.Scope = diagnosticRef(out.Scope)
	out.TargetID = diagnosticRef(out.TargetID)
	out.RelatedID = diagnosticRef(out.RelatedID)
	out.SupersedesID = diagnosticRef(out.SupersedesID)
	out.BeforeStatus = diagnosticEnum(out.BeforeStatus, diagnosticStatuses, "unknown", truncated)
	out.AfterStatus = diagnosticEnum(out.AfterStatus, diagnosticStatuses, "unknown", truncated)
	out.SourceEventID = diagnosticRef(out.SourceEventID)
	out.ActorRef = diagnosticIdentifierRef(out.ActorRef)
	if strings.TrimSpace(out.Reason) != "" {
		// Store 审计原因可能含操作者自由文本；默认诊断包只保留状态/目标关联摘要。
		*truncated = true
	}
	out.Reason = ""
	return out
}

func diagnosticRef(raw string) string {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return ""
	}
	sum := sha256.Sum256([]byte(raw))
	return hex.EncodeToString(sum[:])[:12]
}

func diagnosticIdentifierRef(raw string) string {
	raw = strings.ToLower(strings.TrimSpace(raw))
	if raw == "" {
		return ""
	}
	if diagnosticHexRefPattern.MatchString(raw) && strings.ContainsAny(raw, "abcdef") {
		return raw
	}
	return diagnosticRef(raw)
}

func diagnosticEnum(raw string, allowed map[string]bool, fallback string, truncated *bool) string {
	raw = strings.ToLower(strings.TrimSpace(raw))
	if raw == "" {
		return ""
	}
	if allowed[raw] {
		return raw
	}
	*truncated = true
	return fallback
}

func diagnosticSource(raw string, truncated *bool) string {
	return diagnosticSourceLike(raw, diagnosticSources, truncated)
}

func diagnosticWriteSource(raw string, truncated *bool) string {
	return diagnosticSourceLike(raw, diagnosticWriteSources, truncated)
}

func diagnosticSourceLike(raw string, allowed map[string]bool, truncated *bool) string {
	raw = strings.ToLower(strings.TrimSpace(raw))
	if raw == "" {
		return ""
	}
	if allowed[raw] {
		return raw
	}
	if strings.HasPrefix(raw, "migration.") {
		return "migration"
	}
	if strings.HasPrefix(raw, "legacy:") {
		return "legacy"
	}
	*truncated = true
	return "other"
}

func diagnosticCodeText(raw string, truncated *bool) string {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return ""
	}
	if diagnosticKnownTokenPattern.MatchString(raw) {
		*truncated = true
		return "redacted"
	}
	for _, r := range raw {
		if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') ||
			r == '_' || r == '-' || r == '.' {
			continue
		}
		*truncated = true
		return "redacted"
	}
	if utf8.RuneCountInString(raw) > maxDiagnosticCodeRunes {
		runes := []rune(raw)
		*truncated = true
		return string(runes[:maxDiagnosticCodeRunes])
	}
	return raw
}
