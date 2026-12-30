package tiered_test

import (
	"context"
	"strings"
	"testing"
	"time"

	"icarosu/internal/plugins/memory/tiered"
	"icarosu/internal/sdk"
	"icarosu/internal/sdk/testkit"
	"icarosu/internal/store"
)

func TestMemorySaveProducesSanitizedGovernanceAudit(t *testing.T) {
	st, _ := openPhase8Store(t)
	base := time.Date(2026, 10, 1, 8, 0, 0, 0, time.UTC)
	p := tiered.NewWithClock(st, testConfig(), nil, testkit.NewFakeClock(base), nil)
	save := toolByName(t, p, "memory_save")
	conv := sdk.Conversation{ID: "qq:group:phase9-save-audit", Kind: "group"}
	if _, err := st.AppendConversationMessage(store.ConversationMessageRecord{
		ConversationID: string(conv.ID), EventID: "phase9-save-evt", ActorID: "full-user-actor-id",
		ActorName: "tester", Role: "user", Content: "请记住部署在周五", CreatedAt: base,
	}); err != nil {
		t.Fatalf("append conversation message: %v", err)
	}
	call := sdk.ToolCall{
		EventID: "phase9-save-evt", Conversation: conv,
		Actor: sdk.Actor{ID: "full-user-actor-id"},
		Arguments: phase8JSONArgs(t, map[string]any{
			"content": "部署窗口是周五", "kind": "fact", "tags": []string{"deploy"},
		}),
	}
	res, err := save.Execute(context.Background(), call)
	if err != nil || !strings.HasPrefix(res.Text, "已保存记忆 ") {
		t.Fatalf("memory_save: res=%q err=%v", res.Text, err)
	}
	id := strings.TrimSpace(strings.TrimPrefix(res.Text, "已保存记忆 "))
	audits, err := st.ListCognitiveAudits(sdk.CognitiveAuditFilter{Domain: "memory", TargetID: id, Limit: 10})
	if err != nil || len(audits) != 1 {
		t.Fatalf("memory save audits=%+v err=%v", audits, err)
	}
	audit := audits[0]
	if audit.Action != "save" || audit.Scope != string(conv.ID) || audit.SourceEventID != "phase9-save-evt" ||
		audit.SourceMessageSeq != 1 || audit.AfterStatus != store.MemoryStatusActive ||
		audit.ActorRef == "full-user-actor-id" || len(audit.ActorRef) != 12 || audit.Reason != "memory_save" {
		t.Fatalf("memory save audit mismatch: %+v", audit)
	}

	// 重复保存同一内容应保留既有 ID 并留下 no-op 审计，而不是覆盖或重复插入。
	res, err = save.Execute(context.Background(), call)
	if err != nil || strings.TrimSpace(strings.TrimPrefix(res.Text, "已保存记忆 ")) != id {
		t.Fatalf("duplicate memory_save: res=%q err=%v", res.Text, err)
	}
	audits, err = st.ListCognitiveAudits(sdk.CognitiveAuditFilter{Domain: "memory", TargetID: id, Limit: 10})
	if err != nil || len(audits) != 2 {
		t.Fatalf("duplicate save audits=%+v err=%v", audits, err)
	}
}

func TestMemorySaveProtectedDuplicateReturnsErrorWithoutAudit(t *testing.T) {
	st, _ := openPhase8Store(t)
	p := tiered.NewWithClock(st, testConfig(), nil, testkit.NewFakeClock(time.Now()), nil)
	save := toolByName(t, p, "memory_save")
	conv := sdk.Conversation{ID: "qq:group:phase9-save-protected", Kind: "group"}
	if _, err := st.SaveMemoryItem(store.MemoryItemRecord{
		Scope: string(conv.ID), Kind: store.MemoryKindFact, Content: "受保护的归档事实",
		Status: store.MemoryStatusArchived,
	}); err != nil {
		t.Fatalf("save protected fixture: %v", err)
	}
	_, err := save.Execute(context.Background(), sdk.ToolCall{
		Conversation: conv,
		Arguments:    phase8JSONArgs(t, map[string]any{"content": "受保护的归档事实", "kind": "fact"}),
	})
	if err == nil {
		t.Fatal("memory_save must not overwrite a protected archived row")
	}
	audits, err := st.ListCognitiveAudits(sdk.CognitiveAuditFilter{Domain: "memory", Scope: string(conv.ID), Limit: 10})
	if err != nil || len(audits) != 0 {
		t.Fatalf("rejected protected memory_save wrote audits: %+v err=%v", audits, err)
	}
}

func TestMemorySaveGlobalScopeRequiresAdministrator(t *testing.T) {
	st, _ := openPhase8Store(t)
	p := tiered.NewWithClock(st, testConfig(), nil, testkit.NewFakeClock(time.Now()), nil)
	save := toolByName(t, p, "memory_save")
	conv := sdk.Conversation{ID: "qq:group:phase9-global-reject", Kind: "group"}
	if _, err := save.Execute(context.Background(), sdk.ToolCall{
		Conversation: conv, Actor: sdk.Actor{ID: "plain-user"},
		Arguments: phase8JSONArgs(t, map[string]any{"content": "普通用户不应写入全局记忆", "scope": "global"}),
	}); err == nil {
		t.Fatal("non-admin memory_save to global must be rejected")
	}
	audits, err := st.ListCognitiveAudits(sdk.CognitiveAuditFilter{Domain: "memory", Scope: "global", Limit: 10})
	if err != nil || len(audits) != 0 {
		t.Fatalf("rejected global memory_save wrote audits: %+v err=%v", audits, err)
	}
}
