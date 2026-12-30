package runtime

import (
	"context"
	"encoding/json"
	"path/filepath"
	"testing"

	"icarosu/internal/config"
	"icarosu/internal/sdk"
	"icarosu/internal/store"
)

func TestAdminViewMemoryAndLearningGovernanceIntegration(t *testing.T) {
	cfg := config.Default()
	cfg.Store.DSN = filepath.Join(t.TempDir(), "governance.db")
	st, err := store.Open(cfg.Store)
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	defer st.Close()
	view := &adminView{store: st}
	ctx := context.Background()

	oldMemoryID, err := st.SaveMemoryItem(store.MemoryItemRecord{
		Scope: "scope:a", Kind: "fact", Content: "部署窗口是周一", Tags: []string{"deploy"},
		Source: "chat", Confidence: 0.8, Strength: 1.0, SourceEventID: "evt-memory", SourceMessageSeq: 3,
	})
	if err != nil {
		t.Fatalf("SaveMemoryItem: %v", err)
	}

	preview, err := view.CorrectMemory(ctx, sdk.MemoryGovernanceRequest{
		Scope: "scope:a", TargetID: oldMemoryID, Content: "部署窗口是周五", DryRun: true,
	})
	if err != nil || !preview.DryRun || preview.Applied || preview.AuditID != 0 || preview.SupersedesID != oldMemoryID {
		t.Fatalf("memory dry-run preview = %+v err=%v", preview, err)
	}
	if _, err := view.CorrectMemory(ctx, sdk.MemoryGovernanceRequest{
		Scope: "scope:a", TargetID: oldMemoryID, Content: "部署窗口是周五",
	}); err == nil {
		t.Fatal("non-dry-run memory correction without confirm must fail")
	}

	corrected, err := view.CorrectMemory(ctx, sdk.MemoryGovernanceRequest{
		Scope: "scope:a", TargetID: oldMemoryID, Content: "部署窗口是周五", Reason: "corrected from source",
		ActorID: "actor-full-memory-id", ActorIsAdmin: true, Confirm: true,
	})
	if err != nil || !corrected.Applied || corrected.RelatedID == "" || corrected.AuditID == 0 || corrected.CrossScope {
		t.Fatalf("memory correction = %+v err=%v", corrected, err)
	}
	oldMemory, err := st.GetMemoryItem(oldMemoryID)
	if err != nil || oldMemory.Status != store.MemoryStatusSuperseded {
		t.Fatalf("old memory should be superseded: %+v err=%v", oldMemory, err)
	}
	newMemory, err := st.GetMemoryItem(corrected.RelatedID)
	if err != nil || newMemory.Status != store.MemoryStatusActive || newMemory.SupersedesID != oldMemoryID || newMemory.SourceEventID != "evt-memory" || newMemory.SourceMessageSeq != 3 {
		t.Fatalf("new memory mismatch: %+v err=%v", newMemory, err)
	}

	recalled, err := view.RecallMemoriesFiltered(ctx, sdk.MemoryRecallFilter{Scope: "scope:a", Query: "部署", Status: store.MemoryStatusActive, Limit: 10})
	if err != nil || len(recalled) != 1 || recalled[0].ID != corrected.RelatedID || recalled[0].SupersedesID != oldMemoryID {
		t.Fatalf("governed memory recall = %+v err=%v", recalled, err)
	}

	if _, err := view.ForgetMemory(ctx, sdk.MemoryTargetRequest{
		Scope: "scope:a", TargetID: corrected.RelatedID, ActorID: "admin-1", ActorIsAdmin: true, Confirm: true, Reason: "forget token=super-secret",
	}); err != nil {
		t.Fatalf("ForgetMemory: %v", err)
	}
	active, err := view.RecallMemoriesFiltered(ctx, sdk.MemoryRecallFilter{Scope: "scope:a", Query: "部署", Status: store.MemoryStatusActive, Limit: 10})
	if err != nil || len(active) != 0 {
		t.Fatalf("deleted memory leaked into active recall: %+v err=%v", active, err)
	}
	deleted, err := view.RecallMemoriesFiltered(ctx, sdk.MemoryRecallFilter{Scope: "scope:a", Query: "部署", Status: store.MemoryStatusDeleted, Limit: 10})
	if err != nil || len(deleted) != 1 || deleted[0].Status != store.MemoryStatusDeleted {
		t.Fatalf("deleted tombstone query = %+v err=%v", deleted, err)
	}

	restored, err := view.RestoreMemory(ctx, sdk.MemoryTargetRequest{
		Scope: "scope:a", TargetID: oldMemoryID, ActorID: "admin-1", ActorIsAdmin: true, Confirm: true,
	})
	if err != nil || !restored.Applied || restored.AfterStatus != store.MemoryStatusActive {
		t.Fatalf("RestoreMemory = %+v err=%v", restored, err)
	}

	oldLearningID, err := st.SaveLearningItem(store.LearningItemRecord{
		Scope: "scope:a", Kind: "expression", Title: "old", Content: "收到", Status: store.LearningStatusActive,
		Confidence: 0.8, SourceEventID: "evt-learn", SourceMessageSeq: 4, WriteSource: "manual_teach",
	})
	if err != nil {
		t.Fatalf("SaveLearningItem: %v", err)
	}
	learningCorrection, err := view.CorrectLearning(ctx, sdk.LearningCorrectionRequest{
		Scope: "scope:a", TargetID: oldLearningID, Content: "收到啦", Status: store.LearningStatusPinned,
		Reason: "manual correction", ActorID: "admin-1", ActorIsAdmin: true, Confirm: true,
	})
	if err != nil || !learningCorrection.Applied || learningCorrection.RelatedID == "" {
		t.Fatalf("CorrectLearning = %+v err=%v", learningCorrection, err)
	}
	learned, err := view.Learning(ctx, "scope:a", "", 10)
	if err != nil || len(learned) != 2 {
		t.Fatalf("Learning review = %+v err=%v", learned, err)
	}
	var correctedItem sdk.LearningItem
	for _, item := range learned {
		if item.ID == learningCorrection.RelatedID {
			correctedItem = item
		}
	}
	if correctedItem.ID == "" || correctedItem.SupersedesID != oldLearningID || correctedItem.Status != store.LearningStatusPinned || correctedItem.SourceEventID != "evt-learn" || correctedItem.SourceMessageSeq != 4 {
		t.Fatalf("governed learning item metadata missing: %+v", correctedItem)
	}

	audits, err := view.ListCognitiveAudits(ctx, sdk.CognitiveAuditFilter{Limit: 50})
	if err != nil || len(audits) < 4 {
		t.Fatalf("ListCognitiveAudits = %+v err=%v", audits, err)
	}
	for _, audit := range audits {
		if audit.ActorRef == "admin-1" || audit.ActorRef == "actor-full-memory-id" {
			t.Fatalf("full actor id leaked into audit: %+v", audit)
		}
		if audit.Reason == "forget token=super-secret" {
			t.Fatalf("credential leaked into audit: %+v", audit)
		}
	}
	memoryAudits, err := view.ListCognitiveAudits(ctx, sdk.CognitiveAuditFilter{Domain: "memory", TargetID: oldMemoryID, Limit: 20})
	if err != nil || len(memoryAudits) == 0 {
		t.Fatalf("targeted audit query = %+v err=%v", memoryAudits, err)
	}
	_, _ = json.Marshal(audits)
}

