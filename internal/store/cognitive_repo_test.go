package store_test

import (
	"database/sql"
	"path/filepath"
	"reflect"
	"testing"
	"time"

	"icarosu/internal/config"
	"icarosu/internal/store"

	_ "modernc.org/sqlite"
)

func openCognitiveTestStore(t *testing.T) *store.Store {
	t.Helper()
	st, err := store.Open(config.StoreConfig{
		Driver: "sqlite",
		DSN:    filepath.Join(t.TempDir(), "cognitive.db"),
	})
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })
	return st
}

func TestConversationRepositoryRoundTrip(t *testing.T) {
	st := openCognitiveTestStore(t)
	const conv = "qq:group:100"
	base := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)

	seq1, err := st.AppendConversationMessage(store.ConversationMessageRecord{
		ConversationID: conv, EventID: "evt-1", ActorID: "u1", ActorName: "小明",
		Role: "user", Content: "第一条", CreatedAt: base,
	})
	if err != nil {
		t.Fatalf("append first: %v", err)
	}
	replaySeq, err := st.AppendConversationMessage(store.ConversationMessageRecord{
		ConversationID: conv, EventID: "evt-1", ActorID: "u1", ActorName: "小明",
		Role: "user", Content: "重放不应覆盖", CreatedAt: base.Add(time.Minute),
	})
	if err != nil {
		t.Fatalf("replay: %v", err)
	}
	if replaySeq != seq1 {
		t.Fatalf("replay seq = %d, want %d", replaySeq, seq1)
	}

	seq2, err := st.AppendConversationMessage(store.ConversationMessageRecord{
		ConversationID: conv, EventID: "evt-1", ActorID: "assistant", ActorName: "助手",
		Role: "assistant", Content: "第一条回复", CreatedAt: base.Add(time.Second),
	})
	if err != nil {
		t.Fatalf("append same event other role: %v", err)
	}
	if seq2 <= seq1 {
		t.Fatalf("assistant seq = %d, want > %d", seq2, seq1)
	}
	seq3, err := st.AppendConversationMessage(store.ConversationMessageRecord{
		ConversationID: conv, EventID: "evt-2", ActorID: "u2", ActorName: "小红",
		Role: "user", Content: "第二条", CreatedAt: base.Add(2 * time.Second),
	})
	if err != nil {
		t.Fatalf("append second user: %v", err)
	}
	seq4, err := st.AppendConversationMessage(store.ConversationMessageRecord{
		ConversationID: conv, ActorID: "assistant", ActorName: "助手",
		Role: "assistant", Content: "无 event 的归档", CreatedAt: base.Add(3 * time.Second),
	})
	if err != nil {
		t.Fatalf("append empty event: %v", err)
	}
	if seq4 <= seq3 {
		t.Fatalf("empty-event seq = %d, want > %d", seq4, seq3)
	}

	all, err := st.ListConversationMessages(conv)
	if err != nil {
		t.Fatalf("list all: %v", err)
	}
	if len(all) != 4 {
		t.Fatalf("all messages = %d, want 4: %+v", len(all), all)
	}
	if all[0].Content != "第一条" {
		t.Fatalf("replay overwrote content: %q", all[0].Content)
	}
	if all[0].Seq != seq1 || all[1].Seq != seq2 || all[2].Seq != seq3 || all[3].Seq != seq4 {
		t.Fatalf("unexpected seq order: %+v", all)
	}

	recent, err := st.ListRecentConversationMessages(conv, 2)
	if err != nil {
		t.Fatalf("list recent: %v", err)
	}
	if len(recent) != 2 || recent[0].Seq != seq3 || recent[1].Seq != seq4 {
		t.Fatalf("recent is not latest in ascending order: %+v", recent)
	}
	after, err := st.ListConversationMessagesAfter(conv, uint64(seq2), 10)
	if err != nil {
		t.Fatalf("list after: %v", err)
	}
	if len(after) != 2 || after[0].Seq != seq3 || after[1].Seq != seq4 {
		t.Fatalf("after watermark mismatch: %+v", after)
	}

	missing, err := st.GetConversationState(conv)
	if err != nil {
		t.Fatalf("get missing state: %v", err)
	}
	if !reflect.DeepEqual(missing, store.ConversationStateRecord{}) {
		t.Fatalf("missing state = %+v, want zero", missing)
	}
	stateAt := base.Add(5 * time.Second)
	if err := st.SaveConversationState(store.ConversationStateRecord{
		ConversationID: conv, Kind: "group", Summary: "较早的总结", SummaryUpTo: uint64(seq3), UpdatedAt: stateAt,
	}); err != nil {
		t.Fatalf("save state: %v", err)
	}
	if err := st.SaveConversationState(store.ConversationStateRecord{
		ConversationID: conv, Kind: "group", Summary: "更新后的总结", SummaryUpTo: uint64(seq4), UpdatedAt: stateAt.Add(time.Second),
	}); err != nil {
		t.Fatalf("update state: %v", err)
	}
	state, err := st.GetConversationState(conv)
	if err != nil {
		t.Fatalf("get state: %v", err)
	}
	if state.Summary != "更新后的总结" || state.SummaryUpTo != uint64(seq4) || state.Kind != "group" {
		t.Fatalf("unexpected state: %+v", state)
	}
}

