package store

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"sort"
	"strconv"
	"strings"
	"time"
)

// migrateV8Tx 在 v8 DDL 之后、写入 schema_version 之前完成所有数据搬运与索引重建。
// 整个函数只使用调用方传入的同一个事务：先读清候选行并关闭 rows，再做写入，最后才创建
// FTS 虚拟表和触发器，避免迁移期间触发器与回填互相争用 rowid。
func migrateV8Tx(tx *sql.Tx) error {
	memoryRows, err := loadMemoryMigrationRowsTx(tx)
	if err != nil {
		return err
	}
	if err := normalizeLearningKindsV8Tx(tx); err != nil {
		return err
	}
	learningRows, err := loadLearningMigrationRowsTx(tx)
	if err != nil {
		return err
	}
	if err := migrateMemoryToLearningV8Tx(tx, memoryRows, learningRows); err != nil {
		return err
	}
	if err := migrateLearningToMemoryV8Tx(tx); err != nil {
		return err
	}
	if err := normalizeMemoryKindsV8Tx(tx); err != nil {
		return err
	}
	if err := normalizeMemoryItemTimestampsTx(tx); err != nil {
		return err
	}
	return createMemoryFTSAfterMigrationTx(tx)
}

const (
	migrationV8LearningWriteSource           = "migration.v8.learning"
	migrationV8LearningPinnedWriteSource     = "migration.v8.learning.pinned"
	migrationV8LearningCandidateWriteSource  = "migration.v8.learning.candidate"
	migrationV8LearningArchivedWriteSource   = "migration.v8.learning.archived"
	migrationV8LearningDeletedWriteSource    = "migration.v8.learning.deleted"
	migrationV8LearningUnknownWriteSource    = "migration.v8.learning.unknown_status"
	migrationV8UnknownMemoryKindWriteSource  = "migration.v8.unknown_kind"
	migrationV8UnknownMemoryKindFallbackTime = "1970-01-01T00:00:00.000000000Z"
)

type memoryMigrationRow struct {
	ID                string
	Scope             string
	Kind              string
	Content           string
	Tags              string
	Source            string
	Confidence        float64
	Strength          float64
	UseCount          int
	SuccessCount      int
	FailureCount      int
	EmotionalSalience float64
	LastUsedAt        time.Time
	HasLastUsed       bool
	CreatedAt         time.Time
	Status            string
	SourceEventID     string
	SourceMessageSeq  int
	WriteSource       string
	ObservedAt        time.Time
	UpdatedAt         time.Time
	Raw               map[string]any
}

type learningMigrationRow struct {
	ID           string
	Scope        string
	Kind         string
	Title        string
	Content      string
	Trigger      string
	ToolHints    string
	Tags         string
	Confidence   float64
	Status       string
	UseCount     int
	SuccessCount int
	FailureCount int
	LastUsedAt   time.Time
	HasLastUsed  bool
	CreatedAt    time.Time
	Raw          map[string]any
}

type learningConflictKey struct {
	scope   string
	kind    string
	content string
}

func loadMemoryMigrationRowsTx(tx *sql.Tx) ([]*memoryMigrationRow, error) {
	// 时间列显式 CAST 为 TEXT，避免 SQLite 驱动按 DATETIME 声明类型提前把旧字符串
	// 归一成 time.Time，从而在冲突审计 load 阶段丢失迁移前的原始载荷。
	raws, err := queryMigrationRowsTx(tx, `SELECT id, scope, kind, content, tags, source, confidence, strength,
		use_count, success_count, failure_count, emotional_salience,
		CAST(last_used_at AS TEXT) AS last_used_at, CAST(created_at AS TEXT) AS created_at,
		status, source_event_id, source_message_seq, write_source,
		CAST(observed_at AS TEXT) AS observed_at, CAST(updated_at AS TEXT) AS updated_at
		FROM memory_items ORDER BY id ASC`)
	if err != nil {
		return nil, fmt.Errorf("read memory rows for v8 migration: %w", err)
	}
	out := make([]*memoryMigrationRow, 0, len(raws))
	for _, raw := range raws {
		created, observed, updated, lastUsed, hasLastUsed := resolveMemoryMigrationTimes(
			raw["created_at"], raw["observed_at"], raw["updated_at"], raw["last_used_at"],
		)
		source := strings.TrimSpace(migrationRowString(raw, "source"))
		writeSource := legacyMemoryWriteSource(source, migrationRowString(raw, "write_source"))
		out = append(out, &memoryMigrationRow{
			ID:                migrationRowString(raw, "id"),
			Scope:             migrationRowString(raw, "scope"),
			Kind:              migrationRowString(raw, "kind"),
			Content:           migrationRowString(raw, "content"),
			Tags:              migrationRowString(raw, "tags"),
			Source:            source,
			Confidence:        migrationRowFloat(raw, "confidence"),
			Strength:          migrationRowFloat(raw, "strength"),
			UseCount:          migrationRowInt(raw, "use_count"),
			SuccessCount:      migrationRowInt(raw, "success_count"),
			FailureCount:      migrationRowInt(raw, "failure_count"),
			EmotionalSalience: migrationRowFloat(raw, "emotional_salience"),
			LastUsedAt:        lastUsed,
			HasLastUsed:       hasLastUsed,
			CreatedAt:         created,
			Status:            migrationRowString(raw, "status"),
			SourceEventID:     migrationRowString(raw, "source_event_id"),
			SourceMessageSeq:  migrationRowInt(raw, "source_message_seq"),
			WriteSource:       writeSource,
			ObservedAt:        observed,
			UpdatedAt:         updated,
			Raw:               raw,
		})
	}
	return out, nil
}