func TestAdminViewCrossScopeGovernanceRequiresAdmin(t *testing.T) {
	cfg := config.Default()
	cfg.Store.DSN = filepath.Join(t.TempDir(), "cross-scope.db")
	st, err := store.Open(cfg.Store)
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	defer st.Close()
	view := &adminView{store: st}
	id, err := st.SaveMemoryItem(store.MemoryItemRecord{Scope: "scope:target", Kind: "fact", Content: "alpha", Status: store.MemoryStatusActive})
	if err != nil {
		t.Fatalf("SaveMemoryItem: %v", err)
	}
	ctx := context.Background()
	if _, err := view.ForgetMemory(ctx, sdk.MemoryTargetRequest{
		Scope: "scope:caller", TargetID: id, ActorID: "operator", ActorIsAdmin: false, CrossScope: true, Confirm: true,
	}); err == nil {
		t.Fatal("cross-scope write by non-admin must fail")
	}
	if _, err := view.ForgetMemory(ctx, sdk.MemoryTargetRequest{
		Scope: "scope:caller", TargetID: id, ActorID: "admin", ActorIsAdmin: true, CrossScope: true, Confirm: true,
	}); err != nil {
		t.Fatalf("cross-scope write by admin: %v", err)
	}
	audits, err := st.ListCognitiveAudits(sdk.CognitiveAuditFilter{Domain: "memory", TargetID: id, Limit: 10})
	if err != nil || len(audits) != 1 || !audits[0].CrossScope || audits[0].Scope != "scope:target" {
		t.Fatalf("cross-scope audit = %+v err=%v", audits, err)
	}
}