func TestToolUsageRepository(t *testing.T) {
	st := openCognitiveTestStore(t)
	const scope = "qq:group:100"
	t1 := time.Date(2026, 2, 1, 10, 0, 0, 0, time.UTC)
	t2 := t1.Add(time.Minute)
	t3 := t1.Add(2 * time.Minute)

	if _, err := st.ListToolUsage(scope, 0); err != nil {
		t.Fatalf("empty list: %v", err)
	}
	if err := st.RecordToolUsage(scope, "meme", true, t1); err != nil {
		t.Fatalf("record success: %v", err)
	}
	if err := st.RecordToolUsage(scope, "meme", false, t2); err != nil {
		t.Fatalf("record failure: %v", err)
	}
	if err := st.RecordToolUsage(scope, "meme", true, t3); err != nil {
		t.Fatalf("record second success: %v", err)
	}
	if err := st.RecordToolUsage(scope, "time", true, t2); err != nil {
		t.Fatalf("record other tool: %v", err)
	}
	if err := st.RecordToolUsage("qq:group:200", "meme", false, t3); err != nil {
		t.Fatalf("record other scope: %v", err)
	}

	items, err := st.ListToolUsage(scope, 10)
	if err != nil {
		t.Fatalf("list: %v", err)
	}
	if len(items) != 2 || items[0].Tool != "meme" {
		t.Fatalf("unexpected order: %+v", items)
	}
	meme := items[0]
	if meme.UseCount != 3 || meme.SuccessCount != 2 || meme.FailureCount != 1 {
		t.Fatalf("unexpected counters: %+v", meme)
	}
	if !meme.LastUsedAt.Equal(t3) {
		t.Fatalf("last used = %v, want %v", meme.LastUsedAt, t3)
	}
	if err := st.RecordToolUsage("", "meme", true, t3); err == nil {
		t.Fatal("expected empty scope error")
	}
}

func TestEmotionRepository(t *testing.T) {
	st := openCognitiveTestStore(t)
	const conv = "qq:private:42"
	missing, err := st.LoadEmotionState(conv)
	if err != nil {
		t.Fatalf("load missing: %v", err)
	}
	if !reflect.DeepEqual(missing, store.EmotionStateRecord{}) {
		t.Fatalf("missing emotion = %+v", missing)
	}
	at := time.Date(2026, 3, 1, 10, 0, 0, 0, time.UTC)
	if err := st.SaveEmotionState(store.EmotionStateRecord{
		ConversationID: conv, Valence: 0.4, Arousal: 0.7, Dominance: 0.2,
		Intensity: 0.8, Label: "兴奋", UpdatedAt: at,
	}); err != nil {
		t.Fatalf("save emotion: %v", err)
	}
	if err := st.SaveEmotionState(store.EmotionStateRecord{
		ConversationID: conv, Valence: -0.2, Arousal: 0.3, Dominance: -0.1,
		Intensity: 0.4, Label: "低落", UpdatedAt: at.Add(time.Minute),
	}); err != nil {
		t.Fatalf("update emotion: %v", err)
	}
	got, err := st.LoadEmotionState(conv)
	if err != nil {
		t.Fatalf("load emotion: %v", err)
	}
	if got.Label != "低落" || got.Valence != -0.2 || got.Intensity != 0.4 {
		t.Fatalf("unexpected emotion: %+v", got)
	}
}

