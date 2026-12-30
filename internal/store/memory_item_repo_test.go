package store_test

import (
	"database/sql"
	"fmt"
	"path/filepath"
	"sync"
	"testing"

	"icarosu/internal/config"
	"icarosu/internal/store"

	_ "modernc.org/sqlite"
)

func TestSaveMemoryItemDeduplicatesByScopeAndContent(t *testing.T) {
	st, err := store.Open(config.StoreConfig{Driver: "sqlite", DSN: filepath.Join(t.TempDir(), "bot.db")})
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer func() { _ = st.Close() }()

	id1, err := st.SaveMemoryItem(store.MemoryItemRecord{Scope: "qq:group:100", Kind: "fact", Content: "小明喜欢喝奶茶"})
	if err != nil {
		t.Fatalf("first save: %v", err)
	}
	id2, err := st.SaveMemoryItem(store.MemoryItemRecord{Scope: "qq:group:100", Kind: "preference", Content: "小明喜欢喝奶茶"})
	if err != nil {
		t.Fatalf("duplicate save: %v", err)
	}
	if id1 != id2 {
		t.Fatalf("expected same id for duplicate content, got %q and %q", id1, id2)
	}
	items, err := st.ListMemoryItems("qq:group:100", 10)
	if err != nil {
		t.Fatalf("ListMemoryItems: %v", err)
	}
	if len(items) != 1 || items[0].Kind != "fact" {
		t.Fatalf("duplicate should not be inserted: %+v", items)
	}

	// 不同 scope 的同内容记忆相互独立。
	id3, err := st.SaveMemoryItem(store.MemoryItemRecord{Scope: "qq:group:200", Kind: "fact", Content: "小明喜欢喝奶茶"})
	if err != nil {
		t.Fatalf("save other scope: %v", err)
	}
	if id3 == id1 {
		t.Fatalf("different scope should get distinct id")
	}
}

func TestSaveMemoryItemConcurrentAutoIDsRemainUnique(t *testing.T) {
	st, err := store.Open(config.StoreConfig{Driver: "sqlite", DSN: filepath.Join(t.TempDir(), "concurrent.db")})
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer func() { _ = st.Close() }()

	const writers = 64
	ids := make(chan string, writers)
	errs := make(chan error, writers)
	var wg sync.WaitGroup
	for i := 0; i < writers; i++ {
		i := i
		wg.Add(1)
		go func() {
			defer wg.Done()
			id, err := st.SaveMemoryItem(store.MemoryItemRecord{
				Scope:   "qq:group:concurrent",
				Kind:    store.MemoryKindFact,
				Content: fmt.Sprintf("并发自动编号-%d", i),
			})
			if err != nil {
				errs <- err
				return
			}
			ids <- id
		}()
	}
	wg.Wait()
	close(ids)
	close(errs)
	for err := range errs {
		t.Fatalf("concurrent save: %v", err)
	}
	seen := make(map[string]struct{}, writers)
	for id := range ids {
		if id == "" {
			t.Fatal("concurrent save returned an empty id")
		}
		if _, exists := seen[id]; exists {
			t.Fatalf("duplicate auto-generated memory id %q", id)
		}
		seen[id] = struct{}{}
	}
	if len(seen) != writers {
		t.Fatalf("unique ids = %d, want %d", len(seen), writers)
	}
}

