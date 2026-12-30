package store

import (
	"database/sql"
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"icarosu/internal/config"

	_ "modernc.org/sqlite"
)

func openLegacyV7RawDB(t *testing.T, dsn string) *sql.DB {
	t.Helper()
	db, err := sql.Open("sqlite", "file:"+dsn)
	if err != nil {
		t.Fatalf("open raw v7 db: %v", err)
	}
	stmts := []string{
		`CREATE TABLE schema_version (version INTEGER NOT NULL)`,
		`INSERT INTO schema_version (version) VALUES (1),(2),(3),(4),(5),(6),(7)`,
	}
	stmts = append(stmts, v5SchemaStatements()...)
	stmts = append(stmts, v6SchemaStatements()...)
	stmts = append(stmts, v7SchemaStatements()...)
	for _, stmt := range stmts {
		if _, err := db.Exec(stmt); err != nil {
			_ = db.Close()
			t.Fatalf("setup legacy v7 db: %v", err)
		}
	}
	return db
}

func execLegacySQL(t *testing.T, db *sql.DB, statements ...string) {
	t.Helper()
	for _, stmt := range statements {
		if _, err := db.Exec(stmt); err != nil {
			t.Fatalf("exec legacy sql %q: %v", stmt, err)
		}
	}
}

type v8ConflictAuditRow struct {
	Direction     string
	SourceTable   string
	SourceID      string
	TargetTable   string
	TargetID      string
	ConflictType  string
	SourcePayload map[string]any
	TargetPayload map[string]any
	MergedPayload map[string]any
	SchemaVersion int
	CreatedAt     time.Time
}

func loadV8ConflictAuditRow(t *testing.T, st *Store, direction, sourceID string) v8ConflictAuditRow {
	t.Helper()
	var row v8ConflictAuditRow
	var sourceJSON, targetJSON, mergedJSON string
	err := st.db.QueryRow(`SELECT direction, source_table, source_id, target_table, target_id,
		conflict_type, source_payload, target_payload, merged_payload, schema_version, created_at
		FROM memory_v8_migration_conflicts
		WHERE direction = ? AND source_id = ?`, direction, sourceID).Scan(
		&row.Direction, &row.SourceTable, &row.SourceID, &row.TargetTable, &row.TargetID,
		&row.ConflictType, &sourceJSON, &targetJSON, &mergedJSON, &row.SchemaVersion, &row.CreatedAt,
	)
	if err != nil {
		t.Fatalf("load v8 conflict audit %s/%s: %v", direction, sourceID, err)
	}
	if err := json.Unmarshal([]byte(sourceJSON), &row.SourcePayload); err != nil {
		t.Fatalf("decode source payload: %v (%s)", err, sourceJSON)
	}
	if err := json.Unmarshal([]byte(targetJSON), &row.TargetPayload); err != nil {
		t.Fatalf("decode target payload: %v (%s)", err, targetJSON)
	}
	if err := json.Unmarshal([]byte(mergedJSON), &row.MergedPayload); err != nil {
		t.Fatalf("decode merged payload: %v (%s)", err, mergedJSON)
	}
	return row
}