func TestLearningItemRepositoryLifecycle(t *testing.T) {
	st := openCognitiveTestStore(t)
	const scope = "qq:group:100"
	at := time.Date(2026, 4, 1, 9, 0, 0, 0, time.UTC)

	id1, err := st.SaveLearningItem(store.LearningItemRecord{
		Scope: scope, Kind: "skill", Title: "旧标题", Content: "遇到报错先看日志",
		Trigger: "报错", ToolHints: []string{"log"}, Tags: []string{"debug"},
		Confidence: 0.5, Status: "candidate", CreatedAt: at,
	})
	if err != nil {
		t.Fatalf("save learning: %v", err)
	}
	id2, err := st.SaveLearningItem(store.LearningItemRecord{
		Scope: scope, Kind: "skill", Title: "新标题", Content: "遇到报错先看日志",
		Trigger: "出错时", ToolHints: []string{"log", "shell"}, Tags: []string{"debug", "ops"},
		Confidence: 0.85, Status: "active", CreatedAt: at.Add(time.Minute),
	})
	if err != nil {
		t.Fatalf("upsert learning: %v", err)
	}
	if id1 != id2 {
		t.Fatalf("dedup ids differ: %q vs %q", id1, id2)
	}
	item, err := st.GetLearningItem(id1)
	if err != nil {
		t.Fatalf("get: %v", err)
	}
	if item.Title != "新标题" || item.Trigger != "出错时" || item.Confidence != 0.85 || item.Status != "active" {
		t.Fatalf("upsert did not merge metadata: %+v", item)
	}
	if !reflect.DeepEqual(item.ToolHints, []string{"log", "shell"}) || !reflect.DeepEqual(item.Tags, []string{"debug", "ops"}) {
		t.Fatalf("upsert did not merge slices: %+v", item)
	}

	if _, err := st.SaveLearningItem(store.LearningItemRecord{
		Scope: scope, Kind: "skill", Title: "置顶标题", Content: "遇到报错先看日志",
		Confidence: 0.9, Status: "pinned", CreatedAt: at.Add(2 * time.Minute),
	}); err != nil {
		t.Fatalf("pin learning: %v", err)
	}
	if _, err := st.SaveLearningItem(store.LearningItemRecord{
		Scope: scope, Kind: "skill", Title: "自动覆盖尝试", Content: "遇到报错先看日志",
		Confidence: 1, Status: "candidate", CreatedAt: at.Add(3 * time.Minute),
	}); err != nil {
		t.Fatalf("candidate duplicate: %v", err)
	}
	item, _ = st.GetLearningItem(id1)
	if item.Status != "pinned" || item.Confidence != 0.9 {
		t.Fatalf("pinned item was overwritten: %+v", item)
	}

	item.UseCount, item.SuccessCount, item.FailureCount, item.LastUsedAt = 3, 2, 1, at.Add(4*time.Minute)
	item.Status = "archived"
	item.Confidence = 2
	if err := st.UpdateLearningItem(item); err == nil {
		t.Fatal("ordinary UpdateLearningItem must not modify pinned item")
	}
	item, _ = st.GetLearningItem(id1)
	if item.Status != "pinned" || item.Confidence != 0.9 || item.UseCount != 0 || item.SuccessCount != 0 || item.FailureCount != 0 {
		t.Fatalf("pinned item mutated by rejected update: %+v", item)
	}
	if err := st.SetLearningStatus(id1, "archived"); err != nil {
		t.Fatalf("explicit pinned->archived status change: %v", err)
	}

	otherID, err := st.SaveLearningItem(store.LearningItemRecord{
		Scope: scope, Kind: "expression", Title: "口癖", Content: "好耶", Confidence: 0.6, Status: "candidate",
	})
	if err != nil || otherID == id1 {
		t.Fatalf("save other kind: id=%q err=%v", otherID, err)
	}
	candidate, _ := st.GetLearningItem(otherID)
	candidate.UseCount, candidate.SuccessCount, candidate.FailureCount, candidate.LastUsedAt = 3, 2, 1, at.Add(4*time.Minute)
	candidate.Status = "active"
	candidate.Confidence = 2 // repository contract clamps to [0,1]
	if err := st.UpdateLearningItem(candidate); err != nil {
		t.Fatalf("update candidate metadata: %v", err)
	}
	candidate, _ = st.GetLearningItem(otherID)
	if candidate.UseCount != 3 || candidate.SuccessCount != 2 || candidate.FailureCount != 1 || candidate.Status != "candidate" || candidate.Confidence != 1 {
		t.Fatalf("unexpected updated candidate item: %+v", candidate)
	}
	if !candidate.LastUsedAt.Equal(at.Add(4 * time.Minute)) {
		t.Fatalf("last used mismatch: %v", candidate.LastUsedAt)
	}
	if _, err := st.SaveLearningItem(store.LearningItemRecord{
		Scope: "qq:group:200", Kind: "skill", Content: "遇到报错先看日志", Status: "candidate",
	}); err != nil {
		t.Fatalf("save other scope: %v", err)
	}
	archived, err := st.ListLearningItems(scope, "archived", 10)
	if err != nil || len(archived) != 1 || archived[0].ID != id1 {
		t.Fatalf("archived list = %+v err=%v", archived, err)
	}
	all, err := st.ListAllLearningItems(scope)
	if err != nil || len(all) != 2 {
		t.Fatalf("all learning = %+v err=%v", all, err)
	}
	if missing, err := st.GetLearningItem("missing"); err != nil || !reflect.DeepEqual(missing, store.LearningItemRecord{}) {
		t.Fatalf("missing learning = %+v err=%v", missing, err)
	}
	if err := st.SetLearningStatus(id1, "active"); err != nil {
		t.Fatalf("set status: %v", err)
	}
	item, _ = st.GetLearningItem(id1)
	if item.Status != "active" {
		t.Fatalf("status = %q", item.Status)
	}
}

