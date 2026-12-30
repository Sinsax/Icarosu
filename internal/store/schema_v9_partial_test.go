package store

import (
	"database/sql"
	"path/filepath"
	"testing"

	"icarosu/internal/config"
)

// TestV9MigrationCompletesOldSchemaAndIsIdempotent 覆盖两类升级路径：
// 1) 只有 v8 列与 schema_version=8 的旧库，v9 应补齐列、表和索引；
// 2) v9 对象已存在但版本号仍为 8 的部分迁移/人工补列库，再次打开不应因重复 ALTER 失败。
func TestV9MigrationCompletesOldSchemaAndIsIdempotent(t *testing.T) {
	dsn := filepath.Join(t.TempDir(), "partial-v9.db")
	raw, err := sql.Open("sqlite", sqliteDSN(dsn))
	if err != nil {
		t.Fatalf("open raw sqlite: %v", err)
	}
	statements := []string{
		`CREATE TABLE schema_version (version INTEGER NOT NULL)`,
		`INSERT INTO schema_version(version) VALUES (1),(2),(3),(4),(5),(6),(7),(8)`,
		`CREATE TABLE memory_items (
			id TEXT PRIMARY KEY, scope TEXT NOT NULL, kind TEXT NOT NULL, content TEXT NOT NULL,
			tags TEXT NOT NULL DEFAULT '[]', source TEXT NOT NULL DEFAULT '',
			confidence REAL NOT NULL DEFAULT 0, strength REAL NOT NULL DEFAULT 1,
			use_count INTEGER NOT NULL DEFAULT 0, success_count INTEGER NOT NULL DEFAULT 0,
			failure_count INTEGER NOT NULL DEFAULT 0, emotional_salience REAL NOT NULL DEFAULT 0,
			last_used_at DATETIME, created_at DATETIME NOT NULL,
			status TEXT NOT NULL DEFAULT 'active', source_event_id TEXT NOT NULL DEFAULT '',
			source_message_seq INTEGER NOT NULL DEFAULT 0, write_source TEXT NOT NULL DEFAULT 'legacy',
			observed_at DATETIME, updated_at DATETIME
		)`,
		`CREATE UNIQUE INDEX idx_memory_items_scope_content ON memory_items(scope, content)`,
		`CREATE TABLE learning_items (
			id TEXT PRIMARY KEY, scope TEXT NOT NULL, kind TEXT NOT NULL,
			title TEXT NOT NULL, content TEXT NOT NULL, trigger TEXT NOT NULL DEFAULT '',
			tool_hints TEXT NOT NULL DEFAULT '[]', tags TEXT NOT NULL DEFAULT '[]',
			confidence REAL NOT NULL DEFAULT 0, status TEXT NOT NULL DEFAULT 'candidate',
			use_count INTEGER NOT NULL DEFAULT 0, success_count INTEGER NOT NULL DEFAULT 0,
			failure_count INTEGER NOT NULL DEFAULT 0, last_used_at DATETIME, created_at DATETIME NOT NULL
		)`,
		`CREATE UNIQUE INDEX idx_learning_items_scope_kind_content ON learning_items(scope, kind, content)`,
	}
	for _, stmt := range statements {
		if _, err := raw.Exec(stmt); err != nil {
			_ = raw.Close()
			t.Fatalf("prepare v8-like schema: %v", err)
		}
	}
	if err := raw.Close(); err != nil {
		t.Fatalf("close raw sqlite: %v", err)
	}

	cfg := config.Default()
	cfg.Store.DSN = dsn
	st, err := Open(cfg.Store)
	if err != nil {
		t.Fatalf("Open v8-like db: %v", err)
	}
	assertV9Objects(t, st)
	if err := st.Close(); err != nil {
		t.Fatalf("close migrated store: %v", err)
	}

	// 模拟“部分迁移/人工补列但版本号未推进”：保留全部 v9 列，删掉审计表并把版本号退回 8。
	raw, err = sql.Open("sqlite", sqliteDSN(dsn))
	if err != nil {
		t.Fatalf("reopen raw sqlite: %v", err)
	}
	if _, err := raw.Exec(`DROP TABLE cognitive_governance_audits`); err != nil {
		_ = raw.Close()
		t.Fatalf("drop audit table for partial simulation: %v", err)
	}
	if _, err := raw.Exec(`CREATE TABLE cognitive_governance_audits (id INTEGER PRIMARY KEY AUTOINCREMENT, domain TEXT NOT NULL DEFAULT '')`); err != nil {
		_ = raw.Close()
		t.Fatalf("create truncated audit table for partial simulation: %v", err)
	}
	if _, err := raw.Exec(`DELETE FROM schema_version WHERE version = 9`); err != nil {
		_ = raw.Close()
		t.Fatalf("rewind schema version: %v", err)
	}
	if err := raw.Close(); err != nil {
		t.Fatalf("close raw sqlite: %v", err)
	}

	st, err = Open(cfg.Store)
	if err != nil {
		t.Fatalf("Open partial v9 db: %v", err)
	}
	defer st.Close()
	assertV9Objects(t, st)
}

func assertV9Objects(t *testing.T, st *Store) {
	t.Helper()
	var version int
	if err := st.db.QueryRow(`SELECT MAX(version) FROM schema_version`).Scan(&version); err != nil || version != 9 {
		t.Fatalf("schema version = %d err=%v, want 9", version, err)
	}
	for _, spec := range []struct {
		table, column string
	}{
		{"memory_items", "frozen"}, {"memory_items", "supersedes_id"},
		{"learning_items", "frozen"}, {"learning_items", "supersedes_id"},
		{"learning_items", "source_event_id"}, {"learning_items", "source_message_seq"},
		{"learning_items", "write_source"}, {"learning_items", "observed_at"}, {"learning_items", "updated_at"},
	} {
		rows, err := st.db.Query(`PRAGMA table_info(` + spec.table + `)`)
		if err != nil {
			t.Fatalf("table_info %s: %v", spec.table, err)
		}
		found := false
		for rows.Next() {
			var cid, notNull, pk int
			var name, dataType string
			var defaultValue any
			if err := rows.Scan(&cid, &name, &dataType, &notNull, &defaultValue, &pk); err != nil {
				_ = rows.Close()
				t.Fatalf("scan table_info %s: %v", spec.table, err)
			}
			if name == spec.column {
				found = true
			}
		}
		if err := rows.Close(); err != nil {
			t.Fatalf("close table_info %s: %v", spec.table, err)
		}
		if !found {
			t.Fatalf("missing column %s.%s after migration", spec.table, spec.column)
		}
	}
	var auditTable int
	if err := st.db.QueryRow(`SELECT COUNT(*) FROM sqlite_master WHERE type='table' AND name='cognitive_governance_audits'`).Scan(&auditTable); err != nil || auditTable != 1 {
		t.Fatalf("audit table missing after migration: count=%d err=%v", auditTable, err)
	}
	for _, index := range []string{
		"idx_memory_items_governance", "idx_learning_items_governance",
		"idx_cognitive_audits_scope", "idx_cognitive_audits_target",
		"idx_memory_items_supersedes", "idx_learning_items_supersedes",
	} {
		var count int
		if err := st.db.QueryRow(`SELECT COUNT(*) FROM sqlite_master WHERE type='index' AND name=?`, index).Scan(&count); err != nil || count != 1 {
			t.Fatalf("index %s missing after migration: count=%d err=%v", index, count, err)
		}
	}
}
