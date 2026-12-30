package store

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync/atomic"
	"time"
	"unicode"
)

// 长期记忆状态常量。状态只描述条目生命周期，不参与检索排序。
const (
	MemoryStatusActive     = "active"
	MemoryStatusSuperseded = "superseded"
	MemoryStatusArchived   = "archived"
	MemoryStatusDeleted    = "deleted"
)

// 长期记忆的最小类型集：世界/用户/群组的事实、偏好、Episode 与人物相关事实。
const (
	MemoryKindFact       = "fact"
	MemoryKindPreference = "preference"
	MemoryKindEpisode    = "episode"
	MemoryKindProfile    = "profile"
)

// dbTimeLayout 是长期记忆时间字段的统一存储格式：UTC、固定纳秒宽度。
// 固定宽度保证字符串比较与时间顺序一致，同时 SQLite 的日期函数可以直接解析。
const dbTimeLayout = "2006-01-02T15:04:05.000000000Z"

// MemoryItemRecord 是分层记忆条目。
type MemoryItemRecord struct {
	ID                string
	Scope             string
	Kind              string
	Content           string
	Tags              []string
	Source            string
	Confidence        float64
	Strength          float64
	UseCount          int
	SuccessCount      int
	FailureCount      int
	EmotionalSalience float64
	LastUsedAt        time.Time
	CreatedAt         time.Time

	Status           string
	SourceEventID    string
	SourceMessageSeq int
	WriteSource      string
	ObservedAt       time.Time
	UpdatedAt        time.Time
	Frozen           bool
	SupersedesID     string

	// Score 与 Snippet 只在检索结果中填充：Score 越大越相关，Snippet 是带高亮的截断片段。
	Score   float64
	Snippet string
}

// memoryItemColumns 是所有读取路径共享的列清单。
const memoryItemColumns = `id, scope, kind, content, tags, source, confidence, strength,
	use_count, success_count, failure_count, emotional_salience, last_used_at, created_at,
	status, source_event_id, source_message_seq, write_source, observed_at, updated_at,
	frozen, supersedes_id`

// ValidMemoryStatus 报告 status 是否为受支持的长期记忆状态。
func ValidMemoryStatus(status string) bool {
	switch strings.ToLower(strings.TrimSpace(status)) {
	case MemoryStatusActive, MemoryStatusSuperseded, MemoryStatusArchived, MemoryStatusDeleted:
		return true
	default:
		return false
	}
}

// IsCanonicalMemoryKind 报告 kind 是否属于最小长期记忆类型集。
func IsCanonicalMemoryKind(kind string) bool {
	switch strings.ToLower(strings.TrimSpace(kind)) {
	case MemoryKindFact, MemoryKindPreference, MemoryKindEpisode, MemoryKindProfile:
		return true
	default:
		return false
	}
}

// normalizeMemoryKindRead 把历史别名归一为规范类型；不属于 memory 的类型返回空串。
func normalizeMemoryKindRead(kind string) string {
	switch strings.ToLower(strings.TrimSpace(kind)) {
	case MemoryKindFact, "knowledge":
		return MemoryKindFact
	case MemoryKindPreference, "pref", "prefer":
		return MemoryKindPreference
	case MemoryKindEpisode, "event", "summary":
		return MemoryKindEpisode
	case MemoryKindProfile, "relationship", "relation", "person":
		return MemoryKindProfile
	default:
		return ""
	}
}

// normalizeMemoryKindForWrite 只接受规范类型集；旧别名与其他语义在写入口显式拒绝，
// 避免 fact/preference 继续扩散到 learning，或 expression/skill 混入 memory。
func normalizeMemoryKindForWrite(kind string) (string, error) {
	k := strings.ToLower(strings.TrimSpace(kind))
	if k == "" {
		return MemoryKindFact, nil
	}
	if IsCanonicalMemoryKind(k) {
		return k, nil
	}
	if legacy := normalizeMemoryKindRead(k); legacy != "" {
		return "", fmt.Errorf("memory kind %q is a legacy alias; use canonical kind %q", kind, legacy)
	}
	return "", fmt.Errorf("invalid memory kind %q; allowed memory kinds are fact, preference, episode, profile", kind)
}