func TestMemoryItemRepositoryLifecycle(t *testing.T) {
	st := openCognitiveTestStore(t)
	const scope = "qq:group:100"
	at := time.Date(2026, 5, 1, 8, 0, 0, 0, time.UTC)

	id, err := st.SaveMemoryItem(store.MemoryItemRecord{
		Scope: scope, Kind: "preference", Content: "小明喜欢喝奶茶", Tags: []string{"小明", "饮品"},
		Source: "explicit", Confidence: 0.9, Strength: 1.8, EmotionalSalience: 0.2, CreatedAt: at,
	})
	if err != nil {
		t.Fatalf("save memory: %v", err)
	}
	dup, err := st.SaveMemoryItem(store.MemoryItemRecord{
		Scope: scope, Kind: "fact", Content: "小明喜欢喝奶茶", Confidence: 1, Strength: 2,
	})
	if err != nil || dup != id {
		t.Fatalf("duplicate id=%q want %q err=%v", dup, id, err)
	}
	got, err := st.GetMemoryItem(id)
	if err != nil {
		t.Fatalf("get: %v", err)
	}
	if got.Kind != "preference" || got.Strength != 1.8 || !reflect.DeepEqual(got.Tags, []string{"小明", "饮品"}) {
		t.Fatalf("duplicate overwrote memory: %+v", got)
	}

	found, err := st.FindMemoryItems(scope, "奶茶", "preference", 5)
	if err != nil || len(found) != 1 || found[0].ID != id {
		t.Fatalf("find = %+v err=%v", found, err)
	}
	if err := st.RecordMemoryFeedback(id, true, 0.8, 2); err != nil {
		t.Fatalf("success feedback: %v", err)
	}
	got, _ = st.GetMemoryItem(id)
	if got.UseCount != 1 || got.SuccessCount != 1 || got.FailureCount != 0 || got.Strength != 2 || got.EmotionalSalience != 1 || got.LastUsedAt.IsZero() {
		t.Fatalf("success feedback mismatch: %+v", got)
	}
	if err := st.RecordMemoryFeedback(id, false, -10, -10); err != nil {
		t.Fatalf("failure feedback: %v", err)
	}
	got, _ = st.GetMemoryItem(id)
	if got.UseCount != 2 || got.SuccessCount != 1 || got.FailureCount != 1 || got.Strength != 0 || got.EmotionalSalience != 0 {
		t.Fatalf("failure feedback mismatch: %+v", got)
	}

	all, err := st.ListAllMemoryItems(scope)
	if err != nil || len(all) != 1 {
		t.Fatalf("list all = %+v err=%v", all, err)
	}
	if missing, err := st.GetMemoryItem("missing"); err != nil || !reflect.DeepEqual(missing, store.MemoryItemRecord{}) {
		t.Fatalf("missing memory = %+v err=%v", missing, err)
	}
	if err := st.DeleteMemoryItem(id); err != nil {
		t.Fatalf("delete: %v", err)
	}
	all, _ = st.ListAllMemoryItems(scope)
	if len(all) != 0 {
		t.Fatalf("deleted memory still present: %+v", all)
	}
}

