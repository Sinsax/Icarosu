package store

import (
	"testing"

	"icarosu/internal/sdk"
)

func TestLearningRestoreIsConfirmedAdminRecoveryAndGuardsSupersedeChain(t *testing.T) {
	st, _ := openGovernanceStore(t)
	scope := "qq:group:learning-restore"
	const actor = "learning-restore-admin"
	firstID := saveGovernanceLearning(t, st, LearningItemRecord{
		Scope: scope, Kind: LearningKindExpression, Title: "第一版", Content: "第一版表达",
		Status: LearningStatusActive, Confidence: 0.8,
	})
	correction, err := st.CorrectLearning(sdk.LearningCorrectionRequest{
		Scope: scope, TargetID: firstID, Content: "第二版表达", Status: LearningStatusActive,
		ActorID: actor, ActorIsAdmin: true, Confirm: true,
	})
	if err != nil {
		t.Fatalf("correct learning setup: %v", err)
	}
	if _, err := st.SetLearningStatusAudited(correction.RelatedID, LearningStatusDeleted, sdk.CognitiveAuditOptions{
		Action: "review", Scope: scope, ActorID: actor, ActorIsAdmin: true, Confirm: true,
	}); err != nil {
		t.Fatalf("soft-delete successor: %v", err)
	}

	if _, err := st.SetLearningStatusAudited(firstID, LearningStatusActive, sdk.CognitiveAuditOptions{
		Action: "restore", Scope: scope, ActorID: actor, ActorIsAdmin: false, Confirm: true,
	}); err == nil {
		t.Fatal("restoring protected learning item without administrator must fail")
	}
	if _, err := st.SetLearningStatusAudited(firstID, LearningStatusActive, sdk.CognitiveAuditOptions{
		Action: "restore", Scope: scope, ActorID: actor, ActorIsAdmin: true, Confirm: false,
	}); err == nil {
		t.Fatal("restoring protected learning item without confirm must fail")
	}
	restored, err := st.SetLearningStatusAudited(firstID, LearningStatusActive, sdk.CognitiveAuditOptions{
		Action: "restore", Scope: scope, ActorID: actor, ActorIsAdmin: true, Confirm: true, Reason: "restore old version",
	})
	if err != nil || !restored.Applied || restored.AfterStatus != LearningStatusActive {
		t.Fatalf("restore old learning item = %+v err=%v", restored, err)
	}

	// 后继仍为 deleted，但祖先已恢复 active；再次恢复后继会形成双活，必须拒绝。
	if _, err := st.SetLearningStatusAudited(correction.RelatedID, LearningStatusActive, sdk.CognitiveAuditOptions{
		Action: "restore", Scope: scope, ActorID: actor, ActorIsAdmin: true, Confirm: true,
	}); err == nil {
		t.Fatal("restoring learning successor with active ancestor must fail")
	}
	activeCount := governanceCount(t, st, `SELECT COUNT(*) FROM learning_items WHERE scope = ? AND status = ?`, scope, LearningStatusActive)
	if activeCount != 1 {
		t.Fatalf("active learning chain rows = %d, want 1", activeCount)
	}
}