func TestMigrationV8MemoryToLearningContentConflictMergesAndAudits(t *testing.T) {
	dsn := filepath.Join(t.TempDir(), "v7-memory-learning-conflict.db")
	db := openLegacyV7RawDB(t, dsn)
	execLegacySQL(t, db,
		`INSERT INTO memory_items
			(id, scope, kind, content, tags, source, confidence, strength,
			 use_count, success_count, failure_count, emotional_salience, last_used_at, created_at)
			VALUES ('m_expr', 'qq:group:8', 'style', '跨领域冲突表达',
			 '["memory","shared"]', 'chat', 0.9, 1.3, 5, 4, 1, 0.7,
			 '2025-02-01 00:00:00 +0000 UTC', '2025-01-01 00:00:00 +0000 UTC')`,
		`INSERT INTO learning_items
			(id, scope, kind, title, content, trigger, tool_hints, tags, confidence, status,
			 use_count, success_count, failure_count, last_used_at, created_at)
			VALUES ('learn_target', 'qq:group:8', 'expression', '旧表达', '跨领域冲突表达', '',
			 '["tool"]', '["learning","shared"]', 0.5, 'active', 2, 1, 0,
			 '2025-01-15 00:00:00 +0000 UTC', '2024-12-01 00:00:00 +0000 UTC')`,
	)
	if err := db.Close(); err != nil {
		t.Fatalf("close raw db: %v", err)
	}

	st, err := Open(config.StoreConfig{Driver: "sqlite", DSN: dsn})
	if err != nil {
		t.Fatalf("migrate v7 to v8: %v", err)
	}
	defer func() { _ = st.Close() }()

	if _, err := st.GetMemoryItem("m_expr"); err != nil {
		t.Fatalf("get deleted source memory: %v", err)
	}
	if got, _ := st.GetMemoryItem("m_expr"); got.ID != "" {
		t.Fatalf("memory source survived cross-domain merge: %+v", got)
	}
	got, err := st.GetLearningItem("learn_target")
	if err != nil {
		t.Fatalf("get merged learning target: %v", err)
	}
	if got.Kind != LearningKindExpression || got.Confidence != 0.9 || got.UseCount != 5 ||
		got.SuccessCount != 4 || got.FailureCount != 1 || got.Status != LearningStatusActive {
		t.Fatalf("merged learning counters/status mismatch: %+v", got)
	}
	if strings.Join(got.Tags, ",") != "learning,shared,memory" {
		t.Fatalf("merged tags = %v", got.Tags)
	}
	if strings.Join(got.ToolHints, ",") != "tool" {
		t.Fatalf("merged tool hints = %v", got.ToolHints)
	}
	if want := time.Date(2024, 12, 1, 0, 0, 0, 0, time.UTC); !got.CreatedAt.Equal(want) {
		t.Fatalf("merged createdAt = %v, want %v", got.CreatedAt, want)
	}
	if want := time.Date(2025, 2, 1, 0, 0, 0, 0, time.UTC); !got.LastUsedAt.Equal(want) {
		t.Fatalf("merged lastUsedAt = %v, want %v", got.LastUsedAt, want)
	}

	audit := loadV8ConflictAuditRow(t, st, "memory_to_learning", "m_expr")
	if audit.SourceTable != "memory_items" || audit.TargetTable != "learning_items" ||
		audit.TargetID != "learn_target" || audit.ConflictType != "content_conflict" || audit.SchemaVersion != 8 {
		t.Fatalf("conflict audit metadata mismatch: %+v", audit)
	}
	if audit.SourcePayload["id"] != "m_expr" || audit.SourcePayload["kind"] != "style" ||
		audit.TargetPayload["id"] != "learn_target" || audit.TargetPayload["kind"] != "expression" ||
		audit.MergedPayload["id"] != "learn_target" || audit.MergedPayload["kind"] != "expression" {
		t.Fatalf("conflict audit payload identity mismatch: source=%+v target=%+v merged=%+v",
			audit.SourcePayload, audit.TargetPayload, audit.MergedPayload)
	}
	if audit.SourcePayload["created_at"] != "2025-01-01 00:00:00 +0000 UTC" ||
		audit.TargetPayload["created_at"] != "2024-12-01 00:00:00 +0000 UTC" {
		t.Fatalf("audit did not preserve raw legacy timestamps: source=%v target=%v",
			audit.SourcePayload["created_at"], audit.TargetPayload["created_at"])
	}
	if audit.MergedPayload["status"] != LearningStatusActive || audit.MergedPayload["confidence"] != float64(0.9) {
		t.Fatalf("audit merged payload mismatch: %+v", audit.MergedPayload)
	}
	if strings.TrimSpace(audit.CreatedAt.Format(dbTimeLayout)) == "" || audit.CreatedAt.IsZero() {
		t.Fatalf("audit createdAt missing: %v", audit.CreatedAt)
	}
}

