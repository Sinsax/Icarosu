package store

import (
	"database/sql"
	"path/filepath"
	"testing"
	"time"

	"icarosu/internal/config"
)

func TestMigrationV8NormalizesLegacyMemoryTimestampsAndProvenance(t *testing.T) {
	dsn := filepath.Join(t.TempDir(), "v7-timestamps.db")
	db := openLegacyV7RawDB(t, dsn)
	execLegacySQL(t, db,
		`INSERT INTO memory_items
			(id, scope, kind, content, tags, source, last_used_at, created_at)
			VALUES ('m_mixed', 'qq:group:time', 'fact', '混合旧时间格式', '[]', 'chat',
			 'not-a-time', '2025-01-01 00:00:00 +0000 UTC')`,
		`INSERT INTO memory_items
			(id, scope, kind, content, tags, source, last_used_at, created_at)
			VALUES ('m_empty_created', 'qq:group:time', 'pref', '创建时间缺失', '[]', '',
			 '2025-02-03 04:05:06 +0000 UTC', '')`,
		`INSERT INTO memory_items
			(id, scope, kind, content, tags, source, last_used_at, created_at)
			VALUES ('m_rfc3339', 'qq:group:time', 'episode', '带时区历史时间', '[]', 'github',
			 NULL, '2025-06-01T12:34:56+08:00')`,
		`INSERT INTO learning_items
			(id, scope, kind, title, content, confidence, status, last_used_at, created_at)
			VALUES ('l_fact', 'qq:group:time', 'fact', '学习迁入事实', '学习迁入保留迁移来源',
			 0.8, 'active', '2025-07-03 00:00:00 +0000 UTC', '2025-07-01 00:00:00 +0000 UTC')`,
	)
	if err := db.Close(); err != nil {
		t.Fatalf("close raw db: %v", err)
	}

	st, err := Open(config.StoreConfig{Driver: "sqlite", DSN: dsn})
	if err != nil {
		t.Fatalf("migrate v7 to v8: %v", err)
	}

	type rawTimes struct {
		created, observed, updated string
		lastUsed                   sql.NullString
		writeSource                string
	}
	readRawTimes := func(id string) rawTimes {
		t.Helper()
		var out rawTimes
		err := st.db.QueryRow(`SELECT CAST(created_at AS TEXT), CAST(observed_at AS TEXT), CAST(updated_at AS TEXT),
			CAST(last_used_at AS TEXT), write_source FROM memory_items WHERE id = ?`, id).Scan(
			&out.created, &out.observed, &out.updated, &out.lastUsed, &out.writeSource,
		)
		if err != nil {
			t.Fatalf("read normalized timestamps %s: %v", id, err)
		}
		return out
	}

	mixed := readRawTimes("m_mixed")
	if mixed.created != "2025-01-01T00:00:00.000000000Z" ||
		mixed.observed != mixed.created || mixed.updated != mixed.created {
		t.Fatalf("m_mixed normalized timestamps = %+v", mixed)
	}
	if mixed.lastUsed.Valid || mixed.writeSource != "legacy:chat" {
		t.Fatalf("m_mixed last_used/write_source = %+v", mixed)
	}

	empty := readRawTimes("m_empty_created")
	const epoch = "1970-01-01T00:00:00.000000000Z"
	if empty.created != epoch || empty.observed != epoch || empty.updated != epoch {
		t.Fatalf("m_empty_created fallback timestamps = %+v", empty)
	}
	if !empty.lastUsed.Valid || empty.lastUsed.String != "2025-02-03T04:05:06.000000000Z" ||
		empty.writeSource != "legacy" {
		t.Fatalf("m_empty_created last_used/write_source = %+v", empty)
	}

	rfc := readRawTimes("m_rfc3339")
	const rfcUTC = "2025-06-01T04:34:56.000000000Z"
	if rfc.created != rfcUTC || rfc.observed != rfcUTC || rfc.updated != rfcUTC {
		t.Fatalf("m_rfc3339 UTC normalization = %+v", rfc)
	}
	if rfc.lastUsed.Valid || rfc.writeSource != "legacy:github" {
		t.Fatalf("m_rfc3339 last_used/write_source = %+v", rfc)
	}

	migratedLearning := readRawTimes("mem_legacy_l_fact")
	if migratedLearning.created != "2025-07-01T00:00:00.000000000Z" ||
		migratedLearning.observed != migratedLearning.created ||
		migratedLearning.updated != "2025-07-03T00:00:00.000000000Z" {
		t.Fatalf("migrated learning timestamps = %+v", migratedLearning)
	}
	if !migratedLearning.lastUsed.Valid || migratedLearning.lastUsed.String != "2025-07-03T00:00:00.000000000Z" {
		t.Fatalf("migrated learning last_used = %+v", migratedLearning.lastUsed)
	}
	if migratedLearning.writeSource != migrationV8LearningWriteSource {
		t.Fatalf("migration provenance was overwritten: %q", migratedLearning.writeSource)
	}

	list, err := st.ListMemoryItems("qq:group:time", 20)
	if err != nil || len(list) != 4 {
		t.Fatalf("ListMemoryItems after normalization: len=%d err=%v", len(list), err)
	}
	all, err := st.ListAllMemoryItems("qq:group:time")
	if err != nil || len(all) != 4 {
		t.Fatalf("ListAllMemoryItems after normalization: len=%d err=%v", len(all), err)
	}
	for _, item := range all {
		if item.CreatedAt.IsZero() || item.ObservedAt.IsZero() || item.UpdatedAt.IsZero() {
			t.Fatalf("normalized memory has zero timestamp: %+v", item)
		}
	}
	if err := st.Close(); err != nil {
		t.Fatalf("close migrated store: %v", err)
	}

	st, err = Open(config.StoreConfig{Driver: "sqlite", DSN: dsn})
	if err != nil {
		t.Fatalf("reopen migrated store: %v", err)
	}
	defer func() { _ = st.Close() }()
	reopened := readRawTimes("m_mixed")
	if reopened != mixed {
		t.Fatalf("timestamp normalization changed across reopen: before=%+v after=%+v", mixed, reopened)
	}
}