func loadLearningMigrationRowsTx(tx *sql.Tx) ([]*learningMigrationRow, error) {
	raws, err := queryMigrationRowsTx(tx, `SELECT
		id, scope, kind, title, content, trigger, tool_hints, tags, confidence, status,
		use_count, success_count, failure_count,
		CAST(last_used_at AS TEXT) AS last_used_at, CAST(created_at AS TEXT) AS created_at
		FROM learning_items ORDER BY id ASC`)
	if err != nil {
		return nil, fmt.Errorf("read learning rows for v8 migration: %w", err)
	}
	epoch := time.Date(1970, 1, 1, 0, 0, 0, 0, time.UTC)
	out := make([]*learningMigrationRow, 0, len(raws))
	for _, raw := range raws {
		created, ok := migrationRowTime(raw, "created_at")
		if !ok {
			created = epoch
		}
		lastUsed, hasLastUsed := migrationRowTime(raw, "last_used_at")
		out = append(out, &learningMigrationRow{
			ID:           migrationRowString(raw, "id"),
			Scope:        migrationRowString(raw, "scope"),
			Kind:         migrationRowString(raw, "kind"),
			Title:        migrationRowString(raw, "title"),
			Content:      migrationRowString(raw, "content"),
			Trigger:      migrationRowString(raw, "trigger"),
			ToolHints:    migrationRowString(raw, "tool_hints"),
			Tags:         migrationRowString(raw, "tags"),
			Confidence:   migrationRowFloat(raw, "confidence"),
			Status:       migrationRowString(raw, "status"),
			UseCount:     migrationRowInt(raw, "use_count"),
			SuccessCount: migrationRowInt(raw, "success_count"),
			FailureCount: migrationRowInt(raw, "failure_count"),
			LastUsedAt:   lastUsed,
			HasLastUsed:  hasLastUsed,
			CreatedAt:    created,
			Raw:          raw,
		})
	}
	return out, nil
}