func TestMigrationV8LearningToMemoryConflictCannotReviveRestrictedStatus(t *testing.T) {
	dsn := filepath.Join(t.TempDir(), "v7-learning-memory-conflict.db")
	db := openLegacyV7RawDB(t, dsn)
	execLegacySQL(t, db,
		`INSERT INTO memory_items
			(id, scope, kind, content, tags, source, confidence, strength,
			 use_count, success_count, failure_count, emotional_salience, last_used_at, created_at)
			VALUES ('m_archived', 'qq:group:9', 'fact', '受限状态不能被复活', '["memory"]', 'chat',
			 0.6, 0.7, 3, 2, 0, 0.4,
			 '2025-02-01 00:00:00 +0000 UTC', '2025-01-01 00:00:00 +0000 UTC')`,
		`INSERT INTO learning_items
			(id, scope, kind, title, content, trigger, tool_hints, tags, confidence, status,
			 use_count, success_count, failure_count, last_used_at, created_at)
			VALUES ('l_deleted', 'qq:group:9', 'fact', '已删除学习事实', '受限状态不能被复活', '',
			 '[]', '["learning"]', 0.95, 'deleted', 7, 6, 2,
			 '2025-01-15 00:00:00 +0000 UTC', '2024-12-01 00:00:00 +0000 UTC')`,
		`INSERT INTO memory_items
			(id, scope, kind, content, tags, source, confidence, strength,
			 use_count, success_count, failure_count, emotional_salience, last_used_at, created_at)
			VALUES ('m_candidate_target', 'qq:group:9', 'fact', '候选不能顶替活跃记忆', '["active"]', 'chat',
			 0.8, 1.1, 1, 1, 0, 0.2, NULL, '2025-01-03 00:00:00 +0000 UTC')`,
		`INSERT INTO learning_items
			(id, scope, kind, title, content, trigger, tool_hints, tags, confidence, status,
			 use_count, success_count, failure_count, last_used_at, created_at)
			VALUES ('l_candidate', 'qq:group:9', 'fact', '候选学习事实', '候选不能顶替活跃记忆', '',
			 '[]', '["candidate"]', 0.7, 'candidate', 1, 0, 0, NULL,
			 '2025-01-04 00:00:00 +0000 UTC')`,
	)
	if err := db.Close(); err != nil {
		t.Fatalf("close raw db: %v", err)
	}

	st, err := Open(config.StoreConfig{Driver: "sqlite", DSN: dsn})
	if err != nil {
		t.Fatalf("migrate v7 to v8: %v", err)
	}
	defer func() { _ = st.Close() }()

	for _, id := range []string{"l_deleted", "l_candidate"} {
		if got, err := st.GetLearningItem(id); err != nil || got.ID != "" {
			t.Fatalf("learning source %s survived migration: item=%+v err=%v", id, got, err)
		}
	}
	if got, _ := st.GetMemoryItem("mem_legacy_l_deleted"); got.ID != "" {
		t.Fatalf("deleted learning source created an extra active memory: %+v", got)
	}
	archived, err := st.GetMemoryItem("m_archived")
	if err != nil {
		t.Fatalf("get merged archived memory: %v", err)
	}
	if archived.Status != MemoryStatusArchived || archived.Confidence != 0.95 || archived.Strength != 1.0 ||
		archived.UseCount != 7 || archived.SuccessCount != 6 || archived.FailureCount != 2 {
		t.Fatalf("restrictive conflict merge mismatch: %+v", archived)
	}
	if strings.Join(archived.Tags, ",") != "memory,learning" {
		t.Fatalf("merged memory tags = %v", archived.Tags)
	}
	if want := time.Date(2024, 12, 1, 0, 0, 0, 0, time.UTC); !archived.CreatedAt.Equal(want) {
		t.Fatalf("merged memory createdAt = %v, want %v", archived.CreatedAt, want)
	}
	candidateTarget, err := st.GetMemoryItem("m_candidate_target")
	if err != nil || candidateTarget.Status != MemoryStatusArchived || candidateTarget.Strength != 1.1 {
		t.Fatalf("candidate learning row revived or replaced active memory: item=%+v err=%v", candidateTarget, err)
	}

	audit := loadV8ConflictAuditRow(t, st, "learning_to_memory", "l_deleted")
	if audit.SourceTable != "learning_items" || audit.TargetTable != "memory_items" ||
		audit.TargetID != "m_archived" || audit.ConflictType != "content_conflict" || audit.SchemaVersion != 8 {
		t.Fatalf("learning-to-memory audit metadata: %+v", audit)
	}
	if audit.SourcePayload["status"] != "deleted" || audit.TargetPayload["status"] != MemoryStatusActive ||
		audit.MergedPayload["status"] != MemoryStatusArchived ||
		audit.MergedPayload["write_source"] != "legacy:chat" {
		t.Fatalf("learning-to-memory audit payload fields: source=%+v target=%+v merged=%+v",
			audit.SourcePayload, audit.TargetPayload, audit.MergedPayload)
	}
	if audit.SourcePayload["created_at"] != "2024-12-01 00:00:00 +0000 UTC" {
		t.Fatalf("learning raw timestamp was not preserved: %v", audit.SourcePayload["created_at"])
	}
}