func createLegacyV5DB(t *testing.T, dsn string, includeMemory, includeLearning bool) {
	t.Helper()
	db, err := sql.Open("sqlite", "file:"+dsn)
	if err != nil {
		t.Fatalf("open raw legacy db: %v", err)
	}
	defer func() { _ = db.Close() }()
	stmts := []string{
		`CREATE TABLE schema_version (version INTEGER NOT NULL)`,
		`INSERT INTO schema_version (version) VALUES (1),(2),(3),(4),(5)`,
	}
	if includeMemory {
		stmts = append(stmts,
			`CREATE TABLE memory_items (
				id TEXT PRIMARY KEY, scope TEXT NOT NULL, kind TEXT NOT NULL, content TEXT NOT NULL,
				tags TEXT NOT NULL DEFAULT '[]', source TEXT NOT NULL DEFAULT '',
				confidence REAL NOT NULL DEFAULT 0, strength REAL NOT NULL DEFAULT 1,
				use_count INTEGER NOT NULL DEFAULT 0, success_count INTEGER NOT NULL DEFAULT 0,
				failure_count INTEGER NOT NULL DEFAULT 0, emotional_salience REAL NOT NULL DEFAULT 0,
				last_used_at DATETIME, created_at DATETIME NOT NULL
			)`,
			`INSERT INTO memory_items (id, scope, kind, content, created_at) VALUES
				('mem_old_1', 'qq:group:1', 'fact', '旧记忆', '2025-01-01T00:00:00Z'),
				('mem_old_dup', 'qq:group:1', 'fact', '旧记忆', '2025-01-02T00:00:00Z'),
				('mem_old_2', 'qq:group:1', 'preference', '另一条旧记忆', '2025-01-03T00:00:00Z')`,
		)
	}
	if includeLearning {
		stmts = append(stmts,
			`CREATE TABLE learning_items (
				id TEXT PRIMARY KEY, scope TEXT NOT NULL, kind TEXT NOT NULL, title TEXT NOT NULL,
				content TEXT NOT NULL, trigger TEXT NOT NULL DEFAULT '', tool_hints TEXT NOT NULL DEFAULT '[]',
				tags TEXT NOT NULL DEFAULT '[]', confidence REAL NOT NULL DEFAULT 0,
				status TEXT NOT NULL DEFAULT 'candidate', use_count INTEGER NOT NULL DEFAULT 0,
				success_count INTEGER NOT NULL DEFAULT 0, failure_count INTEGER NOT NULL DEFAULT 0,
				last_used_at DATETIME, created_at DATETIME NOT NULL
			)`,
			`INSERT INTO learning_items (id, scope, kind, title, content, confidence, status, created_at) VALUES
				('learn_old_1', 'qq:group:1', 'skill', '旧技能', '查看日志', 0.7, 'active', '2025-01-01T00:00:00Z'),
				('learn_old_dup', 'qq:group:1', 'skill', '重复技能', '查看日志', 0.9, 'candidate', '2025-01-02T00:00:00Z'),
				('learn_old_2', 'qq:group:1', 'jargon', '旧黑话', '开盒', 0.8, 'active', '2025-01-03T00:00:00Z')`,
		)
	}
	for _, stmt := range stmts {
		if _, err := db.Exec(stmt); err != nil {
			t.Fatalf("setup legacy db: %v", err)
		}
	}
}

