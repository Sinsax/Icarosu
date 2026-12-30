package store_test

import (
	"path/filepath"
	"sync"
	"testing"
	"time"

	"icarosu/internal/config"
	"icarosu/internal/store"
)

func TestLearningItemRepositoryValidationAndStatusErrors(t *testing.T) {
	st := openCognitiveTestStore(t)

	for _, item := range []store.LearningItemRecord{
		{Kind: "expression", Content: "缺少 scope"},
		{Scope: "qq:group:1", Content: "缺少 kind"},
		{Scope: "qq:group:1", Kind: "expression"},
	} {
		if _, err := st.SaveLearningItem(item); err == nil {
			t.Fatalf("expected validation error for %+v", item)
		}
	}
	if _, err := st.SaveLearningItem(store.LearningItemRecord{
		Scope: "qq:group:1", Kind: "expression", Content: "非法状态", Status: "bogus",
	}); err == nil {
		t.Fatal("expected invalid save status to fail")
	}
	id, err := st.SaveLearningItem(store.LearningItemRecord{
		Scope: "qq:group:1", Kind: "expression", Content: "状态规范化", Status: " ACTIVE ",
	})
	if err != nil {
		t.Fatalf("save normalized status: %v", err)
	}
	item, err := st.GetLearningItem(id)
	if err != nil || item.Status != store.LearningStatusActive {
		t.Fatalf("status was not normalized: item=%+v err=%v", item, err)
	}

	if err := st.UpdateLearningItem(store.LearningItemRecord{}); err == nil {
		t.Fatal("expected empty update id to fail")
	}
	item.Status = "invalid"
	if err := st.UpdateLearningItem(item); err == nil {
		t.Fatal("expected invalid update status to fail")
	}
	if err := st.SetLearningStatus("", store.LearningStatusActive); err == nil {
		t.Fatal("expected empty id to fail")
	}
	if err := st.SetLearningStatus(id, "invalid"); err == nil {
		t.Fatal("expected invalid status to fail")
	}
	if err := st.SetLearningStatus("missing", store.LearningStatusActive); err == nil {
		t.Fatal("expected missing item status update to fail")
	}
}