func TestMigrationV8LearningToMemoryStatusStrengthWriteSourceMapping(t *testing.T) {
	dsn := filepath.Join(t.TempDir(), "v7-learning-mapping.db")
	db := openLegacyV7RawDB(t, dsn)
	statuses := []struct {
		id       string
		status   string
		want     string
		strength float64
		source   string
	}{
		{"l_active", LearningStatusActive, MemoryStatusActive, 1.0, migrationV8LearningWriteSource},
		{"l_pinned", LearningStatusPinned, MemoryStatusActive, 1.5, migrationV8LearningPinnedWriteSource},
		{"l_candidate", LearningStatusCandidate, MemoryStatusArchived, 1.0, migrationV8LearningCandidateWriteSource},
		{"l_archived", "archived", MemoryStatusArchived, 1.0, migrationV8LearningArchivedWriteSource},
		{"l_deleted", "deleted", MemoryStatusArchived, 1.0, migrationV8LearningDeletedWriteSource},
		{"l_unknown", "unknown_status", MemoryStatusArchived, 1.0, migrationV8LearningUnknownWriteSource},
	}
	for _, tc := range statuses {
		execLegacySQL(t, db, `INSERT INTO learning_items
			(id, scope, kind, title, content, confidence, status, created_at)
			VALUES ('`+tc.id+`', 'qq:group:10', 'fact', '映射测试', '学习状态映射-`+tc.status+`',
			 0.8, '`+tc.status+`', '2025-03-01 12:00:00 +0000 UTC')`)
	}
	if err := db.Close(); err != nil {
		t.Fatalf("close raw db: %v", err)
	}

	st, err := Open(config.StoreConfig{Driver: "sqlite", DSN: dsn})
	if err != nil {
		t.Fatalf("migrate v7 to v8: %v", err)
	}
	defer func() { _ = st.Close() }()

	for _, tc := range statuses {
		got, err := st.GetMemoryItem("mem_legacy_" + tc.id)
		if err != nil {
			t.Fatalf("get migrated %s: %v", tc.id, err)
		}
		if got.Status != tc.want || got.Strength != tc.strength || got.WriteSource != tc.source {
			t.Fatalf("%s mapping = status:%q strength:%v write_source:%q, want %q/%v/%q",
				tc.id, got.Status, got.Strength, got.WriteSource, tc.want, tc.strength, tc.source)
		}
		if got.Source != "learning" || got.Kind != MemoryKindFact || got.Scope != "qq:group:10" {
			t.Fatalf("%s provenance/kind mismatch: %+v", tc.id, got)
		}
		wantCreated := time.Date(2025, 3, 1, 12, 0, 0, 0, time.UTC)
		if !got.CreatedAt.Equal(wantCreated) || !got.ObservedAt.Equal(wantCreated) {
			t.Fatalf("%s timestamps = created:%v observed:%v", tc.id, got.CreatedAt, got.ObservedAt)
		}
	}
}

func TestMigrationV8MemoryToLearningStatusMapping(t *testing.T) {
	cases := []struct {
		memoryStatus string
		want         string
	}{
		{MemoryStatusActive, LearningStatusActive},
		{"", LearningStatusActive},
		{MemoryStatusArchived, LearningStatusArchived},
		{MemoryStatusDeleted, LearningStatusArchived},
		{MemoryStatusSuperseded, LearningStatusArchived},
		{"unknown", LearningStatusArchived},
	}
	for _, tc := range cases {
		if got := learningStatusFromMemory(tc.memoryStatus); got != tc.want {
			t.Fatalf("learningStatusFromMemory(%q) = %q, want %q", tc.memoryStatus, got, tc.want)
		}
	}
}