func TestResolveMemoryMigrationTimesFallbackRules(t *testing.T) {
	observedAt := time.Date(2025, 1, 2, 3, 4, 5, 0, time.UTC)
	created, observed, updated, lastUsed, hasLastUsed := resolveMemoryMigrationTimes(
		"not-a-time", observedAt.Format(time.RFC3339), nil, "also-invalid",
	)
	if !created.Equal(observedAt) || !observed.Equal(observedAt) || !updated.Equal(observedAt) {
		t.Fatalf("observed fallback mismatch: created=%v observed=%v updated=%v", created, observed, updated)
	}
	if hasLastUsed || !lastUsed.IsZero() {
		t.Fatalf("invalid last_used must remain NULL: lastUsed=%v has=%v", lastUsed, hasLastUsed)
	}

	updatedAt := observedAt.Add(2 * time.Hour)
	created, observed, updated, _, _ = resolveMemoryMigrationTimes(nil, "bad", updatedAt, nil)
	if !created.Equal(updatedAt) || !observed.Equal(updatedAt) || !updated.Equal(updatedAt) {
		t.Fatalf("updated fallback mismatch: created=%v observed=%v updated=%v", created, observed, updated)
	}

	epoch := time.Date(1970, 1, 1, 0, 0, 0, 0, time.UTC)
	for _, raw := range []any{nil, "", "bad", time.Time{}} {
		created, observed, updated, lastUsed, hasLastUsed := resolveMemoryMigrationTimes(raw, raw, raw, raw)
		if !created.Equal(epoch) || !observed.Equal(epoch) || !updated.Equal(epoch) || hasLastUsed || !lastUsed.IsZero() {
			t.Fatalf("epoch fallback for raw=%#v mismatch: %v %v %v %v %v", raw, created, observed, updated, lastUsed, hasLastUsed)
		}
	}
}
