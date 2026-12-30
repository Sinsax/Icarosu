package store

import (
	"database/sql"
	"fmt"
	"strings"
)

// v9ColumnSpec 描述由 v9 增补的列。使用运行时探测而非裸 ALTER，保证人工补列或
// 部分迁移库（schema_version 尚为 8，但已有部分 v9 列）也能安全幂等完成迁移。
type v9ColumnSpec struct {
	table      string
	column     string
	definition string
}

func v9ColumnSpecs() []v9ColumnSpec {
	return []v9ColumnSpec{
		{"memory_items", "frozen", "INTEGER NOT NULL DEFAULT 0"},
		{"memory_items", "supersedes_id", "TEXT NOT NULL DEFAULT ''"},
		{"learning_items", "frozen", "INTEGER NOT NULL DEFAULT 0"},
		{"learning_items", "supersedes_id", "TEXT NOT NULL DEFAULT ''"},
		{"learning_items", "source_event_id", "TEXT NOT NULL DEFAULT ''"},
		{"learning_items", "source_message_seq", "INTEGER NOT NULL DEFAULT 0"},
		{"learning_items", "write_source", "TEXT NOT NULL DEFAULT 'legacy'"},
		{"learning_items", "observed_at", "DATETIME"},
		{"learning_items", "updated_at", "DATETIME"},
	}
}

// v9AuditColumnSpecs 覆盖人工补表/部分迁移留下的不完整审计表；新表创建后这些列已存在，
// ensureColumnTx 会按 PRAGMA 结果跳过，不产生重复 ALTER。
func v9AuditColumnSpecs() []v9ColumnSpec {
	return []v9ColumnSpec{
		{"cognitive_governance_audits", "domain", "TEXT NOT NULL DEFAULT ''"},
		{"cognitive_governance_audits", "action", "TEXT NOT NULL DEFAULT ''"},
		{"cognitive_governance_audits", "scope", "TEXT NOT NULL DEFAULT ''"},
		{"cognitive_governance_audits", "target_id", "TEXT NOT NULL DEFAULT ''"},
		{"cognitive_governance_audits", "related_id", "TEXT NOT NULL DEFAULT ''"},
		{"cognitive_governance_audits", "supersedes_id", "TEXT NOT NULL DEFAULT ''"},
		{"cognitive_governance_audits", "before_status", "TEXT NOT NULL DEFAULT ''"},
		{"cognitive_governance_audits", "after_status", "TEXT NOT NULL DEFAULT ''"},
		{"cognitive_governance_audits", "source_event_id", "TEXT NOT NULL DEFAULT ''"},
		{"cognitive_governance_audits", "source_message_seq", "INTEGER NOT NULL DEFAULT 0"},
		{"cognitive_governance_audits", "actor_ref", "TEXT NOT NULL DEFAULT ''"},
		{"cognitive_governance_audits", "reason", "TEXT NOT NULL DEFAULT ''"},
		{"cognitive_governance_audits", "cross_scope", "INTEGER NOT NULL DEFAULT 0"},
		{"cognitive_governance_audits", "created_at", "DATETIME NOT NULL DEFAULT '1970-01-01T00:00:00.000000000Z'"},
	}
}

// v9SchemaStatements 返回不含 ALTER 的幂等建表/索引语句；列增补由 migrateV9Tx 探测后执行。
func v9SchemaStatements() []string {
	return []string{
		`CREATE TABLE IF NOT EXISTS cognitive_governance_audits (
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			domain TEXT NOT NULL,
			action TEXT NOT NULL,
			scope TEXT NOT NULL,
			target_id TEXT NOT NULL,
			related_id TEXT NOT NULL DEFAULT '',
			supersedes_id TEXT NOT NULL DEFAULT '',
			before_status TEXT NOT NULL DEFAULT '',
			after_status TEXT NOT NULL DEFAULT '',
			source_event_id TEXT NOT NULL DEFAULT '',
			source_message_seq INTEGER NOT NULL DEFAULT 0,
			actor_ref TEXT NOT NULL DEFAULT '',
			reason TEXT NOT NULL DEFAULT '',
			cross_scope INTEGER NOT NULL DEFAULT 0,
			created_at DATETIME NOT NULL
		)`,
		`CREATE INDEX IF NOT EXISTS idx_memory_items_governance
			ON memory_items(scope, status, frozen)`,
		`CREATE INDEX IF NOT EXISTS idx_learning_items_governance
			ON learning_items(scope, status, frozen)`,
		`CREATE INDEX IF NOT EXISTS idx_memory_items_supersedes
			ON memory_items(scope, supersedes_id)`,
		`CREATE INDEX IF NOT EXISTS idx_learning_items_supersedes
			ON learning_items(scope, supersedes_id)`,
		`CREATE INDEX IF NOT EXISTS idx_cognitive_audits_scope
			ON cognitive_governance_audits(domain, scope, created_at DESC)`,
		`CREATE INDEX IF NOT EXISTS idx_cognitive_audits_target
			ON cognitive_governance_audits(target_id)`,
	}
}