func TestMigrationV8IDCollisionPreservesTargetAndUsesSuffix(t *testing.T) {
	dsn := filepath.Join(t.TempDir(), "v7-id-collision.db")
	db := openLegacyV7RawDB(t, dsn)
	execLegacySQL(t, db,
		`INSERT INTO memory_items
			(id, scope, kind, content, tags, source, confidence, strength, created_at)
			VALUES ('m_expr', 'qq:group:11', 'expression', '迁入表达', '[]', 'chat', 0.8, 1,
			 '2025-04-01 00:00:00 +0000 UTC')`,
		`INSERT INTO learning_items
			(id, scope, kind, title, content, confidence, status, created_at)
			VALUES ('learn_legacy_m_expr', 'qq:group:11', 'expression', '原有表达目标', '必须保留的原目标',
			 0.9, 'active', '2025-03-01 00:00:00 +0000 UTC')`,
		`INSERT INTO learning_items
			(id, scope, kind, title, content, confidence, status, created_at)
			VALUES ('l_fact', 'qq:group:11', 'fact', '迁入事实', '迁入记忆事实', 0.85, 'active',
			 '2025-04-02 00:00:00 +0000 UTC')`,
		`INSERT INTO memory_items
			(id, scope, kind, content, tags, source, confidence, strength, created_at)
			VALUES ('mem_legacy_l_fact', 'qq:group:11', 'fact', '必须保留的原记忆', '[]', 'chat', 0.95, 1,
			 '2025-03-02 00:00:00 +0000 UTC')`,
	)
	if err := db.Close(); err != nil {
		t.Fatalf("close raw db: %v", err)
	}

	st, err := Open(config.StoreConfig{Driver: "sqlite", DSN: dsn})
	if err != nil {
		t.Fatalf("migrate v7 to v8: %v", err)
	}
	defer func() { _ = st.Close() }()

	existingLearning, err := st.GetLearningItem("learn_legacy_m_expr")
	if err != nil || existingLearning.Content != "必须保留的原目标" {
		t.Fatalf("existing learning target was overwritten: item=%+v err=%v", existingLearning, err)
	}
	movedLearning, err := st.GetLearningItem("learn_legacy_m_expr_v8_2")
	if err != nil || movedLearning.Content != "迁入表达" || movedLearning.Kind != LearningKindExpression {
		t.Fatalf("colliding memory did not receive deterministic suffix: item=%+v err=%v", movedLearning, err)
	}
	auditML := loadV8ConflictAuditRow(t, st, "memory_to_learning", "m_expr")
	if auditML.ConflictType != "id_collision" || auditML.TargetID != "learn_legacy_m_expr_v8_2" ||
		auditML.TargetPayload["id"] != "learn_legacy_m_expr" ||
		auditML.MergedPayload["id"] != "learn_legacy_m_expr_v8_2" {
		t.Fatalf("memory-to-learning collision audit mismatch: %+v", auditML)
	}
	if _, err := st.GetMemoryItem("m_expr"); err != nil {
		t.Fatalf("get moved memory source: %v", err)
	}
	if moved, _ := st.GetMemoryItem("m_expr"); moved.ID != "" {
		t.Fatalf("moved memory source remained in memory_items: %+v", moved)
	}

	existingMemory, err := st.GetMemoryItem("mem_legacy_l_fact")
	if err != nil || existingMemory.Content != "必须保留的原记忆" {
		t.Fatalf("existing memory target was overwritten: item=%+v err=%v", existingMemory, err)
	}
	movedMemory, err := st.GetMemoryItem("mem_legacy_l_fact_v8_2")
	if err != nil || movedMemory.Content != "迁入记忆事实" || movedMemory.Kind != MemoryKindFact {
		t.Fatalf("colliding learning row did not receive deterministic suffix: item=%+v err=%v", movedMemory, err)
	}
	auditLM := loadV8ConflictAuditRow(t, st, "learning_to_memory", "l_fact")
	if auditLM.ConflictType != "id_collision" || auditLM.TargetID != "mem_legacy_l_fact_v8_2" ||
		auditLM.TargetPayload["id"] != "mem_legacy_l_fact" ||
		auditLM.MergedPayload["id"] != "mem_legacy_l_fact_v8_2" {
		t.Fatalf("learning-to-memory collision audit mismatch: %+v", auditLM)
	}
}

