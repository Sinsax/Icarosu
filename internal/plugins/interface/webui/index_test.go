package webui

import (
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
		"new URLSearchParams",
		"emotionResult",
		"workingResult",
		"learningResult",
		"WorkingSummaryTokens",
		"WorkingRecentTokens",
		"EmotionBefore",
		"EmotionAfter",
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

	if !strings.Contains(indexHTML, "card.trustedHTML ? card.value : esc(card.value)") {
		t.Error("overview values must be escaped unless explicitly marked trusted")
	}
	if !strings.Contains(indexHTML, "val.textContent = traceValue(value)") {
		t.Error("structured trace values must be assigned via textContent")
	}
	for _, fragment := range []string{
		"val.className = 'v'",
		"summary.textContent =",
		"$('emotionResult').textContent",
		"$('workingResult').textContent",
		"$('learningResult').textContent",
	} {
		if !strings.Contains(indexHTML, fragment) {
			t.Errorf("embedded index missing textContent safety pattern %q", fragment)
		}
	}
}
