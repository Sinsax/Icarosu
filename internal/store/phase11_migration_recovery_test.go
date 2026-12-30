package store

import (
	"io"
	"os"
	"path/filepath"
	"testing"

	"icarosu/internal/config"
)

func copyPhase11Database(t *testing.T, src, dst string) {
	t.Helper()
	in, err := os.Open(src)
	if err != nil {
		t.Fatalf("open database backup source %s: %v", src, err)
	}
	defer in.Close()
	out, err := os.OpenFile(dst, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o600)
	if err != nil {
		t.Fatalf("open database backup destination %s: %v", dst, err)
	}
	if _, err := io.Copy(out, in); err != nil {
		_ = out.Close()
		t.Fatalf("copy database backup: %v", err)
	}
	if err := out.Close(); err != nil {
		t.Fatalf("close database backup: %v", err)
	}
}

func removeSQLiteSidecars(path string) {
	_ = os.Remove(path + "-wal")
	_ = os.Remove(path + "-shm")
}

func TestPhase11BackupRestoreAndRepeatedV9Migration(t *testing.T) {
	dsn := filepath.Join(t.TempDir(), "phase11-migration.db")
	db := openLegacyV7RawDB(t, dsn)
	execLegacySQL(t, db,
		`INSERT INTO memory_items
			(id, scope, kind, content, tags, source, confidence, strength, created_at)
			VALUES ('mem_phase11_old', 'qq:group:phase11-migration', 'fact', '迁移前的长期事实', '["backup"]', 'chat', 0.8, 1,
			 '2025-02-01 00:00:00 +0000 UTC')`,
		`INSERT INTO learning_items
			(id, scope, kind, title, content, confidence, status, created_at)
			VALUES ('learn_phase11_old', 'qq:group:phase11-migration', 'skill', '迁移前技能', '迁移前学习步骤', 0.75, 'active',
			 '2025-02-02 00:00:00 +0000 UTC')`,
	)
	if err := db.Close(); err != nil {
		t.Fatalf("close legacy db: %v", err)
	}
	backupPath := dsn + ".backup"
	copyPhase11Database(t, dsn, backupPath)

	cfg := config.Default()
	cfg.Store.DSN = dsn
	st, err := Open(cfg.Store)
	if err != nil {
		t.Fatalf("Open migrated db: %v", err)
	}
	if st.Report(t.Context()).Details["schema_version"] != 9 {
		t.Fatalf("first migration schema = %v", st.Report(t.Context()).Details["schema_version"])
	}
	if item, err := st.GetMemoryItem("mem_phase11_old"); err != nil || item.ID == "" || item.Content != "迁移前的长期事实" {
		t.Fatalf("first migration lost memory: %+v err=%v", item, err)
	}
	if item, err := st.GetLearningItem("learn_phase11_old"); err != nil || item.ID == "" || item.Content != "迁移前学习步骤" {
		t.Fatalf("first migration lost learning: %+v err=%v", item, err)
	}
	if err := st.Close(); err != nil {
		t.Fatalf("close migrated db: %v", err)
	}

	// 模拟备份回滚：用迁移前备份覆盖主库并清理 WAL sidecar，再次打开执行同一 v7→v9 迁移。
	removeSQLiteSidecars(dsn)
	copyPhase11Database(t, backupPath, dsn)
	st, err = Open(cfg.Store)
	if err != nil {
		t.Fatalf("Open restored backup: %v", err)
	}
	if st.Report(t.Context()).Details["schema_version"] != 9 {
		t.Fatalf("restored migration schema = %v", st.Report(t.Context()).Details["schema_version"])
	}
	if item, err := st.GetMemoryItem("mem_phase11_old"); err != nil || item.Content != "迁移前的长期事实" {
		t.Fatalf("restored migration lost memory: %+v err=%v", item, err)
	}
	if item, err := st.GetLearningItem("learn_phase11_old"); err != nil || item.Content != "迁移前学习步骤" || item.WriteSource != "legacy" {
		t.Fatalf("restored migration lost learning/source: %+v err=%v", item, err)
	}
	if err := st.Close(); err != nil {
		t.Fatalf("close restored migrated db: %v", err)
	}

	// 当前 schema 再打开必须幂等，不重复执行 DDL 或破坏已有行。
	st, err = Open(cfg.Store)
	if err != nil {
		t.Fatalf("reopen current schema: %v", err)
	}
	defer st.Close()
	if got := st.Report(t.Context()).Details["schema_version"]; got != 9 {
		t.Fatalf("reopen current schema version = %v, want 9", got)
	}
	if n := governanceCount(t, st, `SELECT COUNT(*) FROM memory_items WHERE id = 'mem_phase11_old'`); n != 1 {
		t.Fatalf("current schema reopen duplicated memory rows: %d", n)
	}
}