func TestMigrationV8ConflictAuditFailureRollsBackWholeMigration(t *testing.T) {
	dsn := filepath.Join(t.TempDir(), "v7-rollback.db")
	db := openLegacyV7RawDB(t, dsn)
	execLegacySQL(t, db,
		`INSERT INTO memory_items
			(id, scope, kind, content, tags, source, confidence, strength, created_at)
			VALUES ('m_expr', 'qq:group:12', 'expression', '回滚测试表达', '["source"]', 'chat', 0.8, 1,
			 '2025-05-01 00:00:00 +0000 UTC')`,
		`INSERT INTO learning_items
			(id, scope, kind, title, content, tags, confidence, status, created_at)
			VALUES ('learn_target', 'qq:group:12', 'expression', '回滚目标', '回滚测试表达', '["target"]',
			 0.4, 'active', '2025-05-02 00:00:00 +0000 UTC')`,
		`CREATE TABLE memory_v8_migration_conflicts (
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			direction TEXT NOT NULL,
			source_table TEXT NOT NULL,
			source_id TEXT NOT NULL,
			target_table TEXT NOT NULL,
			target_id TEXT NOT NULL,
			conflict_type TEXT NOT NULL,
			source_payload TEXT NOT NULL,
			target_payload TEXT NOT NULL,
			merged_payload TEXT NOT NULL,
			schema_version INTEGER NOT NULL DEFAULT 8,
			created_at DATETIME NOT NULL
		)`,
		`CREATE TRIGGER fail_v8_audit BEFORE INSERT ON memory_v8_migration_conflicts
		 BEGIN SELECT RAISE(ABORT, 'forced v8 audit failure'); END`,
	)
	if err := db.Close(); err != nil {
		t.Fatalf("close raw db: %v", err)
	}

	if st, err := Open(config.StoreConfig{Driver: "sqlite", DSN: dsn}); err == nil {
		_ = st.Close()
		t.Fatal("expected v8 migration to fail at conflict audit insert")
	} else if !strings.Contains(err.Error(), "forced v8 audit failure") {
		t.Fatalf("migration error = %v, want forced audit failure", err)
	}

	verify, err := sql.Open("sqlite", "file:"+dsn)
	if err != nil {
		t.Fatalf("reopen raw db after failed migration: %v", err)
	}
	defer func() { _ = verify.Close() }()

	var version int
	if err := verify.QueryRow(`SELECT MAX(version) FROM schema_version`).Scan(&version); err != nil {
		t.Fatalf("read schema version: %v", err)
	}
	if version != 7 {
		t.Fatalf("schema version = %d after rollback, want 7", version)
	}
	var sourceContent, targetContent, targetStatus string
	if err := verify.QueryRow(`SELECT content FROM memory_items WHERE id = 'm_expr'`).Scan(&sourceContent); err != nil {
		t.Fatalf("migration source disappeared after rollback: %v", err)
	}
	if sourceContent != "回滚测试表达" {
		t.Fatalf("source content = %q after rollback", sourceContent)
	}
	if err := verify.QueryRow(`SELECT content, status FROM learning_items WHERE id = 'learn_target'`).Scan(&targetContent, &targetStatus); err != nil {
		t.Fatalf("read rollback target: %v", err)
	}
	if targetContent != "回滚测试表达" || targetStatus != "active" {
		t.Fatalf("target mutation leaked through rollback: content=%q status=%q", targetContent, targetStatus)
	}
	var conflicts int
	if err := verify.QueryRow(`SELECT COUNT(*) FROM memory_v8_migration_conflicts`).Scan(&conflicts); err != nil {
		t.Fatalf("count rollback conflicts: %v", err)
	}
	if conflicts != 0 {
		t.Fatalf("conflict audit rows leaked after rollback: %d", conflicts)
	}
	var memoryStatusColumn int
	if err := verify.QueryRow(`SELECT COUNT(*) FROM pragma_table_info('memory_items') WHERE name = 'status'`).Scan(&memoryStatusColumn); err != nil {
		t.Fatalf("inspect rolled-back memory schema: %v", err)
	}
	if memoryStatusColumn != 0 {
		t.Fatal("v8 ALTER TABLE memory_items survived rollback")
	}
}

