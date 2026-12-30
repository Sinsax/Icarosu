package store

import (
	"testing"
	"time"

	"icarosu/internal/sdk"
)

func TestMemoryCorrectionRejectsArchivedTargetWithActiveSupersedeDescendant(t *testing.T) {
	st, _ := openGovernanceStore(t)
	scope := "qq:group:memory-correct-chain"
	oldID, err := st.SaveMemoryItem(MemoryItemRecord{
		Scope: scope, Kind: MemoryKindFact, Content: "旧归档事实", Status: MemoryStatusArchived,
	})
	if err != nil {
		t.Fatalf("save archived old memory: %v", err)
	}
	successorID, err := st.SaveMemoryItem(MemoryItemRecord{
		Scope: scope, Kind: MemoryKindFact, Content: "活跃后继事实", Status: MemoryStatusActive,
	})
	if err != nil {
		t.Fatalf("save active successor memory: %v", err)
	}
	if _, err := st.db.Exec(`UPDATE memory_items SET supersedes_id = ? WHERE id = ?`, oldID, successorID); err != nil {
		t.Fatalf("seed raw memory supersede link: %v", err)
	}
	_, err = st.CorrectMemory(sdk.MemoryGovernanceRequest{
		Scope: scope, TargetID: oldID, Content: "第三个活跃版本", ActorID: "admin", ActorIsAdmin: true, Confirm: true,
	})
	governanceRequireErrorContains(t, err, "supersede chain", "active item")
}

func TestLearningCorrectionAndRestoreRejectPinnedOrActiveChainConflict(t *testing.T) {
	st, _ := openGovernanceStore(t)
	scope := "qq:group:learning-chain-guard"
	oldID := saveGovernanceLearning(t, st, LearningItemRecord{
		Scope: scope, Kind: LearningKindExpression, Title: "旧归档学习", Content: "旧归档学习正文",
		Status: LearningStatusArchived, Confidence: 0.7,
	})
	successorID, err := st.SaveLearningItem(LearningItemRecord{
		Scope: scope, Kind: LearningKindExpression, Title: "置顶后继学习", Content: "置顶后继学习正文",
		Status: LearningStatusPinned, Confidence: 0.9,
	})
	if err != nil {
		t.Fatalf("save pinned successor learning: %v", err)
	}
	if _, err := st.db.Exec(`UPDATE learning_items SET supersedes_id = ? WHERE id = ?`, oldID, successorID); err != nil {
		t.Fatalf("seed raw learning supersede link: %v", err)
	}
	_, err = st.CorrectLearning(sdk.LearningCorrectionRequest{
		Scope: scope, TargetID: oldID, Content: "第三个活跃学习版本", Status: LearningStatusActive,
		ActorID: "admin", ActorIsAdmin: true, Confirm: true,
	})
	governanceRequireErrorContains(t, err, "supersede chain", "active item")

	_, err = st.SetLearningStatusAudited(oldID, LearningStatusActive, sdk.CognitiveAuditOptions{
		Action: "restore", Scope: scope, ActorID: "admin", ActorIsAdmin: true, Confirm: true,
	})
	governanceRequireErrorContains(t, err, "supersede chain", "active item")

	// 即便新版本先进入 candidate，也不能与已有 pinned 分支并存；后续晋升同样会被守卫拦截。
	_, err = st.CorrectLearning(sdk.LearningCorrectionRequest{
		Scope: scope, TargetID: oldID, Content: "第三个候选学习版本", Status: LearningStatusCandidate,
		ActorID: "admin", ActorIsAdmin: true, Confirm: true,
	})
	governanceRequireErrorContains(t, err, "supersede chain", "active item")
	_, err = st.SetLearningStatusAudited(oldID, LearningStatusCandidate, sdk.CognitiveAuditOptions{
		Action: "review", Scope: scope, ActorID: "admin", ActorIsAdmin: true, Confirm: true,
	})
	governanceRequireErrorContains(t, err, "supersede chain", "active item")

	if after, _ := st.GetLearningItem(oldID); after.Status != LearningStatusArchived {
		t.Fatalf("rejected chain operations mutated target status: %+v", after)
	}
	live := governanceCount(t, st, `SELECT COUNT(*) FROM learning_items WHERE scope = ? AND status IN ('active','pinned')`, scope)
	if live != 1 {
		t.Fatalf("live learning chain rows = %d, want 1", live)
	}
}

