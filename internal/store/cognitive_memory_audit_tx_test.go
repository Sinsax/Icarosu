package store

import (
	"testing"

	"icarosu/internal/sdk"
)

func TestSaveMemoryItemAuditedRollsBackWhenAuditInsertFails(t *testing.T) {
	st, _ := openGovernanceStore(t)
	scope := "qq:group:memory-save-audit-rollback"
	if _, err := st.db.Exec(`CREATE TRIGGER fail_memory_save_audit BEFORE INSERT ON cognitive_governance_audits
		BEGIN SELECT RAISE(ABORT, 'forced memory save audit failure'); END`); err != nil {
		t.Fatalf("create audit failure trigger: %v", err)
	}
	_, _, err := st.SaveMemoryItemAudited(MemoryItemRecord{
		Scope: scope, Kind: MemoryKindFact, Content: "审计失败不应留下记忆", Status: MemoryStatusActive,
	}, sdk.CognitiveAuditOptions{Action: "save", Scope: scope, ActorID: "save-rollback-actor", Reason: "memory_save"})
	if err == nil {
		t.Fatal("expected forced audit failure")
	}
	if got := governanceCount(t, st, `SELECT COUNT(*) FROM memory_items WHERE scope = ?`, scope); got != 0 {
		t.Fatalf("audit failure left %d memory rows committed", got)
	}
	if got := governanceAuditCount(t, st); got != 0 {
		t.Fatalf("unexpected audit rows after failed save: %d", got)
	}
}