func TestLearningFeedbackStateMachine(t *testing.T) {
	st := openCognitiveTestStore(t)
	at := time.Date(2026, 5, 1, 10, 0, 0, 0, time.UTC)

	skillID, err := st.SaveLearningItem(store.LearningItemRecord{
		Scope: "qq:group:1", Kind: "skill", Title: "部署", Content: "先构建再检查",
		Trigger: "部署", Confidence: 0.5, Status: store.LearningStatusCandidate, CreatedAt: at,
	})
	if err != nil {
		t.Fatalf("save skill: %v", err)
	}
	first, err := st.RecordLearningFeedbackAt(skillID, true, at.Add(time.Minute), 0.5, 2)
	if err != nil {
		t.Fatalf("first feedback: %v", err)
	}
	if first.UseCount != 1 || first.SuccessCount != 1 || first.FailureCount != 0 ||
		first.Status != store.LearningStatusCandidate || first.Confidence != 0.6 ||
		!first.LastUsedAt.Equal(at.Add(time.Minute)) {
		t.Fatalf("unexpected first feedback: %+v", first)
	}
	second, err := st.RecordLearningFeedbackAt(skillID, true, at.Add(2*time.Minute), 0.5, 2)
	if err != nil {
		t.Fatalf("second feedback: %v", err)
	}
	if second.Status != store.LearningStatusActive || second.Confidence != 0.7 || second.SuccessCount != 2 {
		t.Fatalf("skill should promote after configured successes: %+v", second)
	}

	// 自定义晋升门槛必须生效。
	strictID, err := st.SaveLearningItem(store.LearningItemRecord{
		Scope: "qq:group:1", Kind: "skill", Content: "严格技能",
		Trigger: "严格", Confidence: 0.5, Status: store.LearningStatusCandidate, CreatedAt: at,
	})
	if err != nil {
		t.Fatalf("save strict skill: %v", err)
	}
	for i := 1; i <= 2; i++ {
		got, err := st.RecordLearningFeedbackAt(strictID, true, at.Add(time.Duration(i)*time.Minute), 0.5, 3)
		if err != nil || got.Status != store.LearningStatusCandidate {
			t.Fatalf("strict skill promoted too early at %d: item=%+v err=%v", i, got, err)
		}
	}
	strict, err := st.RecordLearningFeedbackAt(strictID, true, at.Add(3*time.Minute), 0.5, 3)
	if err != nil || strict.Status != store.LearningStatusActive || strict.Confidence != 0.8 {
		t.Fatalf("strict skill did not promote at third success: item=%+v err=%v", strict, err)
	}

	archiveID, err := st.SaveLearningItem(store.LearningItemRecord{
		Scope: "qq:group:1", Kind: "skill", Content: "容易失效的技能",
		Trigger: "失效", Confidence: 0.6, Status: store.LearningStatusActive, CreatedAt: at,
	})
	if err != nil {
		t.Fatalf("save archive skill: %v", err)
	}
	firstFailure, err := st.RecordLearningFeedbackAt(archiveID, false, at.Add(4*time.Minute), 0.5, 2)
	if err != nil || firstFailure.Status != store.LearningStatusActive || firstFailure.Confidence != 0.45 {
		t.Fatalf("first failure should only reduce confidence: item=%+v err=%v", firstFailure, err)
	}
	archived, err := st.RecordLearningFeedbackAt(archiveID, false, at.Add(5*time.Minute), 0.5, 2)
	if err != nil || archived.Status != store.LearningStatusArchived || archived.FailureCount != 2 {
		t.Fatalf("repeated low-confidence failure should archive: item=%+v err=%v", archived, err)
	}
	revived, err := st.RecordLearningFeedbackAt(archiveID, true, at.Add(6*time.Minute), 0.5, 2)
	if err != nil || revived.Status != store.LearningStatusArchived || revived.UseCount != 2 || revived.SuccessCount != 0 {
		t.Fatalf("feedback must not auto-revive archived item: item=%+v err=%v", revived, err)
	}

	pinnedID, err := st.SaveLearningItem(store.LearningItemRecord{
		Scope: "qq:group:1", Kind: "skill", Content: "置顶技能",
		Trigger: "置顶", Confidence: 0.5, Status: store.LearningStatusPinned, CreatedAt: at,
	})
	if err != nil {
		t.Fatalf("save pinned skill: %v", err)
	}
	pinned, err := st.RecordLearningFeedbackAt(pinnedID, false, at.Add(7*time.Minute), 0.8, 2)
	if err != nil {
		t.Fatalf("pinned feedback: %v", err)
	}
	for i := 0; i < 4; i++ {
		pinned, err = st.RecordLearningFeedbackAt(pinnedID, false, at.Add(time.Duration(8+i)*time.Minute), 0.8, 2)
		if err != nil {
			t.Fatalf("pinned feedback %d: %v", i, err)
		}
	}
	if pinned.Status != store.LearningStatusPinned || pinned.UseCount != 0 || pinned.FailureCount != 0 || pinned.Confidence != 0.5 {
		t.Fatalf("pinned item was not protected: %+v", pinned)
	}

	// upsert 不得让 archived 自动复活，也不得覆盖 pinned。
	if _, err := st.SaveLearningItem(store.LearningItemRecord{
		Scope: "qq:group:1", Kind: "skill", Content: "容易失效的技能",
		Confidence: 1, Status: store.LearningStatusActive,
	}); err != nil {
		t.Fatalf("upsert archived: %v", err)
	}
	archived, _ = st.GetLearningItem(archiveID)
	if archived.Status != store.LearningStatusArchived {
		t.Fatalf("archived item auto-revived on upsert: %+v", archived)
	}
	if _, err := st.SaveLearningItem(store.LearningItemRecord{
		Scope: "qq:group:1", Kind: "skill", Content: "置顶技能",
		Confidence: 1, Status: store.LearningStatusCandidate,
	}); err != nil {
		t.Fatalf("upsert pinned: %v", err)
	}
	pinned, _ = st.GetLearningItem(pinnedID)
	if pinned.Status != store.LearningStatusPinned {
		t.Fatalf("pinned item was overwritten on upsert: %+v", pinned)
	}
}

