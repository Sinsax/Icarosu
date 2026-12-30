package webui

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestEmbeddedIndexDebugSurfaceAndEscaping(t *testing.T) {
	required := []string{
		"function esc(",
		"async function api(",
		"function renderOverview(",
		"function renderAdapters(",
		"function renderTraces(",
		"function appendTraceItem(",
		"/api/emotion",
		"/api/memory/working",
		"/api/learning",
		"/api/cognition/audits",
		"/api/cognition/diagnostics",
		"new URLSearchParams",
		"emotionResult",
		"workingResult",
		"learningResult",
		"auditResult",
		"auditDomain",
		"auditScope",
		"auditTargetID",
		"auditCrossScope",
		"auditLimit",
		"auditLoad",
		"loadCognitiveAudits",
		"$('auditLoad').onclick = () => loadCognitiveAudits();",
		"q.set('target_id', targetID)",
		"q.set('cross_scope', $('auditCrossScope').value)",
		"showJSONResult('auditResult'",
		"diagnosticAuditLimit",
		"diagnosticLoad",
		"diagnosticResult",
		"导出脱敏诊断快照",
		"脱敏诊断快照默认不含聊天正文、完整 ID 与密钥",
		"loadDiagnosticSnapshot",
		"$('diagnosticLoad').onclick = () => loadDiagnosticSnapshot();",
		"q.set('audit_limit', auditLimit)",
		"showJSONResult('diagnosticResult'",
		"option value=\"superseded\"",
		"option value=\"deleted\"",
		"WorkingSummaryTokens",
		"WorkingRecentTokens",
		"Summary.SchemaVersion",
		"Summary.SummaryUpTo",
		"Summary.LastFailureCode",
		"Summary.LastFailureReason",
		"Summary.ConsecutiveFailures",
		"Summary.LastCompressionRatio",
		"Summary.LastDurationMS",
		"Summary.PendingMessages",
		"Summary.PendingTokens",
		"Summary.Inflight",
		"Summary.RetryPending",
		"Summary.NextRetryAt",
		"EmotionBefore",
		"EmotionAfter",
		"Attention.Mode",
		"Attention.Signal",
		"Attention.Probability",
		"Attention.RandomValue",
		"Attention.RandomSampled",
		"Attention.CooldownRemainingMS",
		"Attention.ConsecutiveReplies",
		"Attention.ConsecutiveLimit",
		"Attention.WindowReplies",
		"Attention.WindowLimit",
		"Attention.BudgetResult",
		"Attention.WouldDecision",
		"Attention.WouldReason",
		"Attention.WouldAfterMS",
		"Attention.WouldMaxAttempts",
		"Attention.DeferAttempt",
		"Attention.AfterMS",
		"Attention.MaxAttempts",
		"Attention.PolicyApplied",
		"Attention.FinalDecision",
		"Attention.FinalReason",
		"MemoryRecall.QueryHash",
		"MemoryRecall.QueryRunes",
		"MemoryRecall.Kind",
		"MemoryRecall.Status",
		"MemoryRecall.Limit",
		"MemoryRecall.Degraded",
		"MemoryRecall.ZeroResult",
		"MemoryRecall.Error",
		"MemoryRecall.CandidateTruncated",
		"MemoryRecall.Candidates",
		"ToolSelection",
		"RankingReasons",
		"RecalledMemoryIDs",
		"['debug', 'info', 'warn', 'error']",
		"lv-${lv}",
		"data-act=\"start\"",
		"data-act=\"stop\"",
		"data-act=\"restart\"",
		"/config",
		"loadLogs",
		"renderPlugins",
		"JSON.stringify(traces",
		"localStorage.setItem('webui_token'",
	}
	for _, fragment := range required {
		if !strings.Contains(indexHTML, fragment) {
			t.Errorf("embedded index missing %q", fragment)
		}
	}

	forbidden := []string{
		`<div class="v">${v}</div>`,
		"<div class=\"v\">${card.value}</div>",
	}
	for _, fragment := range forbidden {
		if strings.Contains(indexHTML, fragment) {
			t.Errorf("embedded index contains unsafe fragment %q", fragment)
		}
	}
	if strings.Contains(indexHTML, "$('auditResult').innerHTML") ||
		strings.Contains(indexHTML, "document.getElementById('auditResult').innerHTML") {
		t.Error("audit results must be rendered with textContent, not innerHTML")
	}
	if strings.Contains(indexHTML, "$('diagnosticResult').innerHTML") ||
		strings.Contains(indexHTML, "document.getElementById('diagnosticResult').innerHTML") {
		t.Error("diagnostic results must be rendered with textContent, not innerHTML")
	}

	if !strings.Contains(indexHTML, "card.trustedHTML ? card.value : esc(card.value)") {
		t.Error("overview values must be escaped unless explicitly marked trusted")
	}
	if !strings.Contains(indexHTML, "val.textContent = traceValue(value)") {
		t.Error("structured trace values must be assigned via textContent")
	}
	for _, fragment := range []string{
		"val.className = 'v'",
		"summaryNode.textContent =",
		"$('emotionResult').textContent",
		"$('workingResult').textContent",
		"$('learningResult').textContent",
		"$('auditResult').textContent",
		"showJSONResult('auditResult'",
		"$('diagnosticResult').textContent",
		"showJSONResult('diagnosticResult'",
		"appendTraceItem(grid, 'Attention.Mode'",
		"appendTraceItem(grid, 'MemoryRecall.Candidates'",
	} {
		if !strings.Contains(indexHTML, fragment) {
			t.Errorf("embedded index missing textContent safety pattern %q", fragment)
		}
	}
}

func TestEmbeddedIndexJavaScriptSyntax(t *testing.T) {
	if strings.Contains(indexHTML, "const summary =") {
		t.Fatal("embedded index declares a duplicate summary variable")
	}
	for _, fragment := range []string{"summaryNode", "summaryHealth"} {
		if !strings.Contains(indexHTML, fragment) {
			t.Errorf("embedded index missing %q", fragment)
		}
	}

	start := strings.Index(indexHTML, "<script>")
	end := strings.Index(indexHTML, "</script>")
	if start < 0 || end < 0 || end <= start {
		t.Fatal("embedded index has no script block")
	}
	script := indexHTML[start+len("<script>") : end]

	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node is not installed")
	}
	path := filepath.Join(t.TempDir(), "index.js")
	if err := os.WriteFile(path, []byte(script), 0o600); err != nil {
		t.Fatalf("write embedded script: %v", err)
	}
	out, err := exec.Command(node, "--check", path).CombinedOutput()
	if err != nil {
		t.Fatalf("embedded JavaScript syntax check failed: %v\n%s", err, out)
	}
}