func TestMigrationV8NormalizesLegacyLearningKindsBeforeCrossDomainMerge(t *testing.T) {
	dsn := filepath.Join(t.TempDir(), "v7-learning-kind-normalization.db")
	db := openLegacyV7RawDB(t, dsn)
	execLegacySQL(t, db,
		`INSERT INTO memory_items
			(id, scope, kind, content, tags, source, confidence, strength,
			 use_count, success_count, failure_count, emotional_salience, last_used_at, created_at)
			VALUES ('m_expr', 'qq:group:normalize', 'expression', '旧别名归并表达', '["memory"]', 'chat',
			 0.85, 1.2, 7, 6, 1, 0.5,
			 '2025-04-01 00:00:00 +0000 UTC', '2025-01-15 00:00:00 +0000 UTC')`,
		`INSERT INTO learning_items
			(id, scope, kind, title, content, trigger, tool_hints, tags, confidence, status,
			 use_count, success_count, failure_count, last_used_at, created_at)
			VALUES ('l_style', 'qq:group:normalize', 'style', '旧风格', '旧别名归并表达', '',
			 '["style_tool"]', '["alias"]', 0.4, 'active', 1, 1, 0,
			 '2025-02-01 00:00:00 +0000 UTC', '2024-01-01 00:00:00 +0000 UTC')`,
		`INSERT INTO learning_items
			(id, scope, kind, title, content, trigger, tool_hints, tags, confidence, status,
			 use_count, success_count, failure_count, last_used_at, created_at)
			VALUES ('l_expr', 'qq:group:normalize', 'expression', '规范表达', '旧别名归并表达', '',
			 '["canonical_tool"]', '["canonical"]', 0.9, 'pinned', 5, 4, 0,
			 '2025-03-01 00:00:00 +0000 UTC', '2024-03-01 00:00:00 +0000 UTC')`,
		`INSERT INTO learning_items
			(id, scope, kind, title, content, trigger, tool_hints, tags, confidence, status,
			 use_count, success_count, failure_count, last_used_at, created_at)
			VALUES ('l_phrase', 'qq:group:normalize', 'phrase', '短语别名', '旧别名归并表达', '',
			 '["phrase_tool"]', '["phrase"]', 0.6, 'candidate', 3, 2, 1,
			 '2025-01-20 00:00:00 +0000 UTC', '2024-02-01 00:00:00 +0000 UTC')`,
		`INSERT INTO learning_items
			(id, scope, kind, title, content, confidence, status, created_at)
			VALUES ('l_single', 'qq:group:normalize', 'workflow', '单行技能', '单行技能归一',
			 0.8, 'active', '2025-02-02 00:00:00 +0000 UTC')`,
	)
	if err := db.Close(); err != nil {
		t.Fatalf("close raw v7 db: %v", err)
	}

	st, err := Open(config.StoreConfig{Driver: "sqlite", DSN: dsn})
	if err != nil {
		t.Fatalf("migrate v7 to v8: %v", err)
	}
	defer func() { _ = st.Close() }()

	merged, err := st.GetLearningItem("l_expr")
	if err != nil {
		t.Fatalf("get merged canonical learning item: %v", err)
	}
	if merged.Kind != LearningKindExpression || merged.Status != LearningStatusPinned ||
		merged.Confidence != 0.9 || merged.UseCount != 7 || merged.SuccessCount != 6 || merged.FailureCount != 1 {
		t.Fatalf("merged learning item = %+v", merged)
	}
	for _, want := range []string{"canonical", "phrase", "alias", "memory"} {
		if !containsMigrationTestString(merged.Tags, want) {
			t.Fatalf("merged tags %v missing %q", merged.Tags, want)
		}
	}
	for _, want := range []string{"canonical_tool", "phrase_tool", "style_tool"} {
		if !containsMigrationTestString(merged.ToolHints, want) {
			t.Fatalf("merged tool hints %v missing %q", merged.ToolHints, want)
		}
	}
	if want := time.Date(2024, 1, 1, 0, 0, 0, 0, time.UTC); !merged.CreatedAt.Equal(want) {
		t.Fatalf("merged createdAt = %v, want %v", merged.CreatedAt, want)
	}
	if want := time.Date(2025, 4, 1, 0, 0, 0, 0, time.UTC); !merged.LastUsedAt.Equal(want) {
		t.Fatalf("merged lastUsedAt = %v, want %v", merged.LastUsedAt, want)
	}
	for _, removed := range []string{"l_style", "l_phrase"} {
		got, err := st.GetLearningItem(removed)
		if err != nil || got.ID != "" {
			t.Fatalf("legacy alias row %q survived normalization: %+v err=%v", removed, got, err)
		}
	}
	if got, _ := st.GetMemoryItem("m_expr"); got.ID != "" {
		t.Fatalf("cross-domain memory source survived merge: %+v", got)
	}
	var activeCopies int
	if err := st.db.QueryRow(`SELECT COUNT(*) FROM learning_items
		WHERE scope = 'qq:group:normalize' AND content = '旧别名归并表达'`).Scan(&activeCopies); err != nil {
		t.Fatalf("count normalized learning items: %v", err)
	}
	if activeCopies != 1 {
		t.Fatalf("normalized learning copies = %d, want 1", activeCopies)
	}

	for _, sourceID := range []string{"l_phrase", "l_style"} {
		audit := loadV8ConflictAuditRow(t, st, "learning_kind_normalization", sourceID)
		if audit.SourceTable != "learning_items" || audit.TargetTable != "learning_items" ||
			audit.TargetID != "l_expr" || audit.ConflictType != "content_conflict" {
			t.Fatalf("normalization audit metadata for %s = %+v", sourceID, audit)
		}
		wantSourceKind := map[string]string{"l_phrase": "phrase", "l_style": "style"}[sourceID]
		if audit.SourcePayload["kind"] != wantSourceKind || audit.TargetPayload["kind"] != LearningKindExpression ||
			audit.MergedPayload["kind"] != LearningKindExpression {
			t.Fatalf("normalization audit payload for %s: source=%+v target=%+v merged=%+v",
				sourceID, audit.SourcePayload, audit.TargetPayload, audit.MergedPayload)
		}
	}
	crossAudit := loadV8ConflictAuditRow(t, st, "memory_to_learning", "m_expr")
	if crossAudit.TargetID != "l_expr" || crossAudit.TargetPayload["kind"] != LearningKindExpression ||
		crossAudit.MergedPayload["kind"] != LearningKindExpression {
		t.Fatalf("cross-domain merge audit = %+v", crossAudit)
	}

	single, err := st.GetLearningItem("l_single")
	if err != nil || single.Kind != LearningKindSkill {
		t.Fatalf("single alias read = %+v err=%v", single, err)
	}
	var persistedKind string
	if err := st.db.QueryRow(`SELECT kind FROM learning_items WHERE id = 'l_single'`).Scan(&persistedKind); err != nil {
		t.Fatalf("read persisted normalized kind: %v", err)
	}
	if persistedKind != LearningKindSkill {
		t.Fatalf("persisted legacy kind = %q, want %q", persistedKind, LearningKindSkill)
	}
}