// validateMemoryScope 拒绝空控制字符与过长的 scope。空串语义由调用方决定：
// 严格召回把空 scope 当作“无匹配”，管理查询把空 scope 当作跨会话。
func validateMemoryScope(scope string) error {
	if scope == "" {
		return nil
	}
	if len([]rune(scope)) > 256 {
		return fmt.Errorf("memory scope is too long")
	}
	for _, r := range scope {
		if r == 0 || unicode.IsControl(r) {
			return fmt.Errorf("memory scope contains invalid control characters")
		}
	}
	return nil
}

// dbTimeValue 把时间格式化为 UTC 定宽文本；零值写成 NULL。
func dbTimeValue(t time.Time) any {
	if t.IsZero() {
		return nil
	}
	return t.UTC().Format(dbTimeLayout)
}

var memoryIDSeq atomic.Uint64

func newMemoryID() string {
	return fmt.Sprintf("mem_%d_%d", time.Now().UnixNano(), memoryIDSeq.Add(1))
}

// SaveMemoryItem 写入一条记忆；若同 scope+content 已存在则返回既有 ID，不重复插入。
func (s *Store) SaveMemoryItem(item MemoryItemRecord) (string, error) {
	item.Scope = strings.TrimSpace(item.Scope)
	item.Content = strings.TrimSpace(item.Content)
	if item.Scope == "" {
		return "", fmt.Errorf("memory scope is required")
	}
	if err := validateMemoryScope(item.Scope); err != nil {
		return "", err
	}
	if item.Content == "" {
		return "", fmt.Errorf("memory content is required")
	}
	kind, err := normalizeMemoryKindForWrite(item.Kind)
	if err != nil {
		return "", err
	}
	item.Kind = kind

	status := strings.ToLower(strings.TrimSpace(item.Status))
	if status == "" {
		status = MemoryStatusActive
	}
	if !ValidMemoryStatus(status) {
		return "", fmt.Errorf("invalid memory status %q", item.Status)
	}
	item.Status = status

	if item.SourceMessageSeq < 0 {
		return "", fmt.Errorf("memory source_message_seq must not be negative")
	}
	item.SourceEventID = strings.TrimSpace(item.SourceEventID)
	item.SupersedesID = strings.TrimSpace(item.SupersedesID)
	if len([]rune(item.SupersedesID)) > 256 {
		return "", fmt.Errorf("memory supersedes_id is too long")
	}
	if item.SupersedesID != "" {
		return "", fmt.Errorf("memory supersedes_id is managed by correction governance; use memory_correct")
	}
	item.WriteSource = strings.TrimSpace(item.WriteSource)
	if item.WriteSource == "" {
		item.WriteSource = "direct"
	}
	if item.ID == "" {
		item.ID = newMemoryID()
	}
	if item.CreatedAt.IsZero() {
		item.CreatedAt = time.Now()
	}
	if item.ObservedAt.IsZero() {
		item.ObservedAt = item.CreatedAt
	}
	if item.UpdatedAt.IsZero() {
		item.UpdatedAt = item.CreatedAt
	}
	item.Confidence = clamp(item.Confidence, 0, 1)
	item.Strength = clamp(item.Strength, 0, 2)
	item.EmotionalSalience = clamp(item.EmotionalSalience, 0, 1)
	if item.Tags == nil {
		item.Tags = []string{}
	}
	tags, err := json.Marshal(item.Tags)
	if err != nil {
		return "", fmt.Errorf("encode memory tags: %w", err)
	}
	frozen := 0
	if item.Frozen {
		frozen = 1
	}
	res, err := s.db.Exec(`
		INSERT INTO memory_items
			(id, scope, kind, content, tags, source, confidence, strength,
			 use_count, success_count, failure_count, emotional_salience, last_used_at, created_at,
			 status, source_event_id, source_message_seq, write_source, observed_at, updated_at,
			 frozen, supersedes_id)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(scope, content) DO NOTHING
	`, item.ID, item.Scope, item.Kind, item.Content, string(tags), item.Source,
		item.Confidence, item.Strength, item.UseCount, item.SuccessCount, item.FailureCount,
		item.EmotionalSalience, dbTimeValue(item.LastUsedAt), dbTimeValue(item.CreatedAt),
		item.Status, item.SourceEventID, item.SourceMessageSeq, item.WriteSource,
		dbTimeValue(item.ObservedAt), dbTimeValue(item.UpdatedAt), frozen, item.SupersedesID)
	if err != nil {
		return "", fmt.Errorf("save memory item: %w", err)
	}
	if affected, err := res.RowsAffected(); err == nil && affected == 0 {
		var existingID, existingStatus string
		var existingFrozen int
		if err := s.db.QueryRow(`SELECT id, status, frozen FROM memory_items WHERE scope = ? AND content = ?`, item.Scope, item.Content).Scan(&existingID, &existingStatus, &existingFrozen); err != nil {
			return "", fmt.Errorf("load existing memory item: %w", err)
		}
		if existingFrozen != 0 || strings.ToLower(existingStatus) != MemoryStatusActive {
			return "", fmt.Errorf("memory item with same content is in protected state (%s); use correction or restore", existingStatus)
		}
		return existingID, nil
	}
	return item.ID, nil
}

