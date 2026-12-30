package tiered_test

import (
	"context"
	"testing"
	"time"

	"icarosu/internal/plugins/memory/tiered"
	"icarosu/internal/sdk"
	"icarosu/internal/store"
)

func TestSummaryHealthViewDoesNotTriggerSummaryOrPersistState(t *testing.T) {
	st := openTestStore(t)
	cfg := tiered.DefaultConfig()
	for kind, prof := range cfg.Profiles {
		prof.RecentMax = 1
		prof.RecentTokens = 50
		prof.CompressAfterMessages = 1
		prof.CompressAfterTokens = 1
		prof.PendingMax = 10
		cfg.Profiles[kind] = prof
	}
	llm := &scriptedLLM{replies: []string{structuredSummaryReply("never-called")}}
	p := tiered.NewWithClock(st, cfg, llm, nil, nil)

	conv := sdk.ConversationID("qq:group:phase10-readonly-health")
	base := time.Date(2026, 10, 4, 9, 0, 0, 0, time.UTC)
	for i, text := range []string{"第一条待摘要消息", "第二条待摘要消息"} {
		if _, err := st.AppendConversationMessage(store.ConversationMessageRecord{
			ConversationID: string(conv), EventID: "evt-readonly-" + string(rune('a'+i)), ActorID: "actor",
			ActorName: "tester", Role: "user", Content: text, CreatedAt: base.Add(time.Duration(i) * time.Minute),
		}); err != nil {
			t.Fatalf("append message %d: %v", i, err)
		}
	}
	health, err := p.(sdk.SummaryHealthView).SummaryHealth(context.Background(), conv)
	if err != nil || health == nil {
		t.Fatalf("SummaryHealth = %+v err=%v", health, err)
	}
	if health.PendingMessages != 1 {
		t.Fatalf("pending messages = %d, want 1 (read-only load)", health.PendingMessages)
	}
	if llm.Calls() != 0 {
		t.Fatalf("SummaryHealth triggered %d summary LLM calls", llm.Calls())
	}
	report := p.(sdk.Reporter).Report(context.Background())
	if report.Counters["summarize_attempts"] != 0 {
		t.Fatalf("SummaryHealth triggered summarize attempts: %+v", report.Counters)
	}
	state, err := st.GetConversationState(string(conv))
	if err != nil || state.ConversationID != "" {
		t.Fatalf("SummaryHealth persisted conversation state: %+v err=%v", state, err)
	}
	if err := p.(sdk.Stopper).Stop(context.Background()); err != nil {
		t.Fatalf("Stop: %v", err)
	}
}

func TestWorkingSetReadOnlyDoesNotTriggerSummaryOrPersistState(t *testing.T) {
	st := openTestStore(t)
	cfg := tiered.DefaultConfig()
	for kind, prof := range cfg.Profiles {
		prof.RecentMax = 1
		prof.RecentTokens = 50
		prof.CompressAfterMessages = 1
		prof.CompressAfterTokens = 1
		prof.PendingMax = 10
		cfg.Profiles[kind] = prof
	}
	llm := &scriptedLLM{replies: []string{structuredSummaryReply("never-called")}}
	p := tiered.NewWithClock(st, cfg, llm, nil, nil)
	conv := sdk.ConversationID("qq:group:phase11-working-readonly")
	base := time.Date(2026, 10, 4, 11, 0, 0, 0, time.UTC)
	for i, text := range []string{"只读工作区第一条消息", "只读工作区第二条消息"} {
		if _, err := st.AppendConversationMessage(store.ConversationMessageRecord{
			ConversationID: string(conv), EventID: "evt-working-readonly-" + string(rune('a'+i)),
			ActorID: "actor", ActorName: "tester", Role: "user", Content: text, CreatedAt: base.Add(time.Duration(i) * time.Minute),
		}); err != nil {
			t.Fatalf("append message %d: %v", i, err)
		}
	}
	ws, err := p.(sdk.WorkingSetReadOnlyView).WorkingSetReadOnly(context.Background(), conv)
	if err != nil || ws.ConversationID != conv || len(ws.Recent) == 0 || ws.SummaryHealth == nil || ws.SummaryHealth.PendingMessages != 1 {
		t.Fatalf("WorkingSetReadOnly = %+v err=%v", ws, err)
	}
	if llm.Calls() != 0 {
		t.Fatalf("WorkingSetReadOnly triggered %d summary LLM calls", llm.Calls())
	}
	if report := p.(sdk.Reporter).Report(context.Background()); report.Counters["summarize_attempts"] != 0 {
		t.Fatalf("WorkingSetReadOnly triggered summarize attempts: %+v", report.Counters)
	}
	if state, _ := st.GetConversationState(string(conv)); state.ConversationID != "" {
		t.Fatalf("WorkingSetReadOnly persisted conversation state: %+v", state)
	}
	if err := p.(sdk.Stopper).Stop(context.Background()); err != nil {
		t.Fatalf("Stop: %v", err)
	}
}
