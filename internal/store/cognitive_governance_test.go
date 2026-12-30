package store

import (
	"fmt"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"icarosu/internal/config"
	"icarosu/internal/sdk"
)

func openGovernanceStoreAt(t *testing.T, dsn string) *Store {
	t.Helper()
	st, err := Open(config.StoreConfig{Driver: "sqlite", DSN: dsn})
	if err != nil {
		t.Fatalf("open governance store: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })
	return st
}

func openGovernanceStore(t *testing.T) (*Store, string) {
	t.Helper()
	dsn := filepath.Join(t.TempDir(), "governance.db")
	return openGovernanceStoreAt(t, dsn), dsn
}

func saveGovernanceMemory(t *testing.T, st *Store, item MemoryItemRecord) string {
	t.Helper()
	id, err := st.SaveMemoryItem(item)
	if err != nil {
		t.Fatalf("save governance memory %q: %v", item.Content, err)
	}
	if strings.TrimSpace(id) == "" {
		t.Fatal("save governance memory returned an empty id")
	}
	return id
}

func saveGovernanceLearning(t *testing.T, st *Store, item LearningItemRecord) string {
	t.Helper()
	id, err := st.SaveLearningItem(item)
	if err != nil {
		t.Fatalf("save governance learning %q: %v", item.Content, err)
	}
	if strings.TrimSpace(id) == "" {
		t.Fatal("save governance learning returned an empty id")
	}
	return id
}

func governanceCount(t *testing.T, st *Store, query string, args ...any) int {
	t.Helper()
	var count int
	if err := st.db.QueryRow(query, args...).Scan(&count); err != nil {
		t.Fatalf("governance count query %q: %v", query, err)
	}
	return count
}

func governanceAuditCount(t *testing.T, st *Store) int {
	t.Helper()
	return governanceCount(t, st, `SELECT COUNT(*) FROM cognitive_governance_audits`)
}

func governanceRequireErrorContains(t *testing.T, err error, fragments ...string) {
	t.Helper()
	if err == nil {
		t.Fatalf("expected error containing %q, got nil", strings.Join(fragments, ", "))
	}
	lower := strings.ToLower(err.Error())
	for _, fragment := range fragments {
		if !strings.Contains(lower, strings.ToLower(fragment)) {
			t.Fatalf("error = %q, want substring %q", err.Error(), fragment)
		}
	}
}

func governanceActorRefValid(actorRef string) bool {
	return regexp.MustCompile(`^[0-9a-f]{12}$`).MatchString(actorRef)
}

func TestGovernanceDryRunDoesNotWrite(t *testing.T) {
	st, _ := openGovernanceStore(t)
	scope := "qq:group:dry-run"
	const actorID = "dry-run-actor-full-id"

	oldID := saveGovernanceMemory(t, st, MemoryItemRecord{
		Scope: scope, Kind: MemoryKindFact, Content: "dry-run 原始记忆", Status: MemoryStatusActive,
	})
	beforeAudits := governanceAuditCount(t, st)

	result, err := st.CorrectMemory(sdk.MemoryGovernanceRequest{
		Scope: scope, TargetID: oldID, Content: "dry-run 校正预览", Reason: "preview",
		ActorID: actorID, DryRun: true,
	})
	if err != nil {
		t.Fatalf("dry-run memory correct: %v", err)
	}
	if !result.DryRun || result.Applied || result.Action != "correct" || result.AuditID != 0 {
		t.Fatalf("unexpected dry-run memory correct result: %+v", result)
	}
	if got, _ := st.GetMemoryItem(oldID); got.Status != MemoryStatusActive {
		t.Fatalf("dry-run changed memory status: %+v", got)
	}
	if n := governanceCount(t, st, `SELECT COUNT(*) FROM memory_items WHERE scope = ? AND content = ?`, scope, "dry-run 校正预览"); n != 0 {
		t.Fatalf("dry-run inserted corrected memory rows: %d", n)
	}
	if got := governanceAuditCount(t, st); got != beforeAudits {
		t.Fatalf("dry-run wrote audit rows: before=%d after=%d", beforeAudits, got)
	}

	result, err = st.ForgetMemory(sdk.MemoryTargetRequest{
		Scope: scope, TargetID: oldID, Reason: "preview", ActorID: actorID, DryRun: true,
	})
	if err != nil {
		t.Fatalf("dry-run memory forget: %v", err)
	}
	if !result.DryRun || result.Applied || result.Action != "forget" || result.AuditID != 0 {
		t.Fatalf("unexpected dry-run memory forget result: %+v", result)
	}
	if got, _ := st.GetMemoryItem(oldID); got.Status != MemoryStatusActive {
		t.Fatalf("dry-run forget changed memory status: %+v", got)
	}
	if got := governanceAuditCount(t, st); got != beforeAudits {
		t.Fatalf("dry-run forget wrote audit rows: before=%d after=%d", beforeAudits, got)
	}

	if _, err := st.ForgetMemory(sdk.MemoryTargetRequest{
		Scope: scope, TargetID: oldID, Reason: "setup deleted", ActorID: actorID, Confirm: true,
	}); err != nil {
		t.Fatalf("setup memory forget: %v", err)
	}
	afterForgetAudits := governanceAuditCount(t, st)
	result, err = st.RestoreMemory(sdk.MemoryTargetRequest{
		Scope: scope, TargetID: oldID, Reason: "preview", ActorID: actorID, DryRun: true,
	})
	if err != nil {
		t.Fatalf("dry-run memory restore: %v", err)
	}
	if !result.DryRun || result.Applied || result.Action != "restore" || result.AuditID != 0 {
		t.Fatalf("unexpected dry-run restore result: %+v", result)
	}
	if got, _ := st.GetMemoryItem(oldID); got.Status != MemoryStatusDeleted {
		t.Fatalf("dry-run restore changed memory status: %+v", got)
	}
	if got := governanceAuditCount(t, st); got != afterForgetAudits {
		t.Fatalf("dry-run restore wrote audit rows: before=%d after=%d", afterForgetAudits, got)
	}

	learningID := saveGovernanceLearning(t, st, LearningItemRecord{
		Scope: scope, Kind: LearningKindSkill, Title: "dry-run 技能", Content: "dry-run 原始学习",
		Confidence: 0.8, Status: LearningStatusActive,
	})
	beforeLearningAudits := governanceAuditCount(t, st)
	result, err = st.CorrectLearning(sdk.LearningCorrectionRequest{
		Scope: scope, TargetID: learningID, Kind: LearningKindSkill, Content: "dry-run 校正学习",
		Status: LearningStatusActive, Reason: "preview", ActorID: actorID, DryRun: true,
	})
	if err != nil {
		t.Fatalf("dry-run learning correct: %v", err)
	}
	if !result.DryRun || result.Applied || result.Action != "correct" || result.AuditID != 0 {
		t.Fatalf("unexpected dry-run learning correction result: %+v", result)
	}
	if got, _ := st.GetLearningItem(learningID); got.Status != LearningStatusActive {
		t.Fatalf("dry-run learning correction changed target: %+v", got)
	}
	if n := governanceCount(t, st, `SELECT COUNT(*) FROM learning_items WHERE scope = ? AND content = ?`, scope, "dry-run 校正学习"); n != 0 {
		t.Fatalf("dry-run learning correction inserted rows: %d", n)
	}
	if got := governanceAuditCount(t, st); got != beforeLearningAudits {
		t.Fatalf("dry-run learning correction wrote audit rows: before=%d after=%d", beforeLearningAudits, got)
	}

	dryID, saveResult, err := st.SaveLearningItemAudited(LearningItemRecord{
		Scope: scope, Kind: LearningKindSkill, Title: "dry-run audited", Content: "dry-run audited 新条目",
		Confidence: 0.7, Status: LearningStatusActive,
	}, sdk.CognitiveAuditOptions{
		Action: "teach", Scope: scope, ActorID: actorID, DryRun: true,
	})
	if err != nil {
		t.Fatalf("dry-run audited learning save: %v", err)
	}
	if !saveResult.DryRun || saveResult.Applied || saveResult.AuditID != 0 {
		t.Fatalf("unexpected dry-run audited save result: %+v", saveResult)
	}
	if got, _ := st.GetLearningItem(dryID); got.ID != "" {
		t.Fatalf("dry-run audited save persisted item: %+v", got)
	}
	if n := governanceCount(t, st, `SELECT COUNT(*) FROM learning_items WHERE scope = ? AND content = ?`, scope, "dry-run audited 新条目"); n != 0 {
		t.Fatalf("dry-run audited save inserted rows: %d", n)
	}
	if got := governanceAuditCount(t, st); got != beforeLearningAudits {
		t.Fatalf("dry-run audited save wrote audit rows: before=%d after=%d", beforeLearningAudits, got)
	}

	statusResult, err := st.SetLearningStatusAudited(learningID, LearningStatusDeleted, sdk.CognitiveAuditOptions{
		Action: "review", Scope: scope, ActorID: actorID, DryRun: true,
	})
	if err != nil {
		t.Fatalf("dry-run audited status update: %v", err)
	}
	if !statusResult.DryRun || statusResult.Applied || statusResult.AuditID != 0 {
		t.Fatalf("unexpected dry-run status result: %+v", statusResult)
	}
	if got, _ := st.GetLearningItem(learningID); got.Status != LearningStatusActive {
		t.Fatalf("dry-run status update changed item: %+v", got)
	}
	if got := governanceAuditCount(t, st); got != beforeLearningAudits {
		t.Fatalf("dry-run status update wrote audit rows: before=%d after=%d", beforeLearningAudits, got)
	}
}

func TestGovernanceDestructiveWritesRequireConfirm(t *testing.T) {
	st, _ := openGovernanceStore(t)
	scope := "qq:group:confirm"
	const actor = "confirm-actor"

	memoryID := saveGovernanceMemory(t, st, MemoryItemRecord{
		Scope: scope, Kind: MemoryKindFact, Content: "需要确认的记忆", Status: MemoryStatusActive,
	})
	_, err := st.CorrectMemory(sdk.MemoryGovernanceRequest{
		Scope: scope, TargetID: memoryID, Content: "未确认的纠正", ActorID: actor,
	})
	governanceRequireErrorContains(t, err, "confirm=true")
	if got, _ := st.GetMemoryItem(memoryID); got.Status != MemoryStatusActive {
		t.Fatalf("unconfirmed memory correct mutated target: %+v", got)
	}

	_, err = st.ForgetMemory(sdk.MemoryTargetRequest{
		Scope: scope, TargetID: memoryID, ActorID: actor,
	})
	governanceRequireErrorContains(t, err, "confirm=true")
	if got, _ := st.GetMemoryItem(memoryID); got.Status != MemoryStatusActive {
		t.Fatalf("unconfirmed memory forget mutated target: %+v", got)
	}
	if got := governanceAuditCount(t, st); got != 0 {
		t.Fatalf("unconfirmed memory writes created audits: %d", got)
	}

	deletedID := saveGovernanceMemory(t, st, MemoryItemRecord{
		Scope: scope, Kind: MemoryKindFact, Content: "已软删除待恢复记忆", Status: MemoryStatusActive,
	})
	if _, err := st.ForgetMemory(sdk.MemoryTargetRequest{
		Scope: scope, TargetID: deletedID, ActorID: actor, Confirm: true,
	}); err != nil {
		t.Fatalf("setup deleted memory: %v", err)
	}
	auditsAfterSetup := governanceAuditCount(t, st)
	_, err = st.RestoreMemory(sdk.MemoryTargetRequest{
		Scope: scope, TargetID: deletedID, ActorID: actor,
	})
	governanceRequireErrorContains(t, err, "confirm=true")
	if got, _ := st.GetMemoryItem(deletedID); got.Status != MemoryStatusDeleted {
		t.Fatalf("unconfirmed memory restore mutated target: %+v", got)
	}

	learningID := saveGovernanceLearning(t, st, LearningItemRecord{
		Scope: scope, Kind: LearningKindExpression, Title: "确认测试", Content: "需要确认的学习条目",
		Confidence: 0.8, Status: LearningStatusActive,
	})
	_, err = st.CorrectLearning(sdk.LearningCorrectionRequest{
		Scope: scope, TargetID: learningID, Content: "未确认的学习纠正", Status: LearningStatusActive, ActorID: actor,
	})
	governanceRequireErrorContains(t, err, "confirm=true")

	_, err = st.SetLearningStatusAudited(learningID, LearningStatusDeleted, sdk.CognitiveAuditOptions{
		Action: "review", Scope: scope, ActorID: actor,
	})
	governanceRequireErrorContains(t, err, "confirm=true")
	_, err = st.SetLearningStatusAudited(learningID, LearningStatusSuperseded, sdk.CognitiveAuditOptions{
		Action: "review", Scope: scope, ActorID: actor,
	})
	governanceRequireErrorContains(t, err, "confirm=true")
	if got, _ := st.GetLearningItem(learningID); got.Status != LearningStatusActive {
		t.Fatalf("unconfirmed status updates mutated learning item: %+v", got)
	}
	if got := governanceAuditCount(t, st); got != auditsAfterSetup {
		t.Fatalf("unconfirmed governance writes created audits: before=%d after=%d", auditsAfterSetup, got)
	}
}

func TestCorrectMemoryAtomicSupersedeAndConflict(t *testing.T) {
	st, _ := openGovernanceStore(t)
	scope := "qq:group:correct-memory"
	at := time.Date(2026, 2, 3, 4, 5, 6, 0, time.UTC)
	actor := "memory-corrector-full-actor-id"

	oldID := saveGovernanceMemory(t, st, MemoryItemRecord{
		Scope: scope, Kind: MemoryKindFact, Content: "旧事实内容", Tags: []string{"old"},
		Source: "seed", Confidence: 0.5, Strength: 1.0, Status: MemoryStatusActive,
		SourceEventID: "evt-old", SourceMessageSeq: 3, WriteSource: "seed",
		CreatedAt: at, ObservedAt: at, UpdatedAt: at,
	})
	result, err := st.CorrectMemory(sdk.MemoryGovernanceRequest{
		Scope: scope, TargetID: oldID, Content: "纠正后的事实内容", Kind: MemoryKindPreference,
		Tags: []string{"corrected"}, Source: "admin-tool", Confidence: 0.95, Strength: 1.75,
		Reason: "纠正旧事实", ActorID: actor, SourceEventID: "evt-correct", SourceMessageSeq: 9,
		Confirm: true,
	})
	if err != nil {
		t.Fatalf("correct memory: %v", err)
	}
	if result.Domain != "memory" || result.Action != "correct" || result.Scope != scope ||
		result.TargetID != oldID || result.SupersedesID != oldID || result.RelatedID == "" ||
		result.BeforeStatus != MemoryStatusActive || result.AfterStatus != MemoryStatusActive ||
		result.DryRun || !result.Applied || result.AuditID <= 0 || result.CrossScope {
		t.Fatalf("unexpected memory correction result: %+v", result)
	}

	old, err := st.GetMemoryItem(oldID)
	if err != nil || old.Status != MemoryStatusSuperseded {
		t.Fatalf("old memory not superseded: item=%+v err=%v", old, err)
	}
	corrected, err := st.GetMemoryItem(result.RelatedID)
	if err != nil {
		t.Fatalf("get corrected memory: %v", err)
	}
	if corrected.Status != MemoryStatusActive || corrected.SupersedesID != oldID ||
		corrected.Content != "纠正后的事实内容" || corrected.Kind != MemoryKindPreference ||
		strings.Join(corrected.Tags, ",") != "corrected" || corrected.Source != "admin-tool" ||
		corrected.Confidence != 0.95 || corrected.Strength != 1.75 ||
		corrected.SourceEventID != "evt-correct" || corrected.SourceMessageSeq != 9 ||
		corrected.WriteSource != "governance_correct" || corrected.Frozen ||
		corrected.CreatedAt.IsZero() || corrected.ObservedAt.IsZero() || corrected.UpdatedAt.IsZero() {
		t.Fatalf("corrected memory metadata mismatch: %+v", corrected)
	}
	if n := governanceCount(t, st, `SELECT COUNT(*) FROM memory_items WHERE scope = ? AND status = ?`, scope, MemoryStatusActive); n != 1 {
		t.Fatalf("active memory rows after correction = %d, want 1", n)
	}

	audits, err := st.ListCognitiveAudits(sdk.CognitiveAuditFilter{Domain: "memory", Scope: scope, TargetID: oldID, Limit: 10})
	if err != nil {
		t.Fatalf("list memory correction audit: %v", err)
	}
	if len(audits) != 1 {
		t.Fatalf("memory correction audits = %d, want 1: %+v", len(audits), audits)
	}
	audit := audits[0]
	if audit.Domain != "memory" || audit.Action != "correct" || audit.Scope != scope ||
		audit.TargetID != oldID || audit.RelatedID != result.RelatedID || audit.SupersedesID != oldID ||
		audit.BeforeStatus != MemoryStatusActive || audit.AfterStatus != MemoryStatusActive ||
		audit.SourceEventID != "evt-correct" || audit.SourceMessageSeq != 9 ||
		audit.CrossScope || !governanceActorRefValid(audit.ActorRef) || audit.ActorRef == actor {
		t.Fatalf("memory correction audit mismatch: %+v", audit)
	}

	_, err = st.CorrectMemory(sdk.MemoryGovernanceRequest{
		Scope: scope, TargetID: oldID, Content: "再次纠正", ActorID: actor, Confirm: true,
	})
	governanceRequireErrorContains(t, err, "already superseded")

	duplicateID, err := st.SaveMemoryItem(MemoryItemRecord{
		Scope: scope, Kind: MemoryKindFact, Content: "纠正后的事实内容", Status: MemoryStatusActive,
	})
	if err != nil || duplicateID != result.RelatedID {
		t.Fatalf("ordinary save quietly duplicated corrected content: id=%q want=%q err=%v", duplicateID, result.RelatedID, err)
	}
	if _, err := st.SaveMemoryItem(MemoryItemRecord{
		Scope: scope, Kind: MemoryKindFact, Content: "旧事实内容", Status: MemoryStatusActive,
	}); err == nil {
		t.Fatal("ordinary save revived superseded memory content")
	}
	if n := governanceCount(t, st, `SELECT COUNT(*) FROM cognitive_governance_audits WHERE target_id = ?`, oldID); n != 1 {
		t.Fatalf("audit rows after rejected re-correction/dedup = %d, want 1", n)
	}

	conflictScope := "qq:group:correct-memory-conflict"
	conflictA := saveGovernanceMemory(t, st, MemoryItemRecord{
		Scope: conflictScope, Kind: MemoryKindFact, Content: "冲突源 A", Status: MemoryStatusActive,
	})
	conflictB := saveGovernanceMemory(t, st, MemoryItemRecord{
		Scope: conflictScope, Kind: MemoryKindFact, Content: "冲突目标 B", Status: MemoryStatusActive,
	})
	_, err = st.CorrectMemory(sdk.MemoryGovernanceRequest{
		Scope: conflictScope, TargetID: conflictA, Content: "冲突目标 B", ActorID: actor, Confirm: true,
	})
	governanceRequireErrorContains(t, err, "already exists")
	if got, _ := st.GetMemoryItem(conflictA); got.Status != MemoryStatusActive {
		t.Fatalf("conflicting correction changed source: %+v", got)
	}
	if got, _ := st.GetMemoryItem(conflictB); got.Status != MemoryStatusActive {
		t.Fatalf("conflicting correction changed existing target: %+v", got)
	}
	if n := governanceCount(t, st, `SELECT COUNT(*) FROM cognitive_governance_audits WHERE scope = ?`, conflictScope); n != 0 {
		t.Fatalf("conflicting correction wrote %d audits", n)
	}

	_, err = st.CorrectMemory(sdk.MemoryGovernanceRequest{
		Scope: conflictScope, TargetID: conflictA, Content: "冲突源 A", ActorID: actor, Confirm: true,
	})
	governanceRequireErrorContains(t, err, "must differ")
}

func TestForgetAndRestoreMemoryTombstoneAndDoubleActiveGuards(t *testing.T) {
	st, _ := openGovernanceStore(t)
	scope := "qq:group:forget-restore"
	const actor = "forget-restore-actor"
	const queryWord = "遗忘恢复检索词"

	memoryID := saveGovernanceMemory(t, st, MemoryItemRecord{
		Scope: scope, Kind: MemoryKindFact, Content: queryWord + "原始记录", Status: MemoryStatusActive,
	})
	forgetResult, err := st.ForgetMemory(sdk.MemoryTargetRequest{
		Scope: scope, TargetID: memoryID, Reason: "用户要求遗忘", ActorID: actor, Confirm: true,
	})
	if err != nil {
		t.Fatalf("forget memory: %v", err)
	}
	if forgetResult.Action != "forget" || forgetResult.BeforeStatus != MemoryStatusActive ||
		forgetResult.AfterStatus != MemoryStatusDeleted || !forgetResult.Applied || forgetResult.AuditID <= 0 {
		t.Fatalf("unexpected forget result: %+v", forgetResult)
	}

	tombstone, err := st.GetMemoryItem(memoryID)
	if err != nil || tombstone.ID != memoryID || tombstone.Status != MemoryStatusDeleted {
		t.Fatalf("forget did not preserve tombstone: item=%+v err=%v", tombstone, err)
	}
	if n := governanceCount(t, st, `SELECT COUNT(*) FROM memory_items WHERE id = ?`, memoryID); n != 1 {
		t.Fatalf("physical memory row count after forget = %d, want 1", n)
	}

	found, err := st.FindMemoryItems(scope, queryWord, "", 10)
	if err != nil {
		t.Fatalf("find forgotten memory: %v", err)
	}
	if len(found) != 0 {
		t.Fatalf("default recall returned forgotten memory: %+v", found)
	}
	activeSearch, err := st.SearchMemoryItems(MemorySearchOptions{
		Scope: scope, Query: queryWord, Status: MemoryStatusActive, Limit: 10,
	})
	if err != nil || len(activeSearch.Items) != 0 {
		t.Fatalf("active search returned forgotten memory: items=%+v err=%v", activeSearch.Items, err)
	}
	deletedSearch, err := st.SearchMemoryItems(MemorySearchOptions{
		Scope: scope, Query: queryWord, Status: MemoryStatusDeleted, Limit: 10,
	})
	if err != nil || len(deletedSearch.Items) != 1 || deletedSearch.Items[0].ID != memoryID {
		t.Fatalf("explicit deleted search did not find tombstone: items=%+v err=%v", deletedSearch.Items, err)
	}
	all, err := st.ListAllMemoryItems(scope)
	if err != nil || len(all) != 1 || all[0].Status != MemoryStatusDeleted {
		t.Fatalf("tombstone missing from admin list: items=%+v err=%v", all, err)
	}

	auditsAfterForget := governanceAuditCount(t, st)
	_, err = st.ForgetMemory(sdk.MemoryTargetRequest{
		Scope: scope, TargetID: memoryID, ActorID: actor, Confirm: true,
	})
	governanceRequireErrorContains(t, err, "already deleted")
	if got := governanceAuditCount(t, st); got != auditsAfterForget {
		t.Fatalf("repeated forget wrote audit rows: before=%d after=%d", auditsAfterForget, got)
	}

	preview, err := st.RestoreMemory(sdk.MemoryTargetRequest{
		Scope: scope, TargetID: memoryID, Reason: "恢复预览", ActorID: actor, DryRun: true,
	})
	if err != nil || !preview.DryRun || preview.Applied || preview.AfterStatus != MemoryStatusActive {
		t.Fatalf("unexpected restore preview: result=%+v err=%v", preview, err)
	}
	if got, _ := st.GetMemoryItem(memoryID); got.Status != MemoryStatusDeleted {
		t.Fatalf("restore preview mutated tombstone: %+v", got)
	}
	if got := governanceAuditCount(t, st); got != auditsAfterForget {
		t.Fatalf("restore preview wrote audit rows: before=%d after=%d", auditsAfterForget, got)
	}

	restoreResult, err := st.RestoreMemory(sdk.MemoryTargetRequest{
		Scope: scope, TargetID: memoryID, Reason: "撤销遗忘", ActorID: actor, Confirm: true,
	})
	if err != nil {
		t.Fatalf("restore memory: %v", err)
	}
	if restoreResult.Action != "restore" || restoreResult.BeforeStatus != MemoryStatusDeleted ||
		restoreResult.AfterStatus != MemoryStatusActive || !restoreResult.Applied || restoreResult.AuditID <= 0 {
		t.Fatalf("unexpected restore result: %+v", restoreResult)
	}
	restored, _ := st.GetMemoryItem(memoryID)
	if restored.Status != MemoryStatusActive {
		t.Fatalf("restored memory status = %q, want active", restored.Status)
	}
	found, err = st.FindMemoryItems(scope, queryWord, "", 10)
	if err != nil || len(found) != 1 || found[0].ID != memoryID {
		t.Fatalf("restored memory not recalled: items=%+v err=%v", found, err)
	}
	audits, err := st.ListCognitiveAudits(sdk.CognitiveAuditFilter{Scope: scope, TargetID: memoryID, Limit: 10})
	if err != nil || len(audits) != 2 {
		t.Fatalf("forget/restore audit count mismatch: audits=%+v err=%v", audits, err)
	}
	_, err = st.RestoreMemory(sdk.MemoryTargetRequest{
		Scope: scope, TargetID: memoryID, ActorID: actor, Confirm: true,
	})
	governanceRequireErrorContains(t, err, "already active")

	successorScope := "qq:group:restore-successor"
	oldID := saveGovernanceMemory(t, st, MemoryItemRecord{
		Scope: successorScope, Kind: MemoryKindFact, Content: "已被替代的旧版本", Status: MemoryStatusActive,
	})
	correction, err := st.CorrectMemory(sdk.MemoryGovernanceRequest{
		Scope: successorScope, TargetID: oldID, Content: "新的活跃版本", ActorID: actor, Confirm: true,
	})
	if err != nil {
		t.Fatalf("setup superseded memory: %v", err)
	}
	_, err = st.RestoreMemory(sdk.MemoryTargetRequest{
		Scope: successorScope, TargetID: oldID, ActorID: actor, Confirm: true,
	})
	governanceRequireErrorContains(t, err, "supersede chain", "active item")
	if got, _ := st.GetMemoryItem(oldID); got.Status != MemoryStatusSuperseded {
		t.Fatalf("rejected restore mutated superseded source: %+v", got)
	}
	if got, _ := st.GetMemoryItem(correction.RelatedID); got.Status != MemoryStatusActive {
		t.Fatalf("rejected restore mutated active successor: %+v", got)
	}
	if n := governanceCount(t, st, `SELECT COUNT(*) FROM cognitive_governance_audits WHERE target_id = ?`, oldID); n != 1 {
		t.Fatalf("rejected restore added audit rows for superseded target: %d", n)
	}

	conflictStore, _ := openGovernanceStore(t)
	conflictScope := "qq:group:restore-content-conflict"
	conflictID := saveGovernanceMemory(t, conflictStore, MemoryItemRecord{
		Scope: conflictScope, Kind: MemoryKindFact, Content: "恢复内容冲突", Status: MemoryStatusActive,
	})
	if _, err := conflictStore.ForgetMemory(sdk.MemoryTargetRequest{
		Scope: conflictScope, TargetID: conflictID, ActorID: actor, Confirm: true,
	}); err != nil {
		t.Fatalf("setup content conflict tombstone: %v", err)
	}
	if _, err := conflictStore.db.Exec(`DROP INDEX idx_memory_items_scope_content`); err != nil {
		t.Fatalf("drop memory content unique index for conflict fixture: %v", err)
	}
	if _, err := conflictStore.db.Exec(`
		INSERT INTO memory_items (id, scope, kind, content, tags, source, confidence, strength,
			use_count, success_count, failure_count, emotional_salience, last_used_at, created_at,
			status, source_event_id, source_message_seq, write_source, observed_at, updated_at,
			frozen, supersedes_id)
		VALUES ('mem_restore_conflict_guard', ?, ?, ?, '[]', 'fixture', 0, 1,
			0, 0, 0, 0, NULL, ?, ?, '', 0, 'fixture', ?, ?, 0, '')
	`, conflictScope, MemoryKindFact, "恢复内容冲突", dbTimeValue(time.Now().UTC()),
		MemoryStatusArchived, dbTimeValue(time.Now().UTC()), dbTimeValue(time.Now().UTC())); err != nil {
		t.Fatalf("insert conflicting memory fixture: %v", err)
	}
	_, err = conflictStore.RestoreMemory(sdk.MemoryTargetRequest{
		Scope: conflictScope, TargetID: conflictID, ActorID: actor, Confirm: true,
	})
	governanceRequireErrorContains(t, err, "already exists")
	if got, _ := conflictStore.GetMemoryItem(conflictID); got.Status != MemoryStatusDeleted {
		t.Fatalf("conflicting restore mutated target: %+v", got)
	}
}

func TestMemoryGovernanceProtectsFrozenAndNonActiveStates(t *testing.T) {
	st, _ := openGovernanceStore(t)
	scope := "qq:group:memory-protection"
	at := time.Date(2026, 3, 1, 12, 0, 0, 0, time.UTC)

	frozenID := saveGovernanceMemory(t, st, MemoryItemRecord{
		Scope: scope, Kind: MemoryKindFact, Content: "冻结记忆不可自动触碰", Strength: 1.25,
		Status: MemoryStatusActive, Frozen: true, CreatedAt: at, ObservedAt: at, UpdatedAt: at,
	})
	supersededID := saveGovernanceMemory(t, st, MemoryItemRecord{
		Scope: scope, Kind: MemoryKindFact, Content: "替代态记忆不可自动触碰", Strength: 1.25,
		Status: MemoryStatusSuperseded, CreatedAt: at, ObservedAt: at, UpdatedAt: at,
	})
	deletedID := saveGovernanceMemory(t, st, MemoryItemRecord{
		Scope: scope, Kind: MemoryKindFact, Content: "删除态记忆不可自动触碰", Strength: 1.25,
		Status: MemoryStatusDeleted, CreatedAt: at, ObservedAt: at, UpdatedAt: at,
	})

	for _, tc := range []struct {
		name string
		id   string
	}{
		{"frozen", frozenID},
		{"superseded", supersededID},
		{"deleted", deletedID},
	} {
		t.Run(tc.name+"/feedback", func(t *testing.T) {
			before, _ := st.GetMemoryItem(tc.id)
			if err := st.RecordMemoryFeedbackAt(tc.id, true, 0.5, 0.5, at.Add(time.Hour)); err != nil {
				t.Fatalf("feedback on protected memory: %v", err)
			}
			after, _ := st.GetMemoryItem(tc.id)
			if after.UseCount != before.UseCount || after.SuccessCount != before.SuccessCount ||
				after.Strength != before.Strength || after.EmotionalSalience != before.EmotionalSalience ||
				!after.UpdatedAt.Equal(before.UpdatedAt) || after.Status != before.Status || after.Frozen != before.Frozen {
				t.Fatalf("feedback changed protected memory: before=%+v after=%+v", before, after)
			}
		})
		t.Run(tc.name+"/upsert", func(t *testing.T) {
			before, _ := st.GetMemoryItem(tc.id)
			if _, err := st.SaveMemoryItem(MemoryItemRecord{
				Scope: scope, Kind: MemoryKindFact, Content: before.Content, Status: MemoryStatusActive,
				Strength: 2, Confidence: 1, Tags: []string{"overwrite"},
			}); err == nil {
				t.Fatalf("ordinary upsert accepted protected memory state %q", before.Status)
			}
			after, _ := st.GetMemoryItem(tc.id)
			if after.Status != before.Status || after.Frozen != before.Frozen ||
				after.Strength != before.Strength || after.Confidence != before.Confidence ||
				strings.Join(after.Tags, ",") != strings.Join(before.Tags, ",") {
				t.Fatalf("rejected upsert still changed protected memory: before=%+v after=%+v", before, after)
			}
		})
	}
	if n := governanceCount(t, st, `SELECT COUNT(*) FROM memory_items WHERE scope = ?`, scope); n != 3 {
		t.Fatalf("memory protection test row count = %d, want 3", n)
	}
}

func TestCorrectLearningAtomicSupersedeAndConflict(t *testing.T) {
	st, _ := openGovernanceStore(t)
	scope := "qq:group:correct-learning"
	at := time.Date(2026, 4, 2, 8, 9, 10, 0, time.UTC)
	actor := "learning-corrector-full-actor-id"

	oldID := saveGovernanceLearning(t, st, LearningItemRecord{
		Scope: scope, Kind: LearningKindSkill, Title: "旧技能标题", Content: "旧技能内容",
		Trigger: "旧触发", ToolHints: []string{"tool.old"}, Tags: []string{"old"},
		Confidence: 0.55, Status: LearningStatusActive, UseCount: 3, SuccessCount: 2, FailureCount: 1,
		LastUsedAt: at, CreatedAt: at, Frozen: false,
		SourceEventID: "evt-learn-old", SourceMessageSeq: 4, WriteSource: "seed",
		ObservedAt: at, UpdatedAt: at,
	})
	result, err := st.CorrectLearning(sdk.LearningCorrectionRequest{
		Scope: scope, TargetID: oldID, Kind: LearningKindSkill, Title: "新技能标题",
		Content: "新技能内容", Trigger: "新触发", ToolHints: []string{"tool.new"},
		Tags: []string{"corrected"}, Confidence: 0.96, Status: LearningStatusPinned, Frozen: true,
		Reason: "纠正技能", ActorID: actor, SourceEventID: "evt-learn-correct", SourceMessageSeq: 12,
		Confirm: true,
	})
	if err != nil {
		t.Fatalf("correct learning: %v", err)
	}
	if result.Domain != "learning" || result.Action != "correct" || result.Scope != scope ||
		result.TargetID != oldID || result.SupersedesID != oldID || result.RelatedID == "" ||
		result.BeforeStatus != LearningStatusActive || result.AfterStatus != LearningStatusPinned ||
		result.DryRun || !result.Applied || result.AuditID <= 0 || result.CrossScope {
		t.Fatalf("unexpected learning correction result: %+v", result)
	}

	old, err := st.GetLearningItem(oldID)
	if err != nil || old.Status != LearningStatusSuperseded {
		t.Fatalf("old learning not superseded: item=%+v err=%v", old, err)
	}
	corrected, err := st.GetLearningItem(result.RelatedID)
	if err != nil {
		t.Fatalf("get corrected learning: %v", err)
	}
	if corrected.Status != LearningStatusPinned || !corrected.Frozen || corrected.SupersedesID != oldID ||
		corrected.Kind != LearningKindSkill || corrected.Title != "新技能标题" ||
		corrected.Content != "新技能内容" || corrected.Trigger != "新触发" ||
		strings.Join(corrected.ToolHints, ",") != "tool.new" || strings.Join(corrected.Tags, ",") != "corrected" ||
		corrected.Confidence != 0.96 || corrected.UseCount != 0 || corrected.SuccessCount != 0 || corrected.FailureCount != 0 ||
		corrected.SourceEventID != "evt-learn-correct" || corrected.SourceMessageSeq != 12 ||
		corrected.WriteSource != "governance_correct" || corrected.CreatedAt.IsZero() ||
		corrected.ObservedAt.IsZero() || corrected.UpdatedAt.IsZero() {
		t.Fatalf("corrected learning metadata mismatch: %+v", corrected)
	}

	audits, err := st.ListCognitiveAudits(sdk.CognitiveAuditFilter{Domain: "learning", Scope: scope, TargetID: oldID, Limit: 10})
	if err != nil || len(audits) != 1 {
		t.Fatalf("learning correction audits = %+v err=%v", audits, err)
	}
	audit := audits[0]
	if audit.Domain != "learning" || audit.Action != "correct" || audit.Scope != scope ||
		audit.TargetID != oldID || audit.RelatedID != result.RelatedID || audit.SupersedesID != oldID ||
		audit.BeforeStatus != LearningStatusActive || audit.AfterStatus != LearningStatusPinned ||
		audit.SourceEventID != "evt-learn-correct" || audit.SourceMessageSeq != 12 ||
		audit.CrossScope || !governanceActorRefValid(audit.ActorRef) || audit.ActorRef == actor {
		t.Fatalf("learning correction audit mismatch: %+v", audit)
	}
	if n := governanceCount(t, st, `SELECT COUNT(*) FROM learning_items WHERE scope = ? AND status IN (?, ?)`,
		scope, LearningStatusActive, LearningStatusPinned); n != 1 {
		t.Fatalf("active/pinned learning rows after correction = %d, want 1", n)
	}

	_, err = st.CorrectLearning(sdk.LearningCorrectionRequest{
		Scope: scope, TargetID: oldID, Content: "再次纠正学习", Status: LearningStatusActive,
		ActorID: actor, Confirm: true,
	})
	governanceRequireErrorContains(t, err, "already superseded")

	conflictScope := "qq:group:correct-learning-conflict"
	conflictA := saveGovernanceLearning(t, st, LearningItemRecord{
		Scope: conflictScope, Kind: LearningKindExpression, Title: "冲突 A", Content: "学习冲突源 A",
		Confidence: 0.6, Status: LearningStatusActive,
	})
	conflictB := saveGovernanceLearning(t, st, LearningItemRecord{
		Scope: conflictScope, Kind: LearningKindExpression, Title: "冲突 B", Content: "学习冲突目标 B",
		Confidence: 0.7, Status: LearningStatusActive,
	})
	_, err = st.CorrectLearning(sdk.LearningCorrectionRequest{
		Scope: conflictScope, TargetID: conflictA, Kind: LearningKindExpression,
		Content: "学习冲突目标 B", Status: LearningStatusActive, ActorID: actor, Confirm: true,
	})
	governanceRequireErrorContains(t, err, "already exists")
	if got, _ := st.GetLearningItem(conflictA); got.Status != LearningStatusActive {
		t.Fatalf("conflicting learning correction changed source: %+v", got)
	}
	if got, _ := st.GetLearningItem(conflictB); got.Status != LearningStatusActive {
		t.Fatalf("conflicting learning correction changed existing row: %+v", got)
	}
	if n := governanceCount(t, st, `SELECT COUNT(*) FROM cognitive_governance_audits WHERE scope = ?`, conflictScope); n != 0 {
		t.Fatalf("conflicting learning correction wrote %d audits", n)
	}
}

func TestLearningGovernanceProtectsFrozenPinnedSupersededDeleted(t *testing.T) {
	st, _ := openGovernanceStore(t)
	scope := "qq:group:learning-protection"
	at := time.Date(2026, 5, 1, 10, 0, 0, 0, time.UTC)
	const actor = "learning-protection-actor"

	type protectedCase struct {
		name   string
		status string
		frozen bool
	}
	cases := []protectedCase{
		{name: "frozen", status: LearningStatusActive, frozen: true},
		{name: "pinned", status: LearningStatusPinned, frozen: false},
		{name: "superseded", status: LearningStatusSuperseded, frozen: false},
		{name: "deleted", status: LearningStatusDeleted, frozen: false},
	}
	ids := make(map[string]string, len(cases))
	for _, tc := range cases {
		ids[tc.name] = saveGovernanceLearning(t, st, LearningItemRecord{
			Scope: scope, Kind: LearningKindSkill, Title: "原始-" + tc.name, Content: "保护态学习-" + tc.name,
			Trigger: "原始触发", ToolHints: []string{"tool.original"}, Tags: []string{"original"},
			Confidence: 0.45, Status: tc.status, Frozen: tc.frozen,
			SourceEventID: "evt-seed-" + tc.name, SourceMessageSeq: 2, WriteSource: "test_seed",
			CreatedAt: at, ObservedAt: at, UpdatedAt: at,
		})
		if _, err := st.db.Exec(`UPDATE learning_items SET supersedes_id = ? WHERE id = ?`, "prev-"+tc.name, ids[tc.name]); err != nil {
			t.Fatalf("seed raw supersede link for %s: %v", tc.name, err)
		}
	}

	auditsBefore := governanceAuditCount(t, st)
	for _, tc := range cases {
		t.Run(tc.name+"/feedback", func(t *testing.T) {
			before, _ := st.GetLearningItem(ids[tc.name])
			got, err := st.RecordLearningFeedbackAt(ids[tc.name], false, at.Add(time.Hour), 0.5, 2)
			if err != nil {
				t.Fatalf("feedback on protected learning item: %v", err)
			}
			after, _ := st.GetLearningItem(ids[tc.name])
			if got.Status != before.Status || got.Confidence != before.Confidence ||
				got.UseCount != before.UseCount || got.SuccessCount != before.SuccessCount ||
				got.FailureCount != before.FailureCount || got.Frozen != before.Frozen ||
				!got.UpdatedAt.Equal(before.UpdatedAt) || after.Status != before.Status ||
				after.Confidence != before.Confidence || after.UseCount != before.UseCount {
				t.Fatalf("feedback changed protected %s item: before=%+v returned=%+v after=%+v", tc.name, before, got, after)
			}
		})
		t.Run(tc.name+"/ordinary-upsert", func(t *testing.T) {
			before, _ := st.GetLearningItem(ids[tc.name])
			gotID, err := st.SaveLearningItem(LearningItemRecord{
				Scope: scope, Kind: before.Kind, Content: before.Content,
				Title: "普通覆盖标题", Trigger: "普通覆盖触发", ToolHints: []string{"tool.overwrite"},
				Tags: []string{"overwrite"}, Confidence: 1, Status: LearningStatusActive,
			})
			if err != nil {
				t.Fatalf("ordinary upsert on protected %s item failed unexpectedly: %v", tc.name, err)
			}
			if gotID != before.ID {
				t.Fatalf("ordinary upsert on protected %s returned id=%q want=%q", tc.name, gotID, before.ID)
			}
			after, _ := st.GetLearningItem(before.ID)
			if after.Status != before.Status || after.Frozen != before.Frozen ||
				after.Title != before.Title || after.Trigger != before.Trigger ||
				after.Confidence != before.Confidence ||
				strings.Join(after.ToolHints, ",") != strings.Join(before.ToolHints, ",") ||
				strings.Join(after.Tags, ",") != strings.Join(before.Tags, ",") ||
				after.SupersedesID != before.SupersedesID || after.WriteSource != before.WriteSource {
				t.Fatalf("ordinary upsert changed protected %s item: before=%+v after=%+v", tc.name, before, after)
			}
		})
	}

	for _, tc := range cases {
		if tc.name == "pinned" {
			continue // 显式人工状态操作仍可处理 pinned；自动反馈和普通 upsert 已在上方验证保护。
		}
		t.Run(tc.name+"/ordinary-status-and-update-and-audited-status", func(t *testing.T) {
			before, _ := st.GetLearningItem(ids[tc.name])
			if err := st.SetLearningStatus(before.ID, LearningStatusArchived); err == nil {
				t.Fatalf("ordinary SetLearningStatus accepted protected %s item", tc.name)
			}
			modified := before
			modified.Title = "普通更新覆盖"
			modified.Status = LearningStatusActive
			if err := st.UpdateLearningItem(modified); err == nil {
				t.Fatalf("ordinary UpdateLearningItem accepted protected %s item", tc.name)
			}
			_, err := st.SetLearningStatusAudited(before.ID, LearningStatusArchived, sdk.CognitiveAuditOptions{
				Action: "review", Scope: scope, ActorID: actor, ActorIsAdmin: true, Confirm: true,
			})
			governanceRequireErrorContains(t, err, "protected")
			after, _ := st.GetLearningItem(before.ID)
			if after.Status != before.Status || after.Frozen != before.Frozen || after.Title != before.Title {
				t.Fatalf("rejected status/update changed protected %s item: before=%+v after=%+v", tc.name, before, after)
			}
		})
	}

	if got := governanceAuditCount(t, st); got != auditsBefore {
		t.Fatalf("rejected ordinary/protected status operations wrote audits: before=%d after=%d", auditsBefore, got)
	}

	// 普通保护态写入即使被 upsert 保护拒绝更新，也仍以 Applied=false 留痕。
	for _, tc := range cases {
		t.Run(tc.name+"/audited-upsert", func(t *testing.T) {
			before, _ := st.GetLearningItem(ids[tc.name])
			gotID, result, err := st.SaveLearningItemAudited(LearningItemRecord{
				Scope: scope, Kind: before.Kind, Content: before.Content,
				Title: "审计覆盖标题", Tags: []string{"audit-overwrite"}, Confidence: 1,
				Status: LearningStatusActive,
			}, sdk.CognitiveAuditOptions{
				Action: "teach", Scope: scope, ActorID: actor, ActorIsAdmin: true, Reason: "保护态写入尝试",
			})
			if err != nil {
				t.Fatalf("audited upsert on protected %s item: %v", tc.name, err)
			}
			if gotID != before.ID || result.Applied || result.TargetID != before.ID || result.AuditID <= 0 {
				t.Fatalf("audited protected upsert result mismatch for %s: id=%q result=%+v", tc.name, gotID, result)
			}
			after, _ := st.GetLearningItem(before.ID)
			if after.Status != before.Status || after.Frozen != before.Frozen || after.Title != before.Title ||
				after.Confidence != before.Confidence || strings.Join(after.Tags, ",") != strings.Join(before.Tags, ",") {
				t.Fatalf("audited upsert changed protected %s item: before=%+v after=%+v", tc.name, before, after)
			}
		})
	}
}

func TestAuditedLearningWritesPersistAudit(t *testing.T) {
	st, _ := openGovernanceStore(t)
	scope := "qq:group:audited-learning"
	at := time.Date(2026, 6, 1, 7, 8, 9, 0, time.UTC)
	const actor = "audited-learning-writer"

	id, result, err := st.SaveLearningItemAudited(LearningItemRecord{
		Scope: scope, Kind: LearningKindSkill, Title: "自动抽取技能", Content: "自动抽取正文",
		Trigger: "抽取", ToolHints: []string{"tool.extract"}, Tags: []string{"extracted"},
		Confidence: 0.65, Status: LearningStatusActive, SourceEventID: "evt-item",
		SourceMessageSeq: 6, WriteSource: "auto_extract", ObservedAt: at, UpdatedAt: at,
	}, sdk.CognitiveAuditOptions{
		Action: "extract", Scope: scope, ActorID: actor, Reason: "抽取正文自动抽取正文",
		SourceEventID: "evt-option", SourceMessageSeq: 7,
	})
	if err != nil {
		t.Fatalf("audited learning insert: %v", err)
	}
	if id == "" || !result.Applied || result.Domain != "learning" || result.Action != "extract" ||
		result.Scope != scope || result.TargetID != id || result.AfterStatus != LearningStatusActive ||
		result.AuditID <= 0 {
		t.Fatalf("unexpected audited learning insert result: id=%q result=%+v", id, result)
	}
	item, _ := st.GetLearningItem(id)
	if item.WriteSource != "auto_extract" || item.SourceEventID != "evt-item" || item.SourceMessageSeq != 6 ||
		item.Title != "自动抽取技能" || item.Status != LearningStatusActive {
		t.Fatalf("audited learning insert metadata mismatch: %+v", item)
	}
	audits, err := st.ListCognitiveAudits(sdk.CognitiveAuditFilter{Domain: "learning", Scope: scope, TargetID: id, Limit: 10})
	if err != nil || len(audits) != 1 {
		t.Fatalf("audited learning insert audits = %+v err=%v", audits, err)
	}
	audit := audits[0]
	if audit.Action != "extract" || audit.TargetID != id || audit.BeforeStatus != "" ||
		audit.AfterStatus != LearningStatusActive || audit.SourceEventID != "evt-option" ||
		audit.SourceMessageSeq != 7 || audit.CrossScope || !governanceActorRefValid(audit.ActorRef) {
		t.Fatalf("audited learning insert audit mismatch: %+v", audit)
	}
	if strings.Contains(audit.Reason, "自动抽取正文") {
		t.Fatalf("audit reason leaked item content: %q", audit.Reason)
	}

	updatedID, mergeResult, err := st.SaveLearningItemAudited(LearningItemRecord{
		Scope: scope, Kind: LearningKindSkill, Content: "自动抽取正文",
		Title: "更新后的技能标题", Tags: []string{"updated"}, Confidence: 0.95,
		Status: LearningStatusActive, WriteSource: "teach",
	}, sdk.CognitiveAuditOptions{
		Action: "teach", Scope: scope, ActorID: actor, Reason: "人工补充", SourceEventID: "evt-teach",
		SourceMessageSeq: 8,
	})
	if err != nil {
		t.Fatalf("audited learning upsert: %v", err)
	}
	if updatedID != id || !mergeResult.Applied || mergeResult.Action != "teach" ||
		mergeResult.BeforeStatus != LearningStatusActive || mergeResult.AfterStatus != LearningStatusActive {
		t.Fatalf("unexpected audited learning upsert result: id=%q result=%+v", updatedID, mergeResult)
	}
	merged, _ := st.GetLearningItem(id)
	if merged.Title != "更新后的技能标题" || merged.Confidence != 0.95 ||
		strings.Join(merged.Tags, ",") != "updated" {
		t.Fatalf("audited learning upsert did not merge fields: %+v", merged)
	}
	audits, err = st.ListCognitiveAudits(sdk.CognitiveAuditFilter{Scope: scope, TargetID: id, Limit: 10})
	if err != nil || len(audits) != 2 || audits[0].Action != "teach" || audits[1].Action != "extract" {
		t.Fatalf("audited learning upsert audits = %+v err=%v", audits, err)
	}

	statusID := saveGovernanceLearning(t, st, LearningItemRecord{
		Scope: scope, Kind: LearningKindExpression, Title: "审核条目", Content: "审核状态正文",
		Confidence: 0.7, Status: LearningStatusActive,
	})
	statusResult, err := st.SetLearningStatusAudited(statusID, LearningStatusArchived, sdk.CognitiveAuditOptions{
		Action: "archive", Scope: scope, ActorID: actor, Reason: "人工归档",
	})
	if err != nil {
		t.Fatalf("audited learning status archive: %v", err)
	}
	if !statusResult.Applied || statusResult.BeforeStatus != LearningStatusActive ||
		statusResult.AfterStatus != LearningStatusArchived || statusResult.AuditID <= 0 {
		t.Fatalf("unexpected audited status result: %+v", statusResult)
	}
	archived, _ := st.GetLearningItem(statusID)
	if archived.Status != LearningStatusArchived {
		t.Fatalf("audited status did not persist: %+v", archived)
	}
	statusAudits, err := st.ListCognitiveAudits(sdk.CognitiveAuditFilter{Scope: scope, TargetID: statusID, Limit: 10})
	if err != nil || len(statusAudits) != 1 || statusAudits[0].Action != "archive" ||
		statusAudits[0].BeforeStatus != LearningStatusActive || statusAudits[0].AfterStatus != LearningStatusArchived {
		t.Fatalf("audited status audit mismatch: audits=%+v err=%v", statusAudits, err)
	}

	destructiveID := saveGovernanceLearning(t, st, LearningItemRecord{
		Scope: scope, Kind: LearningKindJargon, Title: "待删除黑话", Content: "待删除黑话正文",
		Confidence: 0.7, Status: LearningStatusActive,
	})
	auditsBeforeDelete := governanceAuditCount(t, st)
	if _, err := st.SetLearningStatusAudited(destructiveID, LearningStatusDeleted, sdk.CognitiveAuditOptions{
		Action: "delete", Scope: scope, ActorID: actor, Confirm: true,
	}); err != nil {
		t.Fatalf("confirmed destructive learning status: %v", err)
	}
	deleted, _ := st.GetLearningItem(destructiveID)
	if deleted.Status != LearningStatusDeleted {
		t.Fatalf("confirmed delete status did not persist: %+v", deleted)
	}
	if got := governanceAuditCount(t, st); got != auditsBeforeDelete+1 {
		t.Fatalf("confirmed delete audit count = %d, want %d", got, auditsBeforeDelete+1)
	}
}

func TestGovernanceCrossScopeRequiresAdminAndAudits(t *testing.T) {
	st, _ := openGovernanceStore(t)
	scopeA := "qq:group:scope-a"
	scopeB := "qq:group:scope-b"
	const actor = "cross-scope-administrator"

	memoryID := saveGovernanceMemory(t, st, MemoryItemRecord{
		Scope: scopeA, Kind: MemoryKindFact, Content: "跨 scope 记忆原址", Status: MemoryStatusActive,
	})
	_, err := st.CorrectMemory(sdk.MemoryGovernanceRequest{
		Scope: scopeB, TargetID: memoryID, Content: "未允许的跨 scope 纠正",
		ActorID: actor, ActorIsAdmin: true, Confirm: true,
	})
	governanceRequireErrorContains(t, err, "outside the requested scope")
	_, err = st.CorrectMemory(sdk.MemoryGovernanceRequest{
		Scope: scopeB, TargetID: memoryID, Content: "非管理员跨 scope 纠正",
		ActorID: actor, ActorIsAdmin: false, CrossScope: true, Confirm: true,
	})
	governanceRequireErrorContains(t, err, "administrator")
	if got, _ := st.GetMemoryItem(memoryID); got.Status != MemoryStatusActive {
		t.Fatalf("rejected cross-scope memory corrections mutated target: %+v", got)
	}
	if got := governanceAuditCount(t, st); got != 0 {
		t.Fatalf("rejected cross-scope memory corrections wrote audits: %d", got)
	}

	memoryResult, err := st.CorrectMemory(sdk.MemoryGovernanceRequest{
		Scope: scopeB, TargetID: memoryID, Content: "管理员允许的跨 scope 纠正",
		ActorID: actor, ActorIsAdmin: true, CrossScope: true, Reason: "跨会话纠偏", Confirm: true,
	})
	if err != nil {
		t.Fatalf("admin cross-scope memory correction: %v", err)
	}
	if !memoryResult.CrossScope || memoryResult.Scope != scopeA {
		t.Fatalf("cross-scope memory result mismatch: %+v", memoryResult)
	}
	memoryAudits, err := st.ListCognitiveAudits(sdk.CognitiveAuditFilter{
		Domain: "memory", Scope: scopeA, TargetID: memoryID, Limit: 10,
	})
	if err != nil || len(memoryAudits) != 1 || !memoryAudits[0].CrossScope ||
		memoryAudits[0].Scope != scopeA {
		t.Fatalf("cross-scope memory audit mismatch: audits=%+v err=%v", memoryAudits, err)
	}
	var rawCrossScope int
	if err := st.db.QueryRow(`SELECT cross_scope FROM cognitive_governance_audits WHERE id = ?`, memoryResult.AuditID).Scan(&rawCrossScope); err != nil {
		t.Fatalf("read raw cross_scope flag: %v", err)
	}
	if rawCrossScope != 1 {
		t.Fatalf("raw audit cross_scope = %d, want 1", rawCrossScope)
	}

	learningID := saveGovernanceLearning(t, st, LearningItemRecord{
		Scope: scopeA, Kind: LearningKindSkill, Title: "跨 scope 学习", Content: "跨 scope 学习原址",
		Confidence: 0.7, Status: LearningStatusActive,
	})
	_, err = st.CorrectLearning(sdk.LearningCorrectionRequest{
		Scope: scopeB, TargetID: learningID, Content: "非管理员跨 scope 学习纠正",
		Status: LearningStatusActive, ActorID: actor, ActorIsAdmin: false, CrossScope: true, Confirm: true,
	})
	governanceRequireErrorContains(t, err, "administrator")
	if got, _ := st.GetLearningItem(learningID); got.Status != LearningStatusActive {
		t.Fatalf("rejected cross-scope learning correction mutated target: %+v", got)
	}
	learningResult, err := st.CorrectLearning(sdk.LearningCorrectionRequest{
		Scope: scopeB, TargetID: learningID, Content: "管理员允许的跨 scope 学习纠正",
		Status: LearningStatusActive, ActorID: actor, ActorIsAdmin: true, CrossScope: true, Confirm: true,
	})
	if err != nil {
		t.Fatalf("admin cross-scope learning correction: %v", err)
	}
	if !learningResult.CrossScope || learningResult.Scope != scopeA {
		t.Fatalf("cross-scope learning result mismatch: %+v", learningResult)
	}
	learningAudits, err := st.ListCognitiveAudits(sdk.CognitiveAuditFilter{
		Domain: "learning", Scope: scopeA, TargetID: learningID, Limit: 10,
	})
	if err != nil || len(learningAudits) != 1 || !learningAudits[0].CrossScope {
		t.Fatalf("cross-scope learning audit mismatch: audits=%+v err=%v", learningAudits, err)
	}

	statusID := saveGovernanceLearning(t, st, LearningItemRecord{
		Scope: scopeA, Kind: LearningKindExpression, Title: "跨 scope 审核", Content: "跨 scope 审核原址",
		Confidence: 0.7, Status: LearningStatusActive,
	})
	_, err = st.SetLearningStatusAudited(statusID, LearningStatusArchived, sdk.CognitiveAuditOptions{
		Action: "review", Scope: scopeB, ActorID: actor, ActorIsAdmin: true,
	})
	governanceRequireErrorContains(t, err, "outside the requested scope")
	_, err = st.SetLearningStatusAudited(statusID, LearningStatusArchived, sdk.CognitiveAuditOptions{
		Action: "review", Scope: scopeB, ActorID: actor, ActorIsAdmin: false, CrossScope: true,
	})
	governanceRequireErrorContains(t, err, "administrator")
	statusResult, err := st.SetLearningStatusAudited(statusID, LearningStatusArchived, sdk.CognitiveAuditOptions{
		Action: "review", Scope: scopeB, ActorID: actor, ActorIsAdmin: true, CrossScope: true, Confirm: true,
	})
	if err != nil {
		t.Fatalf("admin cross-scope learning status: %v", err)
	}
	if !statusResult.CrossScope || statusResult.Scope != scopeA {
		t.Fatalf("cross-scope learning status result mismatch: %+v", statusResult)
	}
	statusAudits, err := st.ListCognitiveAudits(sdk.CognitiveAuditFilter{Scope: scopeA, TargetID: statusID, Limit: 10})
	if err != nil || len(statusAudits) != 1 || !statusAudits[0].CrossScope {
		t.Fatalf("cross-scope learning status audit mismatch: audits=%+v err=%v", statusAudits, err)
	}

	auditsBefore := governanceAuditCount(t, st)
	_, _, err = st.SaveLearningItemAudited(LearningItemRecord{
		Scope: scopeA, Kind: LearningKindJargon, Title: "跨 scope 抽取拒绝", Content: "跨 scope 自动抽取正文",
		Confidence: 0.7, Status: LearningStatusActive,
	}, sdk.CognitiveAuditOptions{
		Action: "extract", Scope: scopeB, ActorID: actor, ActorIsAdmin: false, CrossScope: true,
	})
	governanceRequireErrorContains(t, err, "administrator")
	if got := governanceAuditCount(t, st); got != auditsBefore {
		t.Fatalf("rejected audited save wrote audits: before=%d after=%d", auditsBefore, got)
	}
	_, saveResult, err := st.SaveLearningItemAudited(LearningItemRecord{
		Scope: scopeA, Kind: LearningKindJargon, Title: "管理员跨 scope 抽取", Content: "管理员跨 scope 自动抽取正文",
		Confidence: 0.7, Status: LearningStatusActive,
	}, sdk.CognitiveAuditOptions{
		Action: "extract", Scope: scopeB, ActorID: actor, ActorIsAdmin: true, CrossScope: true,
	})
	if err != nil {
		t.Fatalf("admin audited cross-scope save: %v", err)
	}
	if !saveResult.CrossScope || saveResult.AuditID <= 0 {
		t.Fatalf("admin audited cross-scope save did not mark cross-scope audit: %+v", saveResult)
	}

	forgetRestoreID := saveGovernanceMemory(t, st, MemoryItemRecord{
		Scope: scopeA, Kind: MemoryKindFact, Content: "跨 scope 遗忘恢复目标", Status: MemoryStatusActive,
	})
	_, err = st.ForgetMemory(sdk.MemoryTargetRequest{
		Scope: scopeB, TargetID: forgetRestoreID, ActorID: actor, ActorIsAdmin: true, Confirm: true,
	})
	governanceRequireErrorContains(t, err, "outside the requested scope")
	_, err = st.ForgetMemory(sdk.MemoryTargetRequest{
		Scope: scopeB, TargetID: forgetRestoreID, ActorID: actor, ActorIsAdmin: false, CrossScope: true, Confirm: true,
	})
	governanceRequireErrorContains(t, err, "administrator")
	forgetResult, err := st.ForgetMemory(sdk.MemoryTargetRequest{
		Scope: scopeB, TargetID: forgetRestoreID, ActorID: actor, ActorIsAdmin: true, CrossScope: true, Confirm: true,
	})
	if err != nil {
		t.Fatalf("admin cross-scope memory forget: %v", err)
	}
	if !forgetResult.CrossScope || forgetResult.Scope != scopeA || forgetResult.AfterStatus != MemoryStatusDeleted {
		t.Fatalf("cross-scope memory forget result mismatch: %+v", forgetResult)
	}
	_, err = st.RestoreMemory(sdk.MemoryTargetRequest{
		Scope: scopeB, TargetID: forgetRestoreID, ActorID: actor, ActorIsAdmin: true, Confirm: true,
	})
	governanceRequireErrorContains(t, err, "outside the requested scope")
	_, err = st.RestoreMemory(sdk.MemoryTargetRequest{
		Scope: scopeB, TargetID: forgetRestoreID, ActorID: actor, ActorIsAdmin: false, CrossScope: true, Confirm: true,
	})
	governanceRequireErrorContains(t, err, "administrator")
	restoreResult, err := st.RestoreMemory(sdk.MemoryTargetRequest{
		Scope: scopeB, TargetID: forgetRestoreID, ActorID: actor, ActorIsAdmin: true, CrossScope: true, Confirm: true,
	})
	if err != nil {
		t.Fatalf("admin cross-scope memory restore: %v", err)
	}
	if !restoreResult.CrossScope || restoreResult.Scope != scopeA || restoreResult.AfterStatus != MemoryStatusActive {
		t.Fatalf("cross-scope memory restore result mismatch: %+v", restoreResult)
	}
	forgetRestoreAudits, err := st.ListCognitiveAudits(sdk.CognitiveAuditFilter{Scope: scopeA, TargetID: forgetRestoreID, Limit: 10})
	if err != nil || len(forgetRestoreAudits) != 2 {
		t.Fatalf("cross-scope forget/restore audits = %+v err=%v", forgetRestoreAudits, err)
	}
	for _, audit := range forgetRestoreAudits {
		if !audit.CrossScope || audit.Scope != scopeA {
			t.Fatalf("cross-scope forget/restore audit mismatch: %+v", audit)
		}
	}
}

func TestCorrectMemoryConcurrentTargetOnlyOneSucceeds(t *testing.T) {
	st, _ := openGovernanceStore(t)
	scope := "qq:group:concurrent-correct"
	oldID := saveGovernanceMemory(t, st, MemoryItemRecord{
		Scope: scope, Kind: MemoryKindFact, Content: "并发纠偏目标", Status: MemoryStatusActive,
	})
	const actor = "concurrent-corrector"

	type outcome struct {
		result sdk.CognitiveMutationResult
		err    error
	}
	start := make(chan struct{})
	outcomes := make(chan outcome, 2)
	var wg sync.WaitGroup
	for i, content := range []string{"并发纠偏结果 A", "并发纠偏结果 B"} {
		i, content := i, content
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			result, err := st.CorrectMemory(sdk.MemoryGovernanceRequest{
				Scope: scope, TargetID: oldID, Content: content,
				Reason: fmt.Sprintf("并发请求-%d", i), ActorID: actor, Confirm: true,
			})
			outcomes <- outcome{result: result, err: err}
		}()
	}
	close(start)
	wg.Wait()
	close(outcomes)

	successes := 0
	failures := 0
	var successResult sdk.CognitiveMutationResult
	for outcome := range outcomes {
		if outcome.err == nil {
			successes++
			successResult = outcome.result
			if !outcome.result.Applied || outcome.result.RelatedID == "" || outcome.result.AuditID <= 0 {
				t.Fatalf("successful concurrent correction incomplete: %+v", outcome.result)
			}
			continue
		}
		failures++
	}
	if successes != 1 || failures != 1 {
		t.Fatalf("concurrent corrections successes=%d failures=%d, want 1/1", successes, failures)
	}

	old, _ := st.GetMemoryItem(oldID)
	if old.Status != MemoryStatusSuperseded {
		t.Fatalf("target status after concurrent correction = %q, want superseded", old.Status)
	}
	if n := governanceCount(t, st,
		`SELECT COUNT(*) FROM memory_items WHERE supersedes_id = ? AND status = ?`,
		oldID, MemoryStatusActive); n != 1 {
		t.Fatalf("active successors after concurrent correction = %d, want 1", n)
	}
	if n := governanceCount(t, st, `SELECT COUNT(*) FROM memory_items WHERE scope = ? AND status = ?`,
		scope, MemoryStatusActive); n != 1 {
		t.Fatalf("active items in scope after concurrent correction = %d, want 1", n)
	}
	if n := governanceCount(t, st,
		`SELECT COUNT(*) FROM cognitive_governance_audits WHERE domain = 'memory' AND action = 'correct' AND target_id = ?`,
		oldID); n != 1 {
		t.Fatalf("concurrent correction audit rows = %d, want 1", n)
	}
	if got, _ := st.GetMemoryItem(successResult.RelatedID); got.Status != MemoryStatusActive || got.SupersedesID != oldID {
		t.Fatalf("winning corrected item inconsistent: %+v", got)
	}
}

func TestGovernanceAuditInsertFailureRollsBackAllMutations(t *testing.T) {
	st, _ := openGovernanceStore(t)
	scope := "qq:group:audit-rollback"
	const actor = "audit-rollback-actor"

	correctID := saveGovernanceMemory(t, st, MemoryItemRecord{
		Scope: scope, Kind: MemoryKindFact, Content: "待回滚纠偏记忆", Status: MemoryStatusActive,
	})
	forgetID := saveGovernanceMemory(t, st, MemoryItemRecord{
		Scope: scope, Kind: MemoryKindFact, Content: "待回滚删除记忆", Status: MemoryStatusActive,
	})
	learningID := saveGovernanceLearning(t, st, LearningItemRecord{
		Scope: scope, Kind: LearningKindSkill, Title: "待回滚学习", Content: "待回滚纠偏学习",
		Confidence: 0.7, Status: LearningStatusActive,
	})
	statusID := saveGovernanceLearning(t, st, LearningItemRecord{
		Scope: scope, Kind: LearningKindExpression, Title: "待回滚状态", Content: "待回滚状态学习",
		Confidence: 0.7, Status: LearningStatusActive,
	})
	restoreID := saveGovernanceMemory(t, st, MemoryItemRecord{
		Scope: scope, Kind: MemoryKindFact, Content: "待回滚恢复记忆", Status: MemoryStatusDeleted,
	})
	if _, err := st.db.Exec(`CREATE TRIGGER test_fail_cognitive_audit_insert
		BEFORE INSERT ON cognitive_governance_audits
		BEGIN SELECT RAISE(ABORT, 'forced cognitive audit failure'); END`); err != nil {
		t.Fatalf("install failing audit trigger: %v", err)
	}

	_, err := st.CorrectMemory(sdk.MemoryGovernanceRequest{
		Scope: scope, TargetID: correctID, Content: "失败后不应存在的纠正记忆", ActorID: actor, Confirm: true,
	})
	governanceRequireErrorContains(t, err, "forced cognitive audit failure")
	_, err = st.ForgetMemory(sdk.MemoryTargetRequest{
		Scope: scope, TargetID: forgetID, ActorID: actor, Confirm: true,
	})
	governanceRequireErrorContains(t, err, "forced cognitive audit failure")
	_, err = st.CorrectLearning(sdk.LearningCorrectionRequest{
		Scope: scope, TargetID: learningID, Content: "失败后不应存在的纠正学习",
		Status: LearningStatusActive, ActorID: actor, Confirm: true,
	})
	governanceRequireErrorContains(t, err, "forced cognitive audit failure")
	_, _, err = st.SaveLearningItemAudited(LearningItemRecord{
		Scope: scope, Kind: LearningKindJargon, Title: "失败审计新增", Content: "失败后不应存在的审计新增学习",
		Confidence: 0.7, Status: LearningStatusActive,
	}, sdk.CognitiveAuditOptions{Action: "teach", Scope: scope, ActorID: actor})
	governanceRequireErrorContains(t, err, "forced cognitive audit failure")
	_, err = st.SetLearningStatusAudited(statusID, LearningStatusArchived, sdk.CognitiveAuditOptions{
		Action: "review", Scope: scope, ActorID: actor, Confirm: true,
	})
	governanceRequireErrorContains(t, err, "forced cognitive audit failure")
	_, err = st.RestoreMemory(sdk.MemoryTargetRequest{
		Scope: scope, TargetID: restoreID, ActorID: actor, Confirm: true,
	})
	governanceRequireErrorContains(t, err, "forced cognitive audit failure")

	if got, _ := st.GetMemoryItem(correctID); got.Status != MemoryStatusActive {
		t.Fatalf("failed audited correction leaked memory status: %+v", got)
	}
	if n := governanceCount(t, st, `SELECT COUNT(*) FROM memory_items WHERE scope = ? AND content = ?`,
		scope, "失败后不应存在的纠正记忆"); n != 0 {
		t.Fatalf("failed audited correction leaked new memory row: %d", n)
	}
	if got, _ := st.GetMemoryItem(forgetID); got.Status != MemoryStatusActive {
		t.Fatalf("failed audited forget leaked status: %+v", got)
	}
	if got, _ := st.GetLearningItem(learningID); got.Status != LearningStatusActive {
		t.Fatalf("failed audited learning correction leaked source status: %+v", got)
	}
	if n := governanceCount(t, st, `SELECT COUNT(*) FROM learning_items WHERE scope = ? AND content = ?`,
		scope, "失败后不应存在的纠正学习"); n != 0 {
		t.Fatalf("failed audited learning correction leaked new row: %d", n)
	}
	if n := governanceCount(t, st, `SELECT COUNT(*) FROM learning_items WHERE scope = ? AND content = ?`,
		scope, "失败后不应存在的审计新增学习"); n != 0 {
		t.Fatalf("failed audited save leaked learning row: %d", n)
	}
	if got, _ := st.GetLearningItem(statusID); got.Status != LearningStatusActive {
		t.Fatalf("failed audited status leaked status update: %+v", got)
	}
	if got, _ := st.GetMemoryItem(restoreID); got.Status != MemoryStatusDeleted {
		t.Fatalf("failed audited restore leaked status update: %+v", got)
	}
	if got := governanceAuditCount(t, st); got != 0 {
		t.Fatalf("audits leaked despite failing trigger: %d", got)
	}
}

func assertGovernanceV9Schema(t *testing.T, st *Store, wantVersion int) {
	t.Helper()
	var maxVersion int
	if err := st.db.QueryRow(`SELECT MAX(version) FROM schema_version`).Scan(&maxVersion); err != nil {
		t.Fatalf("read schema version: %v", err)
	}
	if maxVersion != wantVersion {
		t.Fatalf("schema version = %d, want %d", maxVersion, wantVersion)
	}
	if st.version != wantVersion {
		t.Fatalf("store in-memory schema version = %d, want %d", st.version, wantVersion)
	}

	for _, table := range []string{"cognitive_governance_audits"} {
		if got := governanceCount(t, st, `SELECT COUNT(*) FROM sqlite_master WHERE type = 'table' AND name = ?`, table); got != 1 {
			t.Fatalf("v9 table %q count = %d, want 1", table, got)
		}
	}
	for _, index := range []string{
		"idx_memory_items_governance",
		"idx_learning_items_governance",
		"idx_cognitive_audits_scope",
		"idx_cognitive_audits_target",
	} {
		if got := governanceCount(t, st, `SELECT COUNT(*) FROM sqlite_master WHERE type = 'index' AND name = ?`, index); got != 1 {
			t.Fatalf("v9 index %q count = %d, want 1", index, got)
		}
	}

	for table, wantColumns := range map[string][]string{
		"memory_items":                {"frozen", "supersedes_id"},
		"learning_items":              {"frozen", "supersedes_id", "source_event_id", "source_message_seq", "write_source", "observed_at", "updated_at"},
		"cognitive_governance_audits": {"id", "domain", "action", "scope", "target_id", "related_id", "supersedes_id", "before_status", "after_status", "source_event_id", "source_message_seq", "actor_ref", "reason", "cross_scope", "created_at"},
	} {
		rows, err := st.db.Query(`SELECT name FROM pragma_table_info(?)`, table)
		if err != nil {
			t.Fatalf("inspect %s columns: %v", table, err)
		}
		have := make(map[string]bool)
		for rows.Next() {
			var name string
			if err := rows.Scan(&name); err != nil {
				_ = rows.Close()
				t.Fatalf("scan %s column: %v", table, err)
			}
			have[name] = true
		}
		if err := rows.Err(); err != nil {
			_ = rows.Close()
			t.Fatalf("iterate %s columns: %v", table, err)
		}
		if err := rows.Close(); err != nil {
			t.Fatalf("close %s columns: %v", table, err)
		}
		for _, column := range wantColumns {
			if !have[column] {
				t.Fatalf("%s missing v9 column %q; have=%v", table, column, have)
			}
		}
	}
}

func TestMigrationV7ToV9GovernanceSchemaAndRestart(t *testing.T) {
	dsn := filepath.Join(t.TempDir(), "v7-to-v9.db")
	db := openLegacyV7RawDB(t, dsn)
	execLegacySQL(t, db,
		`INSERT INTO memory_items
			(id, scope, kind, content, tags, source, confidence, strength, created_at)
			VALUES ('mem_v9_legacy', 'qq:group:v7-v9', 'fact', 'v7 记忆迁移到 v9', '[]', 'chat', 0.8, 1,
			 '2025-01-02 03:04:05 +0000 UTC')`,
		`INSERT INTO learning_items
			(id, scope, kind, title, content, confidence, status, created_at)
			VALUES ('learn_v9_legacy', 'qq:group:v7-v9', 'skill', 'v7 学习迁移到 v9', 'v7 学习正文', 0.75, 'active',
			 '2025-01-03 04:05:06 +0000 UTC')`,
	)
	if err := db.Close(); err != nil {
		t.Fatalf("close v7 fixture: %v", err)
	}

	st := openGovernanceStoreAt(t, dsn)
	assertGovernanceV9Schema(t, st, 9)
	legacyMemory, err := st.GetMemoryItem("mem_v9_legacy")
	if err != nil || legacyMemory.Status != MemoryStatusActive || legacyMemory.Frozen || legacyMemory.SupersedesID != "" {
		t.Fatalf("v7 memory migrated incorrectly: item=%+v err=%v", legacyMemory, err)
	}
	legacyLearning, err := st.GetLearningItem("learn_v9_legacy")
	if err != nil || legacyLearning.Status != LearningStatusActive || legacyLearning.Frozen ||
		legacyLearning.WriteSource != "legacy" || legacyLearning.ObservedAt.IsZero() || legacyLearning.UpdatedAt.IsZero() {
		t.Fatalf("v7 learning migrated incorrectly: item=%+v err=%v", legacyLearning, err)
	}
	if _, err := st.ForgetMemory(sdk.MemoryTargetRequest{
		Scope: "qq:group:v7-v9", TargetID: "mem_v9_legacy", Reason: "migration smoke", ActorID: "migration-actor", Confirm: true,
	}); err != nil {
		t.Fatalf("governance write after v9 migration: %v", err)
	}
	if got := governanceCount(t, st, `SELECT COUNT(*) FROM cognitive_governance_audits`); got != 1 {
		t.Fatalf("audit rows after migrated governance write = %d, want 1", got)
	}

	if err := st.Close(); err != nil {
		t.Fatalf("close migrated store: %v", err)
	}
	reopened := openGovernanceStoreAt(t, dsn)
	assertGovernanceV9Schema(t, reopened, 9)
	reopenedMemory, _ := reopened.GetMemoryItem("mem_v9_legacy")
	if reopenedMemory.Status != MemoryStatusDeleted {
		t.Fatalf("migrated data did not persist across reopen: %+v", reopenedMemory)
	}
	if got := governanceAuditCount(t, reopened); got != 1 {
		t.Fatalf("audit rows after reopen = %d, want 1", got)
	}
}

func TestMigrationV8ToV9PreservesV8Data(t *testing.T) {
	dsn := filepath.Join(t.TempDir(), "v8-to-v9.db")
	db := openLegacyV7RawDB(t, dsn)
	execLegacySQL(t, db,
		`INSERT INTO memory_items
			(id, scope, kind, content, tags, source, confidence, strength, created_at)
			VALUES ('mem_v8_existing', 'qq:group:v8-v9', 'fact', '既有 v8 记忆', '[]', 'chat', 0.8, 1,
			 '2025-02-01 00:00:00 +0000 UTC')`,
		`INSERT INTO learning_items
			(id, scope, kind, title, content, confidence, status, created_at)
			VALUES ('learn_v8_existing', 'qq:group:v8-v9', 'skill', '既有 v8 学习', '既有 v8 学习正文', 0.75, 'active',
			 '2025-02-02 00:00:00 +0000 UTC')`,
	)
	for _, statement := range v8SchemaStatements() {
		if _, err := db.Exec(statement); err != nil {
			_ = db.Close()
			t.Fatalf("apply v8 fixture DDL: %v", err)
		}
	}
	tx, err := db.Begin()
	if err != nil {
		_ = db.Close()
		t.Fatalf("begin v8 fixture tx: %v", err)
	}
	if err := migrateV8Tx(tx); err != nil {
		_ = tx.Rollback()
		_ = db.Close()
		t.Fatalf("run v8 fixture migration: %v", err)
	}
	if _, err := tx.Exec(`INSERT INTO schema_version (version) VALUES (8)`); err != nil {
		_ = tx.Rollback()
		_ = db.Close()
		t.Fatalf("record v8 fixture version: %v", err)
	}
	if err := tx.Commit(); err != nil {
		_ = db.Close()
		t.Fatalf("commit v8 fixture: %v", err)
	}
	if err := db.Close(); err != nil {
		t.Fatalf("close v8 fixture: %v", err)
	}

	st := openGovernanceStoreAt(t, dsn)
	assertGovernanceV9Schema(t, st, 9)
	memory, err := st.GetMemoryItem("mem_v8_existing")
	if err != nil || memory.ID != "mem_v8_existing" || memory.Status != MemoryStatusActive || memory.Frozen || memory.SupersedesID != "" {
		t.Fatalf("v8 memory not preserved through v9: item=%+v err=%v", memory, err)
	}
	learning, err := st.GetLearningItem("learn_v8_existing")
	if err != nil || learning.ID != "learn_v8_existing" || learning.Status != LearningStatusActive ||
		learning.Frozen || learning.WriteSource != "legacy" || learning.ObservedAt.IsZero() || learning.UpdatedAt.IsZero() {
		t.Fatalf("v8 learning not preserved through v9: item=%+v err=%v", learning, err)
	}
}

func TestRestoreMemoryRejectsReverseSupersedeChainDoubleActive(t *testing.T) {
	st, _ := openGovernanceStore(t)
	scope := "qq:group:restore-reverse-chain"
	const actor = "reverse-chain-actor"

	predecessorID := saveGovernanceMemory(t, st, MemoryItemRecord{
		Scope: scope, Kind: MemoryKindFact, Content: "纠偏链旧版本", Status: MemoryStatusActive,
	})
	correction, err := st.CorrectMemory(sdk.MemoryGovernanceRequest{
		Scope: scope, TargetID: predecessorID, Content: "纠偏链新版本", ActorID: actor, Confirm: true,
	})
	if err != nil {
		t.Fatalf("setup supersede chain: %v", err)
	}
	if _, err := st.ForgetMemory(sdk.MemoryTargetRequest{
		Scope: scope, TargetID: correction.RelatedID, ActorID: actor, Confirm: true,
	}); err != nil {
		t.Fatalf("forget active successor: %v", err)
	}
	if _, err := st.RestoreMemory(sdk.MemoryTargetRequest{
		Scope: scope, TargetID: predecessorID, ActorID: actor, Confirm: true,
	}); err != nil {
		t.Fatalf("restore predecessor after successor was deleted: %v", err)
	}

	_, err = st.RestoreMemory(sdk.MemoryTargetRequest{
		Scope: scope, TargetID: correction.RelatedID, ActorID: actor, Confirm: true,
	})
	if err == nil {
		predecessor, _ := st.GetMemoryItem(predecessorID)
		successor, _ := st.GetMemoryItem(correction.RelatedID)
		t.Fatalf("restore created double-active supersede chain: predecessor=%+v successor=%+v", predecessor, successor)
	}

	predecessor, err := st.GetMemoryItem(predecessorID)
	if err != nil || predecessor.Status != MemoryStatusActive {
		t.Fatalf("active predecessor changed unexpectedly: item=%+v err=%v", predecessor, err)
	}
	successor, err := st.GetMemoryItem(correction.RelatedID)
	if err != nil || successor.Status != MemoryStatusDeleted {
		t.Fatalf("rejected successor restore changed status: item=%+v err=%v", successor, err)
	}
	if n := governanceCount(t, st, `SELECT COUNT(*) FROM memory_items WHERE scope = ? AND status = ?`,
		scope, MemoryStatusActive); n != 1 {
		t.Fatalf("active memory rows in supersede chain = %d, want 1", n)
	}
}

func TestRestoreMemoryRejectsTransitiveSupersedeChainDoubleActive(t *testing.T) {
	st, _ := openGovernanceStore(t)
	scope := "qq:group:restore-transitive-chain"
	const actor = "transitive-chain-actor"

	firstID := saveGovernanceMemory(t, st, MemoryItemRecord{
		Scope: scope, Kind: MemoryKindFact, Content: "三代纠偏链第一版", Status: MemoryStatusActive,
	})
	second, err := st.CorrectMemory(sdk.MemoryGovernanceRequest{
		Scope: scope, TargetID: firstID, Content: "三代纠偏链第二版", ActorID: actor, Confirm: true,
	})
	if err != nil {
		t.Fatalf("setup second chain version: %v", err)
	}
	third, err := st.CorrectMemory(sdk.MemoryGovernanceRequest{
		Scope: scope, TargetID: second.RelatedID, Content: "三代纠偏链第三版", ActorID: actor, Confirm: true,
	})
	if err != nil {
		t.Fatalf("setup third chain version: %v", err)
	}
	if _, err := st.ForgetMemory(sdk.MemoryTargetRequest{
		Scope: scope, TargetID: third.RelatedID, ActorID: actor, Confirm: true,
	}); err != nil {
		t.Fatalf("forget third chain version: %v", err)
	}
	if _, err := st.RestoreMemory(sdk.MemoryTargetRequest{
		Scope: scope, TargetID: firstID, ActorID: actor, Confirm: true,
	}); err != nil {
		t.Fatalf("restore first chain version while later versions inactive: %v", err)
	}

	_, err = st.RestoreMemory(sdk.MemoryTargetRequest{
		Scope: scope, TargetID: third.RelatedID, ActorID: actor, Confirm: true,
	})
	if err == nil {
		first, _ := st.GetMemoryItem(firstID)
		thirdItem, _ := st.GetMemoryItem(third.RelatedID)
		t.Fatalf("restore created double-active transitive chain: first=%+v third=%+v", first, thirdItem)
	}

	if n := governanceCount(t, st, `SELECT COUNT(*) FROM memory_items WHERE scope = ? AND status = ?`,
		scope, MemoryStatusActive); n != 1 {
		t.Fatalf("active memory rows in transitive chain = %d, want 1", n)
	}
	thirdItem, _ := st.GetMemoryItem(third.RelatedID)
	if thirdItem.Status != MemoryStatusDeleted {
		t.Fatalf("rejected transitive restore changed source status: %+v", thirdItem)
	}
}

func TestRestoreMemoryRejectsTransitiveActiveDescendantDoubleActive(t *testing.T) {
	st, _ := openGovernanceStore(t)
	scope := "qq:group:restore-transitive-descendant"
	const actor = "transitive-descendant-actor"

	firstID := saveGovernanceMemory(t, st, MemoryItemRecord{
		Scope: scope, Kind: MemoryKindFact, Content: "传递后继链第一版", Status: MemoryStatusActive,
	})
	second, err := st.CorrectMemory(sdk.MemoryGovernanceRequest{
		Scope: scope, TargetID: firstID, Content: "传递后继链第二版", ActorID: actor, Confirm: true,
	})
	if err != nil {
		t.Fatalf("setup second descendant: %v", err)
	}
	third, err := st.CorrectMemory(sdk.MemoryGovernanceRequest{
		Scope: scope, TargetID: second.RelatedID, Content: "传递后继链第三版", ActorID: actor, Confirm: true,
	})
	if err != nil {
		t.Fatalf("setup third descendant: %v", err)
	}

	_, err = st.RestoreMemory(sdk.MemoryTargetRequest{
		Scope: scope, TargetID: firstID, ActorID: actor, Confirm: true,
	})
	if err == nil {
		first, _ := st.GetMemoryItem(firstID)
		thirdItem, _ := st.GetMemoryItem(third.RelatedID)
		t.Fatalf("restore created double-active transitive descendant chain: first=%+v third=%+v", first, thirdItem)
	}

	if n := governanceCount(t, st, `SELECT COUNT(*) FROM memory_items WHERE scope = ? AND status = ?`,
		scope, MemoryStatusActive); n != 1 {
		t.Fatalf("active memory rows in transitive descendant chain = %d, want 1", n)
	}
	first, _ := st.GetMemoryItem(firstID)
	if first.Status != MemoryStatusSuperseded {
		t.Fatalf("rejected descendant-guard restore changed ancestor status: %+v", first)
	}
}

func TestSaveLearningItemAuditedRejectsCrossScopeWithoutCrossFlag(t *testing.T) {
	st, _ := openGovernanceStore(t)
	itemScope := "qq:group:save-item-scope"
	requestScope := "qq:group:save-request-scope"
	const actor = "save-cross-scope-actor"

	beforeAudits := governanceAuditCount(t, st)
	_, _, err := st.SaveLearningItemAudited(LearningItemRecord{
		Scope: itemScope, Kind: LearningKindSkill, Title: "跨 scope 自动抽取",
		Content: "未显式允许的跨 scope 学习写入", Confidence: 0.7, Status: LearningStatusActive,
	}, sdk.CognitiveAuditOptions{
		Action: "extract", Scope: requestScope, ActorID: actor, ActorIsAdmin: false, CrossScope: false,
	})
	governanceRequireErrorContains(t, err, "scope")
	if n := governanceCount(t, st, `SELECT COUNT(*) FROM learning_items WHERE scope = ?`, itemScope); n != 0 {
		t.Fatalf("rejected audited save inserted %d learning rows", n)
	}
	if got := governanceAuditCount(t, st); got != beforeAudits {
		t.Fatalf("rejected audited save wrote audits: before=%d after=%d", beforeAudits, got)
	}
}

func TestSetLearningStatusAuditedPersistsSourceMetadata(t *testing.T) {
	st, _ := openGovernanceStore(t)
	scope := "qq:group:status-source-audit"
	const actor = "status-source-auditor"

	id := saveGovernanceLearning(t, st, LearningItemRecord{
		Scope: scope, Kind: LearningKindExpression, Title: "带来源的审核",
		Content: "带来源的审核正文", Confidence: 0.75, Status: LearningStatusActive,
	})
	result, err := st.SetLearningStatusAudited(id, LearningStatusArchived, sdk.CognitiveAuditOptions{
		Action: "review", Scope: scope, ActorID: actor, Reason: "人工审核归档",
		SourceEventID: "evt-review-source", SourceMessageSeq: 17,
	})
	if err != nil {
		t.Fatalf("audited status archive: %v", err)
	}
	audits, err := st.ListCognitiveAudits(sdk.CognitiveAuditFilter{Scope: scope, TargetID: id, Limit: 10})
	if err != nil || len(audits) != 1 {
		t.Fatalf("status audit rows = %+v err=%v", audits, err)
	}
	audit := audits[0]
	if audit.ID != result.AuditID || audit.SourceEventID != "evt-review-source" || audit.SourceMessageSeq != 17 {
		t.Fatalf("status audit dropped source metadata: %+v", audit)
	}
}