// FindMemoryItems 按 scope 与关键词检索 active 记忆，走 FTS5/BM25 或短词 LIKE 回退。
// 空 scope 返回空结果，保持回合内召回的会话隔离语义。
func (s *Store) FindMemoryItems(scope, query, kind string, limit int) ([]MemoryItemRecord, error) {
	if strings.TrimSpace(scope) == "" {
		return []MemoryItemRecord{}, nil
	}
	res, err := s.SearchMemoryItems(MemorySearchOptions{
		Scope:  scope,
		Query:  query,
		Kind:   kind,
		Status: MemoryStatusActive,
		Limit:  limit,
	})
	if err != nil {
		return nil, err
	}
	return res.Items, nil
}

// FindMemoryItemsForReview 是管理/调试查询：scope 为空时跨 scope、状态不过滤，
// 其余过滤与排序语义与 SearchMemoryItems 一致。
func (s *Store) FindMemoryItemsForReview(scope, query, kind string, limit int) ([]MemoryItemRecord, error) {
	res, err := s.SearchMemoryItems(MemorySearchOptions{
		Scope: scope,
		Query: query,
		Kind:  kind,
		Limit: limit,
	})
	if err != nil {
		return nil, err
	}
	return res.Items, nil
}

// ListMemoryItems 列出某个 scope 最近的记忆。
func (s *Store) ListMemoryItems(scope string, limit int) ([]MemoryItemRecord, error) {
	if limit <= 0 {
		limit = 20
	}
	rows, err := s.db.Query(`
		SELECT `+memoryItemColumns+`
		FROM memory_items WHERE scope = ? ORDER BY created_at DESC LIMIT ?
	`, scope, limit)
	if err != nil {
		return nil, fmt.Errorf("list memory items: %w", err)
	}
	defer rows.Close()
	return scanMemoryItems(rows)
}

// GetMemoryItem 按 ID 读取一条记忆；不存在时返回零值且 err 为 nil。
func (s *Store) GetMemoryItem(id string) (MemoryItemRecord, error) {
	var r MemoryItemRecord
	row := s.db.QueryRow(`SELECT `+memoryItemColumns+` FROM memory_items WHERE id = ?`, id)
	if err := scanMemoryItemRow(row, &r); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return MemoryItemRecord{}, nil
		}
		return MemoryItemRecord{}, fmt.Errorf("get memory item: %w", err)
	}
	return r, nil
}

// TouchMemoryItem 强化一条记忆：使用次数 +1、strength 提升。
func (s *Store) TouchMemoryItem(id string, boost float64) error {
	return s.RecordMemoryFeedback(id, true, boost, 0)
}

// RecordMemoryFeedback 分开记录“已使用”与成功/失败反馈，并更新情绪显著度。
// strength 始终限制在 [0, 2]，避免无限增长压过后续排序。
func (s *Store) RecordMemoryFeedback(id string, success bool, strengthDelta, salienceDelta float64) error {
	return s.RecordMemoryFeedbackAt(id, success, strengthDelta, salienceDelta, time.Now())
}