func assertMigratedSchemaObjects(t *testing.T, dsn string) {
	t.Helper()
	db, err := sql.Open("sqlite", "file:"+dsn)
	if err != nil {
		t.Fatalf("open migrated raw db: %v", err)
	}
	defer func() { _ = db.Close() }()
	for _, want := range []string{
		"conversation_messages", "conversation_states", "tool_usage", "emotion_states",
		"memory_items", "learning_items", "memory_items_fts",
	} {
		var count int
		if err := db.QueryRow(`SELECT COUNT(*) FROM sqlite_master WHERE type='table' AND name=?`, want).Scan(&count); err != nil || count != 1 {
			t.Fatalf("v7 table %q count=%d err=%v", want, count, err)
		}
	}
	for _, want := range []string{
		"idx_conversation_messages_conv_seq", "idx_conversation_messages_event_role",
		"idx_tool_usage_scope_last", "idx_memory_items_scope_content",
		"idx_learning_items_scope_kind_content",
		"idx_memory_items_recall", "idx_memory_items_observed",
	} {
		var count int
		if err := db.QueryRow(`SELECT COUNT(*) FROM sqlite_master WHERE type='index' AND name=?`, want).Scan(&count); err != nil || count != 1 {
			t.Fatalf("index %q count=%d err=%v", want, count, err)
		}
	}
	for _, want := range []string{"memory_items_fts_ai", "memory_items_fts_ad", "memory_items_fts_au"} {
		var count int
		if err := db.QueryRow(`SELECT COUNT(*) FROM sqlite_master WHERE type='trigger' AND name=?`, want).Scan(&count); err != nil || count != 1 {
			t.Fatalf("trigger %q count=%d err=%v", want, count, err)
		}
	}
}

func TestMigrationV5ToV7PreservesDataAndEnforcesDeduplication(t *testing.T) {
	dsn := filepath.Join(t.TempDir(), "v5.db")
	createLegacyV5DB(t, dsn, true, true)

	st, err := store.Open(config.StoreConfig{Driver: "sqlite", DSN: dsn})
	if err != nil {
		t.Fatalf("migrate v5: %v", err)
	}
	memories, err := st.ListAllMemoryItems("qq:group:1")
	if err != nil {
		t.Fatalf("list migrated memories: %v", err)
	}
	if len(memories) != 2 || memories[0].Content == "" || memories[1].Content == "" {
		t.Fatalf("legacy memory data wrong: %+v", memories)
	}
	learned, err := st.ListAllLearningItems("qq:group:1")
	if err != nil {
		t.Fatalf("list migrated learning: %v", err)
	}
	if len(learned) != 2 {
		t.Fatalf("duplicate legacy learning not cleaned: %+v", learned)
	}
	if report := st.Report(t.Context()); report.Details["schema_version"] != 9 {
		t.Fatalf("schema version = %+v", report.Details)
	}

	// 迁移后的唯一约束必须真实生效，而不只是应用层去重。
	db, err := sql.Open("sqlite", "file:"+dsn)
	if err != nil {
		t.Fatalf("open raw migrated db: %v", err)
	}
	defer func() { _ = db.Close() }()
	if _, err := db.Exec(`INSERT INTO learning_items (id, scope, kind, title, content, created_at)
		VALUES ('dup', 'qq:group:1', 'skill', 'x', '查看日志', '2026-01-01T00:00:00Z')`); err == nil {
		t.Fatal("expected learning unique constraint violation")
	}
	if _, err := db.Exec(`INSERT INTO memory_items (id, scope, kind, content, created_at)
		VALUES ('dup', 'qq:group:1', 'fact', '旧记忆', '2026-01-01T00:00:00Z')`); err == nil {
		t.Fatal("expected memory unique constraint violation")
	}
	_ = st.Close()
	assertMigratedSchemaObjects(t, dsn)
}

