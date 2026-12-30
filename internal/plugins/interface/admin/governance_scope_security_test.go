package admin_test

import (
	"context"
	"testing"

	"icarosu/internal/plugins/interface/admin"
	"icarosu/internal/sdk"
)

func TestAdminGovernanceRejectsScopeOverrideWithoutExplicitAdminCrossScope(t *testing.T) {
	v := newGovernanceView()
	p := admin.New(v, nil).(*admin.Plugin)
	tool := toolsByName(t, p)["memory_correct"]
	call := sdk.ToolCall{
		Conversation: sdk.Conversation{ID: "conv-a"},
		Actor:        sdk.Actor{ID: "operator"},
		Arguments:    []byte(`{"target_id":"mem-1","scope":"scope-b","content":"fixed","dry_run":true}`),
	}
	if _, err := tool.Execute(context.Background(), call); err == nil {
		t.Fatal("explicit scope override without cross_scope must be rejected")
	}
	if v.memoryCorrectCalls != 0 {
		t.Fatalf("rejected scope override reached governance view: calls=%d", v.memoryCorrectCalls)
	}
	call.Arguments = []byte(`{"target_id":"mem-1","scope":"scope-b","content":"fixed","cross_scope":true,"dry_run":true}`)
	if _, err := tool.Execute(context.Background(), call); err == nil {
		t.Fatal("cross_scope by non-admin must be rejected")
	}
	if v.memoryCorrectCalls != 0 {
		t.Fatalf("non-admin cross-scope request reached governance view: calls=%d", v.memoryCorrectCalls)
	}
	call.Actor.IsAdmin = true
	if _, err := tool.Execute(context.Background(), call); err != nil {
		t.Fatalf("admin explicit cross-scope dry_run should be allowed: %v", err)
	}
	if v.memoryCorrectCalls != 1 || v.lastMemoryCorrect.Scope != "scope-b" || !v.lastMemoryCorrect.CrossScope {
		t.Fatalf("admin cross-scope request mismatch: calls=%d req=%+v", v.memoryCorrectCalls, v.lastMemoryCorrect)
	}
}