func ensureColumnTx(tx *sql.Tx, spec v9ColumnSpec) error {
	rows, err := tx.Query(`PRAGMA table_info(` + spec.table + `)`)
	if err != nil {
		return fmt.Errorf("inspect %s columns: %w", spec.table, err)
	}
	exists := false
	for rows.Next() {
		var cid, notNull, pk int
		var name, dataType string
		var defaultValue any
		if err := rows.Scan(&cid, &name, &dataType, &notNull, &defaultValue, &pk); err != nil {
			_ = rows.Close()
			return fmt.Errorf("scan %s columns: %w", spec.table, err)
		}
		if strings.EqualFold(strings.TrimSpace(name), spec.column) {
			exists = true
		}
	}
	if err := rows.Err(); err != nil {
		_ = rows.Close()
		return fmt.Errorf("iterate %s columns: %w", spec.table, err)
	}
	if err := rows.Close(); err != nil {
		return err
	}
	if exists {
		return nil
	}
	if _, err := tx.Exec(`ALTER TABLE ` + spec.table + ` ADD COLUMN ` + spec.column + ` ` + spec.definition); err != nil {
		return fmt.Errorf("add %s.%s: %w", spec.table, spec.column, err)
	}
	return nil
}

// migrateV9Tx 先幂等补齐 v9 列、表与索引，再统一旧 learning 行的时间格式与写来源。
func migrateV9Tx(tx *sql.Tx) error {
	statements := v9SchemaStatements()
	if len(statements) == 0 {
		return fmt.Errorf("migrate v9 schema: no statements")
	}
	// 先建审计表，再探测补齐 memory/learning/audit 三处列，最后建索引，兼容
	// “部分 DDL 已执行但 version 仍为 8”的数据库。
	if _, err := tx.Exec(statements[0]); err != nil {
		return fmt.Errorf("migrate v9 audit table: %w", err)
	}
	for _, spec := range append(v9ColumnSpecs(), v9AuditColumnSpecs()...) {
		if err := ensureColumnTx(tx, spec); err != nil {
			return err
		}
	}
	for _, statement := range statements[1:] {
		if _, err := tx.Exec(statement); err != nil {
			return fmt.Errorf("migrate v9 schema: %w", err)
		}
	}

	rows, err := tx.Query(`SELECT id, created_at, observed_at, updated_at, last_used_at FROM learning_items`)
	if err != nil {
		return fmt.Errorf("read learning timestamps: %w", err)
	}
	type pending struct {
		id       string
		created  string
		observed string
		updated  string
		lastUsed any
	}
	var updates []pending
	for rows.Next() {
		var id string
		var createdRaw, observedRaw, updatedRaw, lastUsedRaw any
		if err := rows.Scan(&id, &createdRaw, &observedRaw, &updatedRaw, &lastUsedRaw); err != nil {
			_ = rows.Close()
			return fmt.Errorf("scan learning timestamps: %w", err)
		}
		created, observed, updated, lastUsed, hasLast := resolveMemoryMigrationTimes(createdRaw, observedRaw, updatedRaw, lastUsedRaw)
		createdText := created.UTC().Format(dbTimeLayout)
		observedText := observed.UTC().Format(dbTimeLayout)
		updatedText := updated.UTC().Format(dbTimeLayout)
		var lastUsedValue any
		lastUsedText := ""
		if hasLast {
			lastUsedValue = lastUsed.UTC().Format(dbTimeLayout)
			lastUsedText = lastUsedValue.(string)
		}
		if rawString(createdRaw) != createdText || rawString(observedRaw) != observedText ||
			rawString(updatedRaw) != updatedText || rawString(lastUsedRaw) != lastUsedText {
			updates = append(updates, pending{
				id:       id,
				created:  createdText,
				observed: observedText,
				updated:  updatedText,
				lastUsed: lastUsedValue,
			})
		}
	}
	if err := rows.Err(); err != nil {
		_ = rows.Close()
		return fmt.Errorf("iterate learning timestamps: %w", err)
	}
	if err := rows.Close(); err != nil {
		return err
	}
	for _, u := range updates {
		if _, err := tx.Exec(`UPDATE learning_items
			SET created_at = ?, observed_at = ?, updated_at = ?, last_used_at = ?
			WHERE id = ?`, u.created, u.observed, u.updated, u.lastUsed, u.id); err != nil {
			return fmt.Errorf("normalize learning timestamp %q: %w", u.id, err)
		}
	}
	// 历史行没有显式写入来源时统一标记为 legacy；新行由各写入口提供具体来源。
	if _, err := tx.Exec(`UPDATE learning_items SET write_source = 'legacy' WHERE TRIM(write_source) = ''`); err != nil {
		return fmt.Errorf("normalize learning write source: %w", err)
	}
	return nil
}
