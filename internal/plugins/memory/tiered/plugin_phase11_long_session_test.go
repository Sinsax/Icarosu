package tiered_test

import (
	"context"
	"fmt"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"icarosu/internal/config"
	"icarosu/internal/plugins/memory/tiered"
	"icarosu/internal/sdk"
	"icarosu/internal/sdk/testkit"
	"icarosu/internal/store"
)

func TestPhase11LongSessionSummaryAndMemorySurviveRestart(t *testing.T) {
	path := filepath.Join(t.TempDir(), "phase11-long-session.db")
	cfg := config.Default().Store
	cfg.DSN = path
	st, err := store.Open(cfg)
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	tierCfg := testConfig()
	tierCfg.Profiles["group"] = tiered.Profile{
		RecentMax: 2, RecentTokens: 10000, CompressAfterMessages: 2, CompressAfterTokens: 2,
		SummaryTokens: 220, PendingMax: 20,
	}
	llm := &scriptedLLM{replies: []string{structuredSummaryReply("长会话重启恢复", "用户偏好稳定记忆")}}
	p := tiered.NewWithClock(st, tierCfg, llm, testkit.NewFakeClock(time.Date(2026, 10, 7, 9, 0, 0, 0, time.UTC)), nil)
	conv := sdk.Conversation{ID: "qq:group:phase11-long-session", Kind: "group"}
	memoryID, err := st.SaveMemoryItem(store.MemoryItemRecord{
		Scope: string(conv.ID), Kind: store.MemoryKindFact, Content: "重启后仍应召回长期记忆",
		Tags: []string{"restart"}, Source: "explicit", Confidence: 0.9, Strength: 1, Status: store.MemoryStatusActive,
	})
	if err != nil {
		t.Fatalf("save long-term memory: %v", err)
	}
	for i := 0; i < 12; i++ {
		observeText(p, conv, fmt.Sprintf("phase11-long-%d", i), "actor-long", "长会话用户",
			fmt.Sprintf("长会话第 %d 条消息：部署窗口与稳定性检查，用于摘要水位和重启恢复。", i))
	}
	waitForReport(t, p, func(report sdk.ModuleReport) bool {
		return reportInt64(report, "summaries") >= 1 && reportInt64(report, "summary_attempts") >= 1
	})
	if err := p.(sdk.Stopper).Stop(context.Background()); err != nil {
		t.Fatalf("stop first plugin: %v", err)
	}
	if err := st.Close(); err != nil {
		t.Fatalf("close first store: %v", err)
	}

	st, err = store.Open(cfg)
	if err != nil {
		t.Fatalf("reopen store: %v", err)
	}
	defer st.Close()
	state, err := st.GetConversationState(string(conv.ID))
	if err != nil || state.Summary == "" || state.SummaryUpTo == 0 {
		t.Fatalf("summary state did not survive restart: %+v err=%v", state, err)
	}
	if err := st.RebuildMemoryItemFTS(); err != nil {
		t.Fatalf("rebuild FTS after restart: %v", err)
	}
	restarted := tiered.NewWithClock(st, tierCfg, nil, testkit.NewFakeClock(time.Date(2026, 10, 7, 10, 0, 0, 0, time.UTC)), nil)
	health, err := restarted.(sdk.SummaryHealthView).SummaryHealth(context.Background(), conv.ID)
	if err != nil || health == nil || health.SummaryUpTo != state.SummaryUpTo || health.SchemaVersion != 1 {
		t.Fatalf("restarted SummaryHealth = %+v err=%v want up_to=%d", health, err, state.SummaryUpTo)
	}
	recall := toolByName(t, restarted, "memory_recall")
	res, err := recall.Execute(context.Background(), sdk.ToolCall{
		Conversation: conv, Actor: sdk.Actor{ID: "admin-after-restart"},
		Arguments: []byte(`{"query":"重启后"}`),
	})
	if err != nil || !strings.Contains(res.Text, "重启后仍应召回长期记忆") {
		t.Fatalf("post-restart memory recall = %q err=%v", res.Text, err)
	}
	if item, _ := st.GetMemoryItem(memoryID); item.ID != memoryID || item.Status != store.MemoryStatusActive {
		t.Fatalf("post-restart memory mutated: %+v", item)
	}
}