// RecordMemoryFeedbackAt 与 RecordMemoryFeedback 相同，但允许调用方注入反馈时间，
// 以保证插件内的可注入时钟与热记忆 TTL/recency 语义一致。
func (s *Store) RecordMemoryFeedbackAt(id string, success bool, strengthDelta, salienceDelta float64, at time.Time) error {
	if at.IsZero() {
		at = time.Now()
	}
	now := dbTimeValue(at)
	successInc, failureInc := 0, 1
	if success {
		successInc = 1
		failureInc = 0
	}
	_, err := s.db.Exec(`
		UPDATE memory_items
		SET use_count = use_count + 1,
		    success_count = success_count + ?,
		    failure_count = failure_count + ?,
		    strength = MIN(2.0, MAX(0.0, strength + ?)),
		    emotional_salience = MIN(1.0, MAX(0.0, emotional_salience + ?)),
		    last_used_at = ?,
		    updated_at = ?
		WHERE id = ? AND status = ? AND frozen = 0
	`, successInc, failureInc, strengthDelta, salienceDelta, now, now, id, MemoryStatusActive)
	if err != nil {
		return fmt.Errorf("record memory feedback: %w", err)
	}
	return nil
}

// ListAllMemoryItems 导出某个 scope 的全部长期记忆。
func (s *Store) ListAllMemoryItems(scope string) ([]MemoryItemRecord, error) {
	rows, err := s.db.Query(`
		SELECT `+memoryItemColumns+`
		FROM memory_items WHERE scope = ? ORDER BY confidence DESC, strength DESC, created_at DESC
	`, scope)
	if err != nil {
		return nil, fmt.Errorf("list all memory items: %w", err)
	}
	defer rows.Close()
	return scanMemoryItems(rows)
}

// DeleteMemoryItem 删除一条记忆；FTS 同步由 SQLite 触发器完成。
func (s *Store) DeleteMemoryItem(id string) error {
	if _, err := s.db.Exec(`DELETE FROM memory_items WHERE id = ?`, id); err != nil {
		return fmt.Errorf("delete memory item: %w", err)
	}
	return nil
}

// normalizeMemoryItemTimestampsTx 把 v8 迁移回填的历史时间统一为定宽 UTC 格式。
// 旧版本通过驱动绑定写入的时间是 Go 的 time.String() 格式，SQLite 日期函数无法解析；
// 在迁移事务内用 Go 解析后重写，保证时间范围过滤对旧行也一致生效。
func normalizeMemoryItemTimestampsTx(tx *sql.Tx) error {
	rows, err := tx.Query(`SELECT id, created_at, observed_at, updated_at, last_used_at, source, write_source
		FROM memory_items`)
	if err != nil {
		return fmt.Errorf("read memory timestamps: %w", err)
	}
	type pending struct {
		id          string
		created     string
		observed    string
		updated     string
		lastUsed    any
		writeSource string
	}
	var updates []pending
	for rows.Next() {
		var id string
		var createdRaw, observedRaw, updatedRaw, lastUsedRaw any
		var source, writeSource string
		if err := rows.Scan(&id, &createdRaw, &observedRaw, &updatedRaw, &lastUsedRaw, &source, &writeSource); err != nil {
			_ = rows.Close()
			return fmt.Errorf("scan memory timestamps: %w", err)
		}
		created, observed, updated, lastUsed, hasLastUsed := resolveMemoryMigrationTimes(
			createdRaw, observedRaw, updatedRaw, lastUsedRaw,
		)
		createdText := created.UTC().Format(dbTimeLayout)
		observedText := observed.UTC().Format(dbTimeLayout)
		updatedText := updated.UTC().Format(dbTimeLayout)
		var lastUsedValue any
		lastUsedText := ""
		if hasLastUsed {
			lastUsedValue = lastUsed.UTC().Format(dbTimeLayout)
			lastUsedText = lastUsedValue.(string)
		}
		normalizedWriteSource := legacyMemoryWriteSource(source, writeSource)
		if rawString(createdRaw) != createdText ||
			rawString(observedRaw) != observedText ||
			rawString(updatedRaw) != updatedText ||
			rawString(lastUsedRaw) != lastUsedText ||
			writeSource != normalizedWriteSource {
			updates = append(updates, pending{
				id:          id,
				created:     createdText,
				observed:    observedText,
				updated:     updatedText,
				lastUsed:    lastUsedValue,
				writeSource: normalizedWriteSource,
			})
		}
	}
	if err := rows.Err(); err != nil {
		_ = rows.Close()
		return fmt.Errorf("iterate memory timestamps: %w", err)
	}
	if err := rows.Close(); err != nil {
		return err
	}
	for _, u := range updates {
		if _, err := tx.Exec(`UPDATE memory_items
			SET created_at = ?, observed_at = ?, updated_at = ?, last_used_at = ?, write_source = ?
			WHERE id = ?`, u.created, u.observed, u.updated, u.lastUsed, u.writeSource, u.id); err != nil {
			return fmt.Errorf("normalize memory timestamp %q: %w", u.id, err)
		}
	}
	return nil
}