func TestLearningItemConcurrentIDsAndDedup(t *testing.T) {
	st := openCognitiveTestStore(t)

	const workers = 16
	ids := make([]string, workers)
	var wg sync.WaitGroup
	errs := make(chan error, workers)
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			id, err := st.SaveLearningItem(store.LearningItemRecord{
				Scope: "qq:group:concurrent", Kind: "expression",
				Content: "独立内容-" + string(rune('A'+i)),
			})
			if err != nil {
				errs <- err
				return
			}
			ids[i] = id
		}(i)
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Fatalf("concurrent unique save: %v", err)
	}
	seen := make(map[string]bool, workers)
	for _, id := range ids {
		if id == "" || seen[id] {
			t.Fatalf("duplicate or empty generated id: %v", ids)
		}
		seen[id] = true
	}
	all, err := st.ListLearningItems("qq:group:concurrent", "", workers*2)
	if err != nil || len(all) != workers {
		t.Fatalf("unique items = %d, err=%v", len(all), err)
	}

	dedupIDs := make([]string, workers)
	errs = make(chan error, workers)
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			id, err := st.SaveLearningItem(store.LearningItemRecord{
				Scope: "qq:group:concurrent", Kind: "jargon", Content: "并发去重条目",
			})
			if err != nil {
				errs <- err
				return
			}
			dedupIDs[i] = id
		}(i)
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Fatalf("concurrent dedup save: %v", err)
	}
	for _, id := range dedupIDs {
		if id != dedupIDs[0] {
			t.Fatalf("dedup returned different ids: %v", dedupIDs)
		}
	}
	all, err = st.ListLearningItems("qq:group:concurrent", "", 10)
	if err != nil {
		t.Fatalf("dedup list err=%v", err)
	}
	jargonCount := 0
	for _, item := range all {
		if item.Kind == "jargon" {
			jargonCount++
		}
	}
	if jargonCount != 1 {
		t.Fatalf("dedup jargon count = %d, items=%+v", jargonCount, all)
	}
}

func TestLearningItemFeedbackPersistsAcrossReopen(t *testing.T) {
	dsn := filepath.Join(t.TempDir(), "learning.db")
	st, err := store.Open(config.StoreConfig{Driver: "sqlite", DSN: dsn})
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	at := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)
	id, err := st.SaveLearningItem(store.LearningItemRecord{
		Scope: "qq:group:persist", Kind: "skill", Title: "发布", Content: "构建并发布",
		Trigger: "发布", ToolHints: []string{"shell", "deploy_check"}, Tags: []string{"ops"},
		Confidence: 0.6, Status: store.LearningStatusCandidate, CreatedAt: at,
	})
	if err != nil {
		t.Fatalf("save: %v", err)
	}
	if _, err := st.RecordLearningFeedbackAt(id, true, at.Add(time.Minute), 0.5, 1); err != nil {
		t.Fatalf("feedback: %v", err)
	}
	if err := st.Close(); err != nil {
		t.Fatalf("close: %v", err)
	}

	st, err = store.Open(config.StoreConfig{Driver: "sqlite", DSN: dsn})
	if err != nil {
		t.Fatalf("reopen: %v", err)
	}
	defer func() { _ = st.Close() }()
	got, err := st.GetLearningItem(id)
	if err != nil {
		t.Fatalf("get after reopen: %v", err)
	}
	if got.Status != store.LearningStatusActive || got.UseCount != 1 || got.SuccessCount != 1 ||
		got.Confidence != 0.7 || !got.LastUsedAt.Equal(at.Add(time.Minute)) ||
		len(got.ToolHints) != 2 || len(got.Tags) != 1 {
		t.Fatalf("persisted learning item mismatch: %+v", got)
	}
}