func TestCandidatePromotionRejectsLiveSupersedeChainConflict(t *testing.T) {
	st, _ := openGovernanceStore(t)
	scope := "qq:group:learning-candidate-chain"
	at := time.Date(2026, 10, 2, 8, 0, 0, 0, time.UTC)
	oldID := saveGovernanceLearning(t, st, LearningItemRecord{
		Scope: scope, Kind: LearningKindExpression, Title: "旧版本", Content: "候选链旧版本",
		Status: LearningStatusArchived, Confidence: 0.5,
	})
	candidateID := saveGovernanceLearning(t, st, LearningItemRecord{
		Scope: scope, Kind: LearningKindExpression, Title: "候选版本", Content: "候选链候选版本",
		Status: LearningStatusCandidate, Confidence: 0.9,
	})
	pinnedID := saveGovernanceLearning(t, st, LearningItemRecord{
		Scope: scope, Kind: LearningKindExpression, Title: "置顶分支", Content: "候选链置顶分支",
		Status: LearningStatusPinned, Confidence: 0.9,
	})
	for _, child := range []string{candidateID, pinnedID} {
		if _, err := st.db.Exec(`UPDATE learning_items SET supersedes_id = ? WHERE id = ?`, oldID, child); err != nil {
			t.Fatalf("seed branch link: %v", err)
		}
	}
	_, err := st.RecordLearningFeedbackAt(candidateID, true, at, 0.5, 1)
	governanceRequireErrorContains(t, err, "supersede chain", "active item")
	candidate, _ := st.GetLearningItem(candidateID)
	if candidate.Status != LearningStatusCandidate || candidate.SuccessCount != 0 {
		t.Fatalf("conflicting candidate promotion mutated item: %+v", candidate)
	}
	live := governanceCount(t, st, `SELECT COUNT(*) FROM learning_items WHERE scope = ? AND status IN ('active','pinned')`, scope)
	if live != 1 {
		t.Fatalf("live learning rows after blocked promotion = %d, want 1", live)
	}
}

func TestOrdinaryLearningUpdateProtectsArchivedAndCannotChangeStatus(t *testing.T) {
	st, _ := openGovernanceStore(t)
	scope := "qq:group:learning-update-protection"
	archivedID := saveGovernanceLearning(t, st, LearningItemRecord{
		Scope: scope, Kind: LearningKindSkill, Title: "归档技能", Content: "归档技能正文",
		Status: LearningStatusArchived, Confidence: 0.7,
	})
	archived, _ := st.GetLearningItem(archivedID)
	originalArchivedTitle := archived.Title
	archived.Status = LearningStatusActive
	archived.Title = "尝试复活"
	if err := st.UpdateLearningItem(archived); err == nil {
		t.Fatal("UpdateLearningItem must not revive archived item")
	}
	got, _ := st.GetLearningItem(archivedID)
	if got.Status != LearningStatusArchived || got.Title != originalArchivedTitle {
		t.Fatalf("archived item mutated by rejected update: %+v", got)
	}
	pinnedID := saveGovernanceLearning(t, st, LearningItemRecord{
		Scope: scope, Kind: LearningKindJargon, Title: "置顶黑话", Content: "置顶黑话正文",
		Status: LearningStatusPinned, Confidence: 0.8,
	})
	pinned, _ := st.GetLearningItem(pinnedID)
	pinned.Status = LearningStatusArchived
	pinned.Title = "尝试普通归档"
	if err := st.UpdateLearningItem(pinned); err == nil {
		t.Fatal("UpdateLearningItem must not modify pinned item")
	}
	got, _ = st.GetLearningItem(pinnedID)
	if got.Status != LearningStatusPinned || got.Title == "尝试普通归档" {
		t.Fatalf("pinned item mutated by rejected update: %+v", got)
	}
	if err := st.SetLearningStatus(pinnedID, LearningStatusArchived); err != nil {
		t.Fatalf("explicit SetLearningStatus pinned->archived failed: %v", err)
	}
}