func rawString(v any) string {
	switch t := v.(type) {
	case string:
		return t
	case []byte:
		return string(t)
	case time.Time:
		return t.UTC().Format(dbTimeLayout)
	default:
		return ""
	}
}

func memoryTimeValue(v any) (time.Time, bool) {
	switch t := v.(type) {
	case time.Time:
		if t.IsZero() {
			return time.Time{}, false
		}
		return t, true
	case string:
		return parseMemoryTime(t)
	case []byte:
		return parseMemoryTime(string(t))
	default:
		return time.Time{}, false
	}
}

func parseMemoryTime(raw string) (time.Time, bool) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return time.Time{}, false
	}
	layouts := []string{
		dbTimeLayout,
		time.RFC3339Nano,
		time.RFC3339,
		"2006-01-02 15:04:05.999999999 -0700 MST",
		"2006-01-02 15:04:05.999999999-07:00",
		"2006-01-02 15:04:05.999999999 -0700",
		"2006-01-02 15:04:05.999999999",
		"2006-01-02 15:04:05",
		"2006-01-02",
	}
	for _, layout := range layouts {
		if t, err := time.Parse(layout, raw); err == nil {
			return t, true
		}
	}
	return time.Time{}, false
}

type memoryItemScanner interface {
	Scan(dest ...any) error
}

func scanMemoryItemRow(scanner memoryItemScanner, r *MemoryItemRecord) error {
	_, err := scanMemoryItemRowWithTags(scanner, r)
	return err
}

func scanMemoryItemRowWithTags(scanner memoryItemScanner, r *MemoryItemRecord) (string, error) {
	var tagsJSON string
	var lastUsed, observedAt, updatedAt *time.Time
	var frozen int
	if err := scanner.Scan(&r.ID, &r.Scope, &r.Kind, &r.Content, &tagsJSON, &r.Source,
		&r.Confidence, &r.Strength, &r.UseCount, &r.SuccessCount, &r.FailureCount,
		&r.EmotionalSalience, &lastUsed, &r.CreatedAt,
		&r.Status, &r.SourceEventID, &r.SourceMessageSeq, &r.WriteSource, &observedAt, &updatedAt,
		&frozen, &r.SupersedesID); err != nil {
		return "", err
	}
	r.Frozen = frozen != 0
	r.Tags = decodeMemoryTags(tagsJSON)
	if lastUsed != nil {
		r.LastUsedAt = *lastUsed
	}
	if observedAt != nil {
		r.ObservedAt = *observedAt
	}
	if updatedAt != nil {
		r.UpdatedAt = *updatedAt
	}
	return tagsJSON, nil
}

func scanMemoryItems(rows interface {
	Next() bool
	Scan(...any) error
	Err() error
}) ([]MemoryItemRecord, error) {
	var out []MemoryItemRecord
	for rows.Next() {
		var r MemoryItemRecord
		if err := scanMemoryItemRow(rows, &r); err != nil {
			return nil, fmt.Errorf("scan memory item: %w", err)
		}
		out = append(out, r)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return out, nil
}

func decodeMemoryTags(raw string) []string {
	var tags []string
	if err := json.Unmarshal([]byte(raw), &tags); err != nil {
		return nil
	}
	if tags == nil {
		return []string{}
	}
	return tags
}

func clamp(v, min, max float64) float64 {
	if v < min {
		return min
	}
	if v > max {
		return max
	}
	return v
}

func nullableTime(t time.Time) any {
	if t.IsZero() {
		return nil
	}
	return t
}