func TestLearningReviewQueryScopeStatusAndLimit(t *testing.T) {
	st := openCognitiveTestStore(t)
	at := time.Date(2026, 6, 2, 10, 0, 0, 0, time.UTC)
	records := []store.LearningItemRecord{
		{Scope: "qq:group:1", Kind: "skill", Content: "部署技能", Confidence: 0.6, Status: store.LearningStatusCandidate, CreatedAt: at},
		{Scope: "qq:group:2", Kind: "jargon", Content: "跨会话黑话", Confidence: 0.8, Status: store.LearningStatusActive, CreatedAt: at.Add(time.Minute)},
		{Scope: "qq:group:1", Kind: "jargon", Content: "本会话黑话", Confidence: 0.7, Status: store.LearningStatusActive, CreatedAt: at.Add(2 * time.Minute)},
	}
	for _, item := range records {
		if _, err := st.SaveLearningItem(item); err != nil {
			t.Fatalf("save learning item: %v", err)
		}
	}

	all, err := st.ListLearningItemsForReview("", "", 10)
	if err != nil {
		t.Fatalf("list all for review: %v", err)
	}
	if len(all) != 3 {
		t.Fatalf("review query without scope should cross scopes, got %+v", all)
	}
	strictEmpty, err := st.ListLearningItems("", "", 10)
	if err != nil {
		t.Fatalf("strict empty scope: %v", err)
	}
	if len(strictEmpty) != 0 {
		t.Fatalf("ordinary query with empty scope must not cross scopes, got %+v", strictEmpty)
	}

	active, err := st.ListLearningItemsForReview("", store.LearningStatusActive, 10)
	if err != nil || len(active) != 2 {
		t.Fatalf("review status filter: items=%+v err=%v", active, err)
	}
	for _, item := range active {
		if item.Status != store.LearningStatusActive {
			t.Fatalf("unexpected status in filtered result: %+v", item)
		}
	}
	scoped, err := st.ListLearningItemsForReview("qq:group:1", "", 10)
	if err != nil || len(scoped) != 2 {
		t.Fatalf("review scope filter: items=%+v err=%v", scoped, err)
	}
	for _, item := range scoped {
		if item.Scope != "qq:group:1" {
			t.Fatalf("scope filter leaked item: %+v", item)
		}
	}
	limited, err := st.ListLearningItemsForReview("", "", 1)
	if err != nil || len(limited) != 1 || limited[0].Confidence != 0.8 {
		t.Fatalf("review limit/order mismatch: items=%+v err=%v", limited, err)
	}
	if _, err := st.ListLearningItemsForReview("", "bogus", 10); err == nil {
		t.Fatal("review query must reject invalid status")
	}
}

func TestLearningItemWriteBoundaryRejectsNonLearningAndLegacyKinds(t *testing.T) {
	st := openCognitiveTestStore(t)
	invalidKinds := []string{
		"", " ", "fact", "preference", "episode", "profile",
		"style", "style_expression", "phrase", "meme",
		"slang", "term", "abbreviation", "procedure", "workflow",
		"knowledge", "pref", "prefer", "relationship", "relation", "person", "event", "summary",
		"unknown_kind",
	}
	for _, kind := range invalidKinds {
		if _, err := st.SaveLearningItem(store.LearningItemRecord{
			Scope: "qq:group:boundary", Kind: kind, Content: "非法学习类型保存",
		}); err == nil {
			t.Fatalf("SaveLearningItem accepted invalid kind %q", kind)
		}
	}

	canonical := make(map[string]string, 3)
	for _, kind := range []string{store.LearningKindExpression, store.LearningKindJargon, store.LearningKindSkill} {
		id, err := st.SaveLearningItem(store.LearningItemRecord{
			Scope: "qq:group:boundary", Kind: kind, Content: "规范学习类型-" + kind,
		})
		if err != nil {
			t.Fatalf("SaveLearningItem canonical kind %q: %v", kind, err)
		}
		canonical[kind] = id
		item, err := st.GetLearningItem(id)
		if err != nil {
			t.Fatalf("GetLearningItem canonical kind %q: %v", kind, err)
		}
		if item.Kind != kind {
			t.Fatalf("stored kind = %q, want %q", item.Kind, kind)
		}
	}

	original, err := st.GetLearningItem(canonical[store.LearningKindExpression])
	if err != nil {
		t.Fatalf("load canonical expression: %v", err)
	}
	for _, kind := range invalidKinds {
		updated := original
		updated.Kind = kind
		updated.Content = "非法更新不应落库"
		if err := st.UpdateLearningItem(updated); err == nil {
			t.Fatalf("UpdateLearningItem accepted invalid kind %q", kind)
		}
	}
	after, err := st.GetLearningItem(original.ID)
	if err != nil {
		t.Fatalf("reload expression after rejected updates: %v", err)
	}
	if after.Kind != original.Kind || after.Content != original.Content {
		t.Fatalf("rejected update mutated learning item: before=%+v after=%+v", original, after)
	}

	after.Kind = store.LearningKindSkill
	if err := st.UpdateLearningItem(after); err != nil {
		t.Fatalf("UpdateLearningItem canonical kind change: %v", err)
	}
	changed, err := st.GetLearningItem(original.ID)
	if err != nil || changed.Kind != store.LearningKindSkill {
		t.Fatalf("canonical kind update was not persisted: item=%+v err=%v", changed, err)
	}
}