func TestMigrationV6ToV7CleansDuplicateLearning(t *testing.T) {
	dsn := filepath.Join(t.TempDir(), "v6.db")
	createLegacyV5DB(t, dsn, true, true)
	db, err := sql.Open("sqlite", "file:"+dsn)
	if err != nil {
		t.Fatalf("open raw v6 db: %v", err)
	}
	if _, err := db.Exec(`INSERT INTO schema_version (version) VALUES (6)`); err != nil {
		t.Fatalf("mark v6: %v", err)
	}
	if _, err := db.Exec(`CREATE UNIQUE INDEX idx_memory_items_scope_content ON memory_items(scope, content)`); err != nil {
		// 旧数据本身有重复；先清理再建索引，模拟已经完整执行 v6 的数据库。
		if _, err := db.Exec(`DELETE FROM memory_items WHERE rowid NOT IN (SELECT MIN(rowid) FROM memory_items GROUP BY scope, content)`); err != nil {
			t.Fatalf("clean v6 memory: %v", err)
		}
		if _, err := db.Exec(`CREATE UNIQUE INDEX idx_memory_items_scope_content ON memory_items(scope, content)`); err != nil {
			t.Fatalf("create v6 memory index: %v", err)
		}
	}
	_ = db.Close()

	st, err := store.Open(config.StoreConfig{Driver: "sqlite", DSN: dsn})
	if err != nil {
		t.Fatalf("migrate v6: %v", err)
	}
	defer func() { _ = st.Close() }()
	learned, err := st.ListAllLearningItems("qq:group:1")
	if err != nil {
		t.Fatalf("list learning: %v", err)
	}
	if len(learned) != 2 {
		t.Fatalf("v6->v7 did not clean learning duplicates: %+v", learned)
	}
	if report := st.Report(t.Context()); report.Details["schema_version"] != 9 {
		t.Fatalf("schema version = %+v", report.Details)
	}
}

func TestMigrationHandlesPartialV5Database(t *testing.T) {
	dsn := filepath.Join(t.TempDir(), "partial-v5.db")
	createLegacyV5DB(t, dsn, false, false)

	st, err := store.Open(config.StoreConfig{Driver: "sqlite", DSN: dsn})
	if err != nil {
		t.Fatalf("migrate partial v5: %v", err)
	}
	id, err := st.SaveMemoryItem(store.MemoryItemRecord{Scope: "qq:group:9", Content: "迁移后可写"})
	if err != nil || id == "" {
		t.Fatalf("save memory after partial migration: id=%q err=%v", id, err)
	}
	lid, err := st.SaveLearningItem(store.LearningItemRecord{Scope: "qq:group:9", Kind: "skill", Content: "可写技能"})
	if err != nil || lid == "" {
		t.Fatalf("save learning after partial migration: id=%q err=%v", lid, err)
	}
	if err := st.SaveEmotionState(store.EmotionStateRecord{ConversationID: "qq:group:9", Label: "平静"}); err != nil {
		t.Fatalf("save emotion after partial migration: %v", err)
	}
	if err := st.RecordToolUsage("qq:group:9", "time", true, time.Now()); err != nil {
		t.Fatalf("save tool usage after partial migration: %v", err)
	}
	report := st.Report(t.Context())
	if report.Details["schema_version"] != 9 {
		t.Fatalf("schema version = %+v", report.Details)
	}
	_ = st.Close()
	assertMigratedSchemaObjects(t, dsn)
}

func TestMigrationRejectsFutureSchemaVersion(t *testing.T) {
	dsn := filepath.Join(t.TempDir(), "future.db")
	db, err := sql.Open("sqlite", "file:"+dsn)
	if err != nil {
		t.Fatalf("open raw: %v", err)
	}
	if _, err := db.Exec(`CREATE TABLE schema_version (version INTEGER NOT NULL)`); err != nil {
		t.Fatalf("create schema_version: %v", err)
	}
	if _, err := db.Exec(`INSERT INTO schema_version (version) VALUES (99)`); err != nil {
		t.Fatalf("insert future version: %v", err)
	}
	_ = db.Close()
	if _, err := store.Open(config.StoreConfig{Driver: "sqlite", DSN: dsn}); err == nil {
		t.Fatal("expected future schema version to be rejected")
	}
}