func TestMigrationV6RemovesDuplicateMemoryItems(t *testing.T) {
	dir := t.TempDir()
	dsn := filepath.Join(dir, "legacy.db")
	db, err := sql.Open("sqlite", "file:"+dsn)
	if err != nil {
		t.Fatalf("open raw db: %v", err)
	}
	stmts := []string{
		`CREATE TABLE schema_version (version INTEGER NOT NULL)`,
		`CREATE TABLE memory_items (
			id TEXT PRIMARY KEY,
			scope TEXT NOT NULL,
			kind TEXT NOT NULL,
			content TEXT NOT NULL,
			tags TEXT NOT NULL DEFAULT '[]',
			source TEXT NOT NULL DEFAULT '',
			confidence REAL NOT NULL DEFAULT 0,
			strength REAL NOT NULL DEFAULT 1,
			use_count INTEGER NOT NULL DEFAULT 0,
			success_count INTEGER NOT NULL DEFAULT 0,
			failure_count INTEGER NOT NULL DEFAULT 0,
			emotional_salience REAL NOT NULL DEFAULT 0,
			last_used_at DATETIME,
			created_at DATETIME NOT NULL
		)`,
		`INSERT INTO schema_version (version) VALUES (1),(2),(3),(4),(5)`,
		`INSERT INTO memory_items (id, scope, kind, content, created_at) VALUES
			('m1', 'qq:group:1', 'fact', '重复内容', '2026-01-01T00:00:00Z'),
			('m2', 'qq:group:1', 'fact', '重复内容', '2026-01-02T00:00:00Z'),
			('m3', 'qq:group:1', 'fact', '另一条', '2026-01-03T00:00:00Z')`,
	}
	for _, stmt := range stmts {
		if _, err := db.Exec(stmt); err != nil {
			t.Fatalf("setup legacy db: %v", err)
		}
	}
	_ = db.Close()

	st, err := store.Open(config.StoreConfig{Driver: "sqlite", DSN: dsn})
	if err != nil {
		t.Fatalf("Open migrated store: %v", err)
	}
	defer func() { _ = st.Close() }()
	items, err := st.ListMemoryItems("qq:group:1", 10)
	if err != nil {
		t.Fatalf("ListMemoryItems: %v", err)
	}
	if len(items) != 2 {
		t.Fatalf("expected duplicates removed, got %+v", items)
	}
	report := st.Report(t.Context())
	if report.Details["schema_version"] != 9 {
		t.Fatalf("expected schema version 9, got %+v", report.Details)
	}
	// 迁移后再次写入同内容应去重。
	if _, err := st.SaveMemoryItem(store.MemoryItemRecord{Scope: "qq:group:1", Content: "重复内容"}); err != nil {
		t.Fatalf("save after migration: %v", err)
	}
	items, _ = st.ListMemoryItems("qq:group:1", 10)
	if len(items) != 2 {
		t.Fatalf("expected no new duplicate after migration, got %+v", items)
	}
}

func TestMemoryReviewQueryScopeKindAndLimit(t *testing.T) {
	st, err := store.Open(config.StoreConfig{Driver: "sqlite", DSN: filepath.Join(t.TempDir(), "review.db")})
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer func() { _ = st.Close() }()

	items := []store.MemoryItemRecord{
		{Scope: "qq:group:1", Kind: "fact", Content: "alpha memory", Strength: 1.0},
		{Scope: "qq:group:2", Kind: "preference", Content: "beta memory", Strength: 1.5},
		{Scope: "qq:group:1", Kind: "preference", Content: "gamma other", Strength: 0.5},
	}
	for _, item := range items {
		if _, err := st.SaveMemoryItem(item); err != nil {
			t.Fatalf("save memory item: %v", err)
		}
	}

	review, err := st.FindMemoryItemsForReview("", "memory", "", 10)
	if err != nil {
		t.Fatalf("review query: %v", err)
	}
	if len(review) != 2 || review[0].Content != "beta memory" || review[1].Content != "alpha memory" {
		t.Fatalf("review query should cross scopes and sort by strength: %+v", review)
	}
	strictEmpty, err := st.FindMemoryItems("", "memory", "", 10)
	if err != nil {
		t.Fatalf("strict empty scope: %v", err)
	}
	if len(strictEmpty) != 0 {
		t.Fatalf("ordinary query with empty scope must stay isolated, got %+v", strictEmpty)
	}

	preference, err := st.FindMemoryItemsForReview("", "memory", "preference", 10)
	if err != nil || len(preference) != 1 || preference[0].Content != "beta memory" {
		t.Fatalf("review kind filter: items=%+v err=%v", preference, err)
	}
	scoped, err := st.FindMemoryItemsForReview("qq:group:1", "", "preference", 10)
	if err != nil || len(scoped) != 1 || scoped[0].Content != "gamma other" {
		t.Fatalf("review scope/kind filter: items=%+v err=%v", scoped, err)
	}
	limited, err := st.FindMemoryItemsForReview("", "memory", "", 1)
	if err != nil || len(limited) != 1 || limited[0].Content != "beta memory" {
		t.Fatalf("review limit/order mismatch: items=%+v err=%v", limited, err)
	}
}