func TestLearningCorrectionRejectsCreatableSecondChildEvenWhenChildInactive(t *testing.T) {
	st, _ := openGovernanceStore(t)
	scope := "qq:group:learning-structural-branch"
	oldID := saveGovernanceLearning(t, st, LearningItemRecord{
		Scope: scope, Kind: LearningKindExpression, Title: "旧分支根", Content: "旧分支根正文",
		Status: LearningStatusArchived, Confidence: 0.5,
	})
	deletedChildID := saveGovernanceLearning(t, st, LearningItemRecord{
		Scope: scope, Kind: LearningKindExpression, Title: "已删除分支", Content: "已删除分支正文",
		Status: LearningStatusDeleted, Confidence: 0.5,
	})
	if _, err := st.db.Exec(`UPDATE learning_items SET supersedes_id = ? WHERE id = ?`, oldID, deletedChildID); err != nil {
		t.Fatalf("seed raw child link: %v", err)
	}
	_, err := st.CorrectLearning(sdk.LearningCorrectionRequest{
		Scope: scope, TargetID: oldID, Content: "不应形成第二分支", Status: LearningStatusCandidate,
		ActorID: "admin", ActorIsAdmin: true, Confirm: true,
	})
	governanceRequireErrorContains(t, err, "descendant")
}

func TestOrdinarySaveRejectsExplicitSupersedeLinks(t *testing.T) {
	st, _ := openGovernanceStore(t)
	scope := "qq:group:ordinary-supersede-reject"
	beforeAudits := governanceAuditCount(t, st)
	if _, err := st.SaveMemoryItem(MemoryItemRecord{
		Scope: scope, Kind: MemoryKindFact, Content: "普通记忆不应直接建链", Status: MemoryStatusActive, SupersedesID: "mem-old",
	}); err == nil {
		t.Fatal("SaveMemoryItem must reject caller-supplied supersedes_id")
	}
	if _, _, err := st.SaveMemoryItemAudited(MemoryItemRecord{
		Scope: scope, Kind: MemoryKindFact, Content: "审计记忆不应直接建链", Status: MemoryStatusActive, SupersedesID: "mem-old",
	}, sdk.CognitiveAuditOptions{Action: "save", Scope: scope, ActorID: "actor", ActorIsAdmin: true, CrossScope: true}); err == nil {
		t.Fatal("SaveMemoryItemAudited must reject caller-supplied supersedes_id")
	}
	if _, err := st.SaveLearningItem(LearningItemRecord{
		Scope: scope, Kind: LearningKindSkill, Content: "普通学习不应直接建链", Status: LearningStatusActive, SupersedesID: "learn-old",
	}); err == nil {
		t.Fatal("SaveLearningItem must reject caller-supplied supersedes_id")
	}
	if _, _, err := st.SaveLearningItemAudited(LearningItemRecord{
		Scope: scope, Kind: LearningKindSkill, Content: "审计学习不应直接建链", Status: LearningStatusActive, SupersedesID: "learn-old",
	}, sdk.CognitiveAuditOptions{Action: "teach", Scope: scope, ActorID: "actor", ActorIsAdmin: true, CrossScope: true}); err == nil {
		t.Fatal("SaveLearningItemAudited must reject caller-supplied supersedes_id")
	}
	if got := governanceAuditCount(t, st); got != beforeAudits {
		t.Fatalf("rejected ordinary supersede links wrote audits: before=%d after=%d", beforeAudits, got)
	}
}

func TestSetLearningStatusAuditedRequiresExplicitScope(t *testing.T) {
	st, _ := openGovernanceStore(t)
	scope := "qq:group:status-requires-scope"
	id := saveGovernanceLearning(t, st, LearningItemRecord{
		Scope: scope, Kind: LearningKindExpression, Title: "作用域必填", Content: "作用域必填正文",
		Status: LearningStatusActive, Confidence: 0.8,
	})
	_, err := st.SetLearningStatusAudited(id, LearningStatusArchived, sdk.CognitiveAuditOptions{
		Action: "review", ActorID: "admin", ActorIsAdmin: true, Confirm: true,
	})
	governanceRequireErrorContains(t, err, "scope is required")
	item, _ := st.GetLearningItem(id)
	if item.Status != LearningStatusActive {
		t.Fatalf("scope-less audited status changed item: %+v", item)
	}
}