func TestLearningReadPathsNormalizeLegacyKindAliases(t *testing.T) {
	st := openTestStore(t)
	scope := "qq:group:read-alias"
	_, err := st.db.Exec(`INSERT INTO learning_items
		(id, scope, kind, title, content, confidence, status, created_at)
		VALUES ('legacy_style', ?, 'style', '旧读取别名', '读取兼容表达', 0.8, 'active', ?)`, scope, dbTimeValue(time.Date(2025, 5, 1, 0, 0, 0, 0, time.UTC)))
	if err != nil {
		t.Fatalf("insert legacy kind fixture: %v", err)
	}

	got, err := st.GetLearningItem("legacy_style")
	if err != nil || got.Kind != LearningKindExpression {
		t.Fatalf("GetLearningItem legacy kind = %+v err=%v", got, err)
	}
	items, err := st.ListLearningItems(scope, "", 10)
	if err != nil || len(items) != 1 || items[0].Kind != LearningKindExpression {
		t.Fatalf("ListLearningItems legacy kind = %+v err=%v", items, err)
	}
	feedback, err := st.RecordLearningFeedbackAt("legacy_style", true, time.Date(2025, 5, 2, 0, 0, 0, 0, time.UTC), 0.5)
	if err != nil || feedback.Kind != LearningKindExpression {
		t.Fatalf("RecordLearningFeedbackAt legacy kind = %+v err=%v", feedback, err)
	}
}

func containsMigrationTestString(values []string, want string) bool {
	for _, value := range values {
		if value == want {
			return true
		}
	}
	return false
}