func queryMigrationRowsTx(tx *sql.Tx, query string) ([]map[string]any, error) {
	rows, err := tx.Query(query)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	columns, err := rows.Columns()
	if err != nil {
		return nil, err
	}
	var out []map[string]any
	for rows.Next() {
		values := make([]any, len(columns))
		dest := make([]any, len(columns))
		for i := range values {
			dest[i] = &values[i]
		}
		if err := rows.Scan(dest...); err != nil {
			return nil, err
		}
		row := make(map[string]any, len(columns))
		for i, name := range columns {
			row[name] = migrationAuditValue(values[i])
		}
		out = append(out, row)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return out, nil
}

func migrationAuditValue(v any) any {
	switch t := v.(type) {
	case []byte:
		return string(t)
	case time.Time:
		return t.UTC().Format(dbTimeLayout)
	default:
		return t
	}
}

func migrationRowString(row map[string]any, key string) string {
	v := row[key]
	switch t := v.(type) {
	case nil:
		return ""
	case string:
		return t
	case []byte:
		return string(t)
	case time.Time:
		return t.UTC().Format(dbTimeLayout)
	default:
		return fmt.Sprint(t)
	}
}

func migrationRowInt(row map[string]any, key string) int {
	switch t := row[key].(type) {
	case int64:
		return int(t)
	case int:
		return t
	case float64:
		return int(t)
	case string:
		n, _ := strconv.Atoi(strings.TrimSpace(t))
		return n
	case []byte:
		n, _ := strconv.Atoi(strings.TrimSpace(string(t)))
		return n
	default:
		return 0
	}
}

func migrationRowFloat(row map[string]any, key string) float64 {
	switch t := row[key].(type) {
	case float64:
		return t
	case int64:
		return float64(t)
	case int:
		return float64(t)
	case string:
		n, _ := strconv.ParseFloat(strings.TrimSpace(t), 64)
		return n
	case []byte:
		n, _ := strconv.ParseFloat(strings.TrimSpace(string(t)), 64)
		return n
	default:
		return 0
	}
}

func migrationRowTime(row map[string]any, key string) (time.Time, bool) {
	t, ok := memoryTimeValue(row[key])
	if !ok || t.IsZero() {
		return time.Time{}, false
	}
	return t.UTC(), true
}

func resolveMemoryMigrationTimes(createdRaw, observedRaw, updatedRaw, lastUsedRaw any) (created, observed, updated, lastUsed time.Time, hasLastUsed bool) {
	created, okCreated := memoryTimeValue(createdRaw)
	observed, okObserved := memoryTimeValue(observedRaw)
	updated, okUpdated := memoryTimeValue(updatedRaw)
	if !okCreated {
		switch {
		case okObserved:
			created = observed
		case okUpdated:
			created = updated
		default:
			created = time.Date(1970, 1, 1, 0, 0, 0, 0, time.UTC)
		}
	}
	if !okObserved {
		observed = created
	}
	if !okUpdated {
		updated = observed
	}
	lastUsed, hasLastUsed = memoryTimeValue(lastUsedRaw)
	if !hasLastUsed {
		lastUsed = time.Time{}
	}
	return created.UTC(), observed.UTC(), updated.UTC(), lastUsed.UTC(), hasLastUsed
}

func legacyMemoryWriteSource(source, current string) string {
	current = strings.TrimSpace(current)
	if current != "" && !strings.EqualFold(current, "legacy") {
		return current
	}
	source = strings.TrimSpace(source)
	if source == "" {
		return "legacy"
	}
	return "legacy:" + source
}

func normalizeLearningKindRead(kind string) string {
	switch strings.ToLower(strings.TrimSpace(kind)) {
	case "expression", "style", "style_expression", "phrase", "meme":
		return LearningKindExpression
	case "jargon", "slang", "term", "abbreviation":
		return LearningKindJargon
	case "skill", "procedure", "workflow":
		return LearningKindSkill
	default:
		return ""
	}
}

// normalizeLearningKindsV8Tx 在双向迁移前先把旧 learning kind 别名归一为规范类型。
// 归一后落入同一 (scope, kind, content) 键的行按内容冲突规则合并并写审计；非重复行
// 只做持久化归一。此步骤必须在 memory -> learning 构建索引前执行，否则旧别名行与
// 迁入的规范类型行会被误判为两条可并存记录。
func normalizeLearningKindsV8Tx(tx *sql.Tx) error {
	rows, err := loadLearningMigrationRowsTx(tx)
	if err != nil {
		return err
	}
	sort.Slice(rows, func(i, j int) bool { return rows[i].ID < rows[j].ID })

	groups := make(map[learningConflictKey][]*learningMigrationRow)
	for _, row := range rows {
		canonical := normalizeLearningKindRead(row.Kind)
		if canonical == "" {
			continue
		}
		key := learningConflictKey{scope: row.Scope, kind: canonical, content: row.Content}
		groups[key] = append(groups[key], row)
	}

	keys := make([]learningConflictKey, 0, len(groups))
	for key := range groups {
		keys = append(keys, key)
	}
	sort.Slice(keys, func(i, j int) bool {
		if keys[i].scope != keys[j].scope {
			return keys[i].scope < keys[j].scope
		}
		if keys[i].kind != keys[j].kind {
			return keys[i].kind < keys[j].kind
		}
		return keys[i].content < keys[j].content
	})

	for _, key := range keys {
		group := groups[key]
		target := group[0]
		// 若分组里已有规范拼写，优先保留该行作为目标，避免先改其它行触发唯一索引冲突。
		for _, candidate := range group {
			if strings.TrimSpace(candidate.Kind) == key.kind {
				target = candidate
				break
			}
		}

		canonicalTarget := *target
		canonicalTarget.Kind = key.kind
		canonicalTarget.Raw = nil
		if target.Kind != key.kind {
			if err := updateLearningMigrationRowTx(tx, &canonicalTarget); err != nil {
				return fmt.Errorf("normalize v8 learning kind %q for %q: %w", target.Kind, target.ID, err)
			}
		}

		for _, source := range group {
			if source.ID == target.ID {
				continue
			}
			targetPayload := canonicalTarget.auditPayload()
			merged := mergeLearningRows(canonicalTarget, *source)
			merged.ID = target.ID
			merged.Kind = key.kind
			merged.Raw = nil
			if err := updateLearningMigrationRowTx(tx, &merged); err != nil {
				return fmt.Errorf("merge normalized v8 learning %q into %q: %w", source.ID, target.ID, err)
			}
			if err := recordMigrationConflictTx(tx,
				"learning_kind_normalization", "learning_items", source.ID,
				"learning_items", target.ID, "content_conflict",
				source.auditPayload(), targetPayload, merged.auditPayload(),
			); err != nil {
				return err
			}
			if err := deleteMigrationSourceRowTx(tx, "learning_items", source.ID); err != nil {
				return err
			}
			canonicalTarget = merged
		}
	}
	return nil
}

func learningStatusFromMemory(status string) string {
	switch strings.ToLower(strings.TrimSpace(status)) {
	case MemoryStatusActive:
		return LearningStatusActive
	case MemoryStatusArchived, MemoryStatusDeleted, MemoryStatusSuperseded:
		return LearningStatusArchived
	case "":
		return LearningStatusActive
	default:
		return LearningStatusArchived
	}
}

func memoryStatusStrengthWriteSourceFromLearning(status string) (string, float64, string) {
	switch strings.ToLower(strings.TrimSpace(status)) {
	case LearningStatusActive:
		return MemoryStatusActive, 1.0, migrationV8LearningWriteSource
	case LearningStatusPinned:
		return MemoryStatusActive, 1.5, migrationV8LearningPinnedWriteSource
	case LearningStatusCandidate:
		return MemoryStatusArchived, 1.0, migrationV8LearningCandidateWriteSource
	case "archived":
		return MemoryStatusArchived, 1.0, migrationV8LearningArchivedWriteSource
	case "deleted":
		return MemoryStatusArchived, 1.0, migrationV8LearningDeletedWriteSource
	default:
		return MemoryStatusArchived, 1.0, migrationV8LearningUnknownWriteSource
	}
}

func migrateMemoryToLearningV8Tx(tx *sql.Tx, memoryRows []*memoryMigrationRow, learningRows []*learningMigrationRow) error {
	learningByID := make(map[string]*learningMigrationRow, len(learningRows))
	learningByKey := make(map[learningConflictKey]string, len(learningRows))
	takenIDs := make(map[string]struct{}, len(learningRows))
	for _, row := range learningRows {
		copyRow := *row
		learningByID[row.ID] = &copyRow
		learningByKey[learningConflictKey{scope: row.Scope, kind: row.Kind, content: row.Content}] = row.ID
		takenIDs[row.ID] = struct{}{}
	}

	for _, source := range memoryRows {
		learningKind := normalizeLearningKindRead(source.Kind)
		if learningKind == "" {
			continue
		}
		incoming := learningRowFromMemoryV8(source, learningKind)
		key := learningConflictKey{scope: incoming.Scope, kind: incoming.Kind, content: incoming.Content}
		if targetID, ok := learningByKey[key]; ok {
			target := *learningByID[targetID]
			targetPayload := target.auditPayload()
			merged := mergeLearningRows(target, *incoming)
			merged.ID = targetID
			if err := updateLearningMigrationRowTx(tx, &merged); err != nil {
				return fmt.Errorf("merge v8 memory %q into learning %q: %w", source.ID, targetID, err)
			}
			mergedPayload := merged.auditPayload()
			if err := recordMigrationConflictTx(tx,
				"memory_to_learning", "memory_items", source.ID,
				"learning_items", targetID, "content_conflict",
				source.auditPayload(), targetPayload, mergedPayload,
			); err != nil {
				return err
			}
			mergedCopy := merged
			learningByID[targetID] = &mergedCopy
			if err := deleteMigrationSourceRowTx(tx, "memory_items", source.ID); err != nil {
				return err
			}
			continue
		}

		baseID := "learn_legacy_" + source.ID
		collision := learningByID[baseID]
		targetID := uniqueMigrationTargetID(baseID, takenIDs)
		incoming.ID = targetID
		if err := insertLearningMigrationRowTx(tx, incoming); err != nil {
			return fmt.Errorf("move v8 memory %q to learning %q: %w", source.ID, targetID, err)
		}
		if collision != nil {
			if err := recordMigrationConflictTx(tx,
				"memory_to_learning", "memory_items", source.ID,
				"learning_items", targetID, "id_collision",
				source.auditPayload(), collision.auditPayload(), incoming.auditPayload(),
			); err != nil {
				return err
			}
		}
		learningByID[targetID] = incoming
		learningByKey[key] = targetID
		takenIDs[targetID] = struct{}{}
		if err := deleteMigrationSourceRowTx(tx, "memory_items", source.ID); err != nil {
			return err
		}
	}
	return nil
}

func migrateLearningToMemoryV8Tx(tx *sql.Tx) error {
	memoryRows, err := loadMemoryMigrationRowsTx(tx)
	if err != nil {
		return err
	}
	learningRows, err := loadLearningMigrationRowsTx(tx)
	if err != nil {
		return err
	}
	memoryByID := make(map[string]*memoryMigrationRow, len(memoryRows))
	memoryByKey := make(map[learningConflictKey]string, len(memoryRows))
	takenIDs := make(map[string]struct{}, len(memoryRows))
	for _, row := range memoryRows {
		copyRow := *row
		memoryByID[row.ID] = &copyRow
		memoryByKey[learningConflictKey{scope: row.Scope, content: row.Content}] = row.ID
		takenIDs[row.ID] = struct{}{}
	}

	for _, source := range learningRows {
		memoryKind := normalizeMemoryKindRead(source.Kind)
		if memoryKind == "" {
			continue
		}
		incoming := memoryRowFromLearningV8(source, memoryKind)
		key := learningConflictKey{scope: incoming.Scope, content: incoming.Content}
		if targetID, ok := memoryByKey[key]; ok {
			target := *memoryByID[targetID]
			targetPayload := target.auditPayload()
			merged := mergeMemoryRows(target, *incoming)
			merged.ID = targetID
			if err := updateMemoryMigrationRowTx(tx, &merged); err != nil {
				return fmt.Errorf("merge v8 learning %q into memory %q: %w", source.ID, targetID, err)
			}
			mergedPayload := merged.auditPayload()
			if err := recordMigrationConflictTx(tx,
				"learning_to_memory", "learning_items", source.ID,
				"memory_items", targetID, "content_conflict",
				source.auditPayload(), targetPayload, mergedPayload,
			); err != nil {
				return err
			}
			mergedCopy := merged
			memoryByID[targetID] = &mergedCopy
			if err := deleteMigrationSourceRowTx(tx, "learning_items", source.ID); err != nil {
				return err
			}
			continue
		}

		baseID := "mem_legacy_" + source.ID
		collision := memoryByID[baseID]
		targetID := uniqueMigrationTargetID(baseID, takenIDs)
		incoming.ID = targetID
		if err := insertMemoryMigrationRowTx(tx, incoming); err != nil {
			return fmt.Errorf("move v8 learning %q to memory %q: %w", source.ID, targetID, err)
		}
		if collision != nil {
			if err := recordMigrationConflictTx(tx,
				"learning_to_memory", "learning_items", source.ID,
				"memory_items", targetID, "id_collision",
				source.auditPayload(), collision.auditPayload(), incoming.auditPayload(),
			); err != nil {
				return err
			}
		}
		memoryByID[targetID] = incoming
		memoryByKey[key] = targetID
		takenIDs[targetID] = struct{}{}
		if err := deleteMigrationSourceRowTx(tx, "learning_items", source.ID); err != nil {
			return err
		}
	}
	return nil
}

func learningRowFromMemoryV8(source *memoryMigrationRow, kind string) *learningMigrationRow {
	return &learningMigrationRow{
		ID:           "learn_legacy_" + source.ID,
		Scope:        source.Scope,
		Kind:         kind,
		Content:      source.Content,
		ToolHints:    "[]",
		Tags:         source.Tags,
		Confidence:   source.Confidence,
		Status:       learningStatusFromMemory(source.Status),
		UseCount:     source.UseCount,
		SuccessCount: source.SuccessCount,
		FailureCount: source.FailureCount,
		LastUsedAt:   source.LastUsedAt,
		HasLastUsed:  source.HasLastUsed,
		CreatedAt:    source.CreatedAt,
	}
}

func memoryRowFromLearningV8(source *learningMigrationRow, kind string) *memoryMigrationRow {
	status, strength, writeSource := memoryStatusStrengthWriteSourceFromLearning(source.Status)
	updatedAt := source.CreatedAt
	if source.HasLastUsed && source.LastUsedAt.After(updatedAt) {
		updatedAt = source.LastUsedAt
	}
	return &memoryMigrationRow{
		ID:            "mem_legacy_" + source.ID,
		Scope:         source.Scope,
		Kind:          kind,
		Content:       source.Content,
		Tags:          source.Tags,
		Source:        "learning",
		Confidence:    source.Confidence,
		Strength:      strength,
		UseCount:      source.UseCount,
		SuccessCount:  source.SuccessCount,
		FailureCount:  source.FailureCount,
		LastUsedAt:    source.LastUsedAt,
		HasLastUsed:   source.HasLastUsed,
		CreatedAt:     source.CreatedAt,
		Status:        status,
		WriteSource:   writeSource,
		ObservedAt:    source.CreatedAt,
		UpdatedAt:     updatedAt,
		SourceEventID: "",
	}
}

func uniqueMigrationTargetID(base string, taken map[string]struct{}) string {
	if _, exists := taken[base]; !exists {
		return base
	}
	for suffix := 2; ; suffix++ {
		candidate := fmt.Sprintf("%s_v8_%d", base, suffix)
		if _, exists := taken[candidate]; !exists {
			return candidate
		}
	}
}

func updateMemoryMigrationRowTx(tx *sql.Tx, row *memoryMigrationRow) error {
	_, err := tx.Exec(`UPDATE memory_items SET
		scope = ?, kind = ?, content = ?, tags = ?, source = ?, confidence = ?, strength = ?,
		use_count = ?, success_count = ?, failure_count = ?, emotional_salience = ?,
		last_used_at = ?, created_at = ?, status = ?, source_event_id = ?, source_message_seq = ?,
		write_source = ?, observed_at = ?, updated_at = ?
		WHERE id = ?`,
		row.Scope, row.Kind, row.Content, row.Tags, row.Source, row.Confidence, row.Strength,
		row.UseCount, row.SuccessCount, row.FailureCount, row.EmotionalSalience,
		dbTimeValue(row.LastUsedAt), dbTimeValue(row.CreatedAt), row.Status, row.SourceEventID,
		row.SourceMessageSeq, row.WriteSource, dbTimeValue(row.ObservedAt), dbTimeValue(row.UpdatedAt), row.ID)
	return err
}

func insertMemoryMigrationRowTx(tx *sql.Tx, row *memoryMigrationRow) error {
	_, err := tx.Exec(`INSERT INTO memory_items
		(id, scope, kind, content, tags, source, confidence, strength,
		 use_count, success_count, failure_count, emotional_salience, last_used_at, created_at,
		 status, source_event_id, source_message_seq, write_source, observed_at, updated_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		row.ID, row.Scope, row.Kind, row.Content, row.Tags, row.Source, row.Confidence, row.Strength,
		row.UseCount, row.SuccessCount, row.FailureCount, row.EmotionalSalience,
		dbTimeValue(row.LastUsedAt), dbTimeValue(row.CreatedAt), row.Status, row.SourceEventID,
		row.SourceMessageSeq, row.WriteSource, dbTimeValue(row.ObservedAt), dbTimeValue(row.UpdatedAt))
	return err
}

func updateLearningMigrationRowTx(tx *sql.Tx, row *learningMigrationRow) error {
	_, err := tx.Exec(`UPDATE learning_items SET
		scope = ?, kind = ?, title = ?, content = ?, trigger = ?, tool_hints = ?, tags = ?,
		confidence = ?, status = ?, use_count = ?, success_count = ?, failure_count = ?,
		last_used_at = ?, created_at = ?
		WHERE id = ?`,
		row.Scope, row.Kind, row.Title, row.Content, row.Trigger, row.ToolHints, row.Tags,
		row.Confidence, row.Status, row.UseCount, row.SuccessCount, row.FailureCount,
		dbTimeValue(row.LastUsedAt), dbTimeValue(row.CreatedAt), row.ID)
	return err
}

func insertLearningMigrationRowTx(tx *sql.Tx, row *learningMigrationRow) error {
	_, err := tx.Exec(`INSERT INTO learning_items
		(id, scope, kind, title, content, trigger, tool_hints, tags, confidence, status,
		 use_count, success_count, failure_count, last_used_at, created_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		row.ID, row.Scope, row.Kind, row.Title, row.Content, row.Trigger, row.ToolHints, row.Tags,
		row.Confidence, row.Status, row.UseCount, row.SuccessCount, row.FailureCount,
		dbTimeValue(row.LastUsedAt), dbTimeValue(row.CreatedAt))
	return err
}

func deleteMigrationSourceRowTx(tx *sql.Tx, table, id string) error {
	switch table {
	case "memory_items", "learning_items":
	default:
		return fmt.Errorf("unsupported v8 migration source table %q", table)
	}
	if _, err := tx.Exec(`DELETE FROM `+table+` WHERE id = ?`, id); err != nil {
		return fmt.Errorf("delete migrated source %s/%q: %w", table, id, err)
	}
	return nil
}

func mergeMemoryRows(target, incoming memoryMigrationRow) memoryMigrationRow {
	merged := target
	merged.ID = target.ID
	merged.Scope = target.Scope
	merged.Kind = target.Kind
	merged.Content = target.Content
	merged.Tags = encodeMigrationStringList(mergeMigrationStringLists(target.Tags, incoming.Tags))
	merged.Confidence = maxFloat(target.Confidence, incoming.Confidence)
	merged.Strength = maxFloat(target.Strength, incoming.Strength)
	merged.UseCount = maxInt(target.UseCount, incoming.UseCount)
	merged.SuccessCount = maxInt(target.SuccessCount, incoming.SuccessCount)
	merged.FailureCount = maxInt(target.FailureCount, incoming.FailureCount)
	merged.EmotionalSalience = maxFloat(target.EmotionalSalience, incoming.EmotionalSalience)
	merged.CreatedAt = earliestMigrationTime(target.CreatedAt, incoming.CreatedAt)
	merged.ObservedAt = earliestMigrationTime(target.ObservedAt, incoming.ObservedAt)
	merged.UpdatedAt = latestMigrationTime(target.UpdatedAt, incoming.UpdatedAt)
	merged.Status = moreRestrictiveMemoryStatus(target.Status, incoming.Status)
	if target.Source != "" {
		merged.Source = target.Source
		if target.WriteSource != "" {
			merged.WriteSource = target.WriteSource
		}
	} else if incoming.Source != "" {
		merged.Source = incoming.Source
		if incoming.WriteSource != "" {
			merged.WriteSource = incoming.WriteSource
		}
	}
	if target.SourceEventID == "" {
		merged.SourceEventID = incoming.SourceEventID
	}
	merged.SourceMessageSeq = maxInt(target.SourceMessageSeq, incoming.SourceMessageSeq)
	if merged.WriteSource == "" {
		merged.WriteSource = legacyMemoryWriteSource(merged.Source, "")
	}
	if target.HasLastUsed && incoming.HasLastUsed {
		if incoming.LastUsedAt.After(target.LastUsedAt) {
			merged.LastUsedAt = incoming.LastUsedAt
		}
		merged.HasLastUsed = true
	} else if incoming.HasLastUsed {
		merged.LastUsedAt = incoming.LastUsedAt
		merged.HasLastUsed = true
	}
	merged.Raw = nil
	return merged
}

func mergeLearningRows(target, incoming learningMigrationRow) learningMigrationRow {
	merged := target
	merged.ID = target.ID
	merged.Scope = target.Scope
	merged.Kind = target.Kind
	merged.Content = target.Content
	if strings.TrimSpace(target.Title) == "" {
		merged.Title = incoming.Title
	}
	if strings.TrimSpace(target.Trigger) == "" {
		merged.Trigger = incoming.Trigger
	}
	merged.ToolHints = encodeMigrationStringList(mergeMigrationStringLists(target.ToolHints, incoming.ToolHints))
	merged.Tags = encodeMigrationStringList(mergeMigrationStringLists(target.Tags, incoming.Tags))
	merged.Confidence = maxFloat(target.Confidence, incoming.Confidence)
	merged.UseCount = maxInt(target.UseCount, incoming.UseCount)
	merged.SuccessCount = maxInt(target.SuccessCount, incoming.SuccessCount)
	merged.FailureCount = maxInt(target.FailureCount, incoming.FailureCount)
	merged.CreatedAt = earliestMigrationTime(target.CreatedAt, incoming.CreatedAt)
	merged.Status = moreRestrictiveLearningStatus(target.Status, incoming.Status)
	if target.HasLastUsed && incoming.HasLastUsed {
		if incoming.LastUsedAt.After(target.LastUsedAt) {
			merged.LastUsedAt = incoming.LastUsedAt
		}
		merged.HasLastUsed = true
	} else if incoming.HasLastUsed {
		merged.LastUsedAt = incoming.LastUsedAt
		merged.HasLastUsed = true
	}
	merged.Raw = nil
	return merged
}

func earliestMigrationTime(a, b time.Time) time.Time {
	if a.IsZero() {
		return b
	}
	if b.IsZero() || a.Before(b) {
		return a
	}
	return b
}

func latestMigrationTime(a, b time.Time) time.Time {
	if a.IsZero() {
		return b
	}
	if b.IsZero() || b.Before(a) {
		return a
	}
	return b
}

func maxInt(a, b int) int {
	if a > b {
		return a
	}
	return b
}

func mergeMigrationStringLists(first, second string) []string {
	a := decodeMigrationStringList(first)
	b := decodeMigrationStringList(second)
	seen := make(map[string]struct{}, len(a)+len(b))
	out := make([]string, 0, len(a)+len(b))
	for _, list := range [][]string{a, b} {
		for _, item := range list {
			if item == "" {
				continue
			}
			if _, exists := seen[item]; exists {
				continue
			}
			seen[item] = struct{}{}
			out = append(out, item)
		}
	}
	return out
}

func decodeMigrationStringList(raw string) []string {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return nil
	}
	var out []string
	if err := json.Unmarshal([]byte(raw), &out); err != nil {
		return nil
	}
	return out
}

func encodeMigrationStringList(values []string) string {
	if values == nil {
		values = []string{}
	}
	encoded, err := json.Marshal(values)
	if err != nil {
		return "[]"
	}
	return string(encoded)
}

func moreRestrictiveMemoryStatus(a, b string) string {
	a = strings.ToLower(strings.TrimSpace(a))
	b = strings.ToLower(strings.TrimSpace(b))
	if !ValidMemoryStatus(a) {
		a = MemoryStatusArchived
	}
	if !ValidMemoryStatus(b) {
		b = MemoryStatusArchived
	}
	if memoryStatusRestrictionRank(b) > memoryStatusRestrictionRank(a) {
		return b
	}
	return a
}

func memoryStatusRestrictionRank(status string) int {
	switch status {
	case MemoryStatusDeleted:
		return 4
	case MemoryStatusArchived:
		return 3
	case MemoryStatusSuperseded:
		return 2
	case MemoryStatusActive:
		return 1
	default:
		return 3
	}
}

func moreRestrictiveLearningStatus(a, b string) string {
	a = strings.ToLower(strings.TrimSpace(a))
	b = strings.ToLower(strings.TrimSpace(b))
	if !ValidLearningStatus(a) {
		a = LearningStatusArchived
	}
	if !ValidLearningStatus(b) {
		b = LearningStatusArchived
	}
	if learningStatusRestrictionRank(b) > learningStatusRestrictionRank(a) {
		return b
	}
	return a
}

func learningStatusRestrictionRank(status string) int {
	switch status {
	case LearningStatusArchived:
		return 4
	case LearningStatusPinned:
		return 3
	case LearningStatusActive:
		return 2
	case LearningStatusCandidate:
		return 1
	default:
		return 4
	}
}

func (r *memoryMigrationRow) auditPayload() map[string]any {
	if r.Raw != nil {
		return cloneMigrationPayload(r.Raw)
	}
	var lastUsed any
	if r.HasLastUsed {
		lastUsed = r.LastUsedAt.UTC().Format(dbTimeLayout)
	}
	return map[string]any{
		"id": r.ID, "scope": r.Scope, "kind": r.Kind, "content": r.Content,
		"tags": r.Tags, "source": r.Source, "confidence": r.Confidence, "strength": r.Strength,
		"use_count": r.UseCount, "success_count": r.SuccessCount, "failure_count": r.FailureCount,
		"emotional_salience": r.EmotionalSalience, "last_used_at": lastUsed,
		"created_at": r.CreatedAt.UTC().Format(dbTimeLayout), "status": r.Status,
		"source_event_id": r.SourceEventID, "source_message_seq": r.SourceMessageSeq,
		"write_source": r.WriteSource, "observed_at": r.ObservedAt.UTC().Format(dbTimeLayout),
		"updated_at": r.UpdatedAt.UTC().Format(dbTimeLayout),
	}
}

func (r *learningMigrationRow) auditPayload() map[string]any {
	if r.Raw != nil {
		return cloneMigrationPayload(r.Raw)
	}
	var lastUsed any
	if r.HasLastUsed {
		lastUsed = r.LastUsedAt.UTC().Format(dbTimeLayout)
	}
	return map[string]any{
		"id": r.ID, "scope": r.Scope, "kind": r.Kind, "title": r.Title, "content": r.Content,
		"trigger": r.Trigger, "tool_hints": r.ToolHints, "tags": r.Tags,
		"confidence": r.Confidence, "status": r.Status, "use_count": r.UseCount,
		"success_count": r.SuccessCount, "failure_count": r.FailureCount,
		"last_used_at": lastUsed, "created_at": r.CreatedAt.UTC().Format(dbTimeLayout),
	}
}

func cloneMigrationPayload(source map[string]any) map[string]any {
	out := make(map[string]any, len(source))
	for key, value := range source {
		out[key] = value
	}
	return out
}

func recordMigrationConflictTx(tx *sql.Tx, direction, sourceTable, sourceID, targetTable, targetID, conflictType string, sourcePayload, targetPayload, mergedPayload map[string]any) error {
	sourceJSON, err := json.Marshal(sourcePayload)
	if err != nil {
		return fmt.Errorf("encode v8 migration source payload: %w", err)
	}
	targetJSON, err := json.Marshal(targetPayload)
	if err != nil {
		return fmt.Errorf("encode v8 migration target payload: %w", err)
	}
	mergedJSON, err := json.Marshal(mergedPayload)
	if err != nil {
		return fmt.Errorf("encode v8 migration merged payload: %w", err)
	}
	_, err = tx.Exec(`INSERT INTO memory_v8_migration_conflicts
		(direction, source_table, source_id, target_table, target_id, conflict_type,
		 source_payload, target_payload, merged_payload, schema_version, created_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		direction, sourceTable, sourceID, targetTable, targetID, conflictType,
		string(sourceJSON), string(targetJSON), string(mergedJSON), 8, dbTimeValue(time.Now().UTC()))
	if err != nil {
		return fmt.Errorf("record v8 migration conflict %s/%s: %w", sourceID, conflictType, err)
	}
	return nil
}

func normalizeMemoryKindsV8Tx(tx *sql.Tx) error {
	rows, err := loadMemoryMigrationRowsTx(tx)
	if err != nil {
		return err
	}
	sort.Slice(rows, func(i, j int) bool { return rows[i].ID < rows[j].ID })
	for _, row := range rows {
		updated := *row
		canonical := normalizeMemoryKindRead(row.Kind)
		if canonical == "" {
			updated.Kind = MemoryKindEpisode
			updated.Status = MemoryStatusArchived
			updated.WriteSource = migrationV8UnknownMemoryKindWriteSource
		} else {
			updated.Kind = canonical
		}
		if updated.Kind == row.Kind && updated.Status == row.Status && updated.WriteSource == row.WriteSource {
			continue
		}
		updated.Raw = nil
		if err := updateMemoryMigrationRowTx(tx, &updated); err != nil {
			return fmt.Errorf("normalize v8 memory kind %q: %w", row.ID, err)
		}
	}
	return nil
}

func createMemoryFTSAfterMigrationTx(tx *sql.Tx) error {
	statements := []string{
		`DROP TRIGGER IF EXISTS memory_items_fts_ai`,
		`DROP TRIGGER IF EXISTS memory_items_fts_ad`,
		`DROP TRIGGER IF EXISTS memory_items_fts_au`,
		`DROP TABLE IF EXISTS memory_items_fts`,
	}
	statements = append(statements, memoryFTSIndexStatements(true)...)
	for _, stmt := range statements {
		if _, err := tx.Exec(stmt); err != nil {
			return fmt.Errorf("create v8 memory fts index: %w", err)
		}
	}
	return nil
}