func TestOrdinaryAndAuditedLearningUpsertCannotPromoteBranchedCandidate(t *testing.T) {
	st, _ := openGovernanceStore(t)
	scope := "qq:group:learning-upsert-branch"
	oldID := saveGovernanceLearning(t, st, LearningItemRecord{
		Scope: scope, Kind: LearningKindExpression, Title: "旧根", Content: "普通晋升旧根",
		Status: LearningStatusArchived, Confidence: 0.5,
	})
	candidateID := saveGovernanceLearning(t, st, LearningItemRecord{
		Scope: scope, Kind: LearningKindExpression, Title: "候选", Content: "普通晋升候选",
		Status: LearningStatusCandidate, Confidence: 0.9,
	})
	pinnedID := saveGovernanceLearning(t, st, LearningItemRecord{
		Scope: scope, Kind: LearningKindExpression, Title: "置顶", Content: "普通晋升置顶",
		Status: LearningStatusPinned, Confidence: 0.9,
	})
	for _, child := range []string{candidateID, pinnedID} {
		if _, err := st.db.Exec(`UPDATE learning_items SET supersedes_id = ? WHERE id = ?`, oldID, child); err != nil {
			t.Fatalf("seed branch: %v", err)
		}
	}
	candidate, _ := st.GetLearningItem(candidateID)
	for _, targetStatus := range []string{LearningStatusActive, LearningStatusPinned} {
		if _, err := st.SaveLearningItem(LearningItemRecord{
			Scope: scope, Kind: candidate.Kind, Content: candidate.Content, Status: targetStatus, Confidence: 1,
		}); err == nil {
			t.Fatalf("ordinary SaveLearningItem %s promotion must reject branched candidate", targetStatus)
		}
		if _, _, err := st.SaveLearningItemAudited(LearningItemRecord{
			Scope: scope, Kind: candidate.Kind, Content: candidate.Content, Status: targetStatus, Confidence: 1,
		}, sdk.CognitiveAuditOptions{Action: "teach", Scope: scope, ActorID: "admin", ActorIsAdmin: true}); err == nil {
			t.Fatalf("audited SaveLearningItem %s promotion must reject branched candidate", targetStatus)
		}
	}
	after, _ := st.GetLearningItem(candidateID)
	if after.Status != LearningStatusCandidate {
		t.Fatalf("rejected promotion changed candidate status: %+v", after)
	}
}

func TestArchivedLearningItemIsNotTouchedByOrdinaryUpsert(t *testing.T) {
	st, _ := openGovernanceStore(t)
	scope := "qq:group:learning-archived-immutable"
	id := saveGovernanceLearning(t, st, LearningItemRecord{
		Scope: scope, Kind: LearningKindExpression, Title: "归档原标题", Content: "归档原正文",
		Trigger: "归档原触发", ToolHints: []string{"old.tool"}, Tags: []string{"old"},
		Confidence: 0.72, Status: LearningStatusArchived,
	})
	before, _ := st.GetLearningItem(id)
	gotID, err := st.SaveLearningItem(LearningItemRecord{
		Scope: scope, Kind: before.Kind, Content: before.Content, Title: "尝试覆盖归档",
		Trigger: "尝试覆盖触发", ToolHints: []string{"new.tool"}, Tags: []string{"new"},
		Confidence: 1, Status: LearningStatusActive,
	})
	if err != nil || gotID != id {
		t.Fatalf("ordinary archived upsert id=%q err=%v", gotID, err)
	}
	after, _ := st.GetLearningItem(id)
	if after.Status != LearningStatusArchived || after.Title != before.Title || after.Trigger != before.Trigger ||
		after.Confidence != before.Confidence || after.ToolHints[0] != "old.tool" || after.Tags[0] != "old" ||
		!after.UpdatedAt.Equal(before.UpdatedAt) {
		t.Fatalf("archived item was mutated by ordinary upsert: before=%+v after=%+v", before, after)
	}
}
