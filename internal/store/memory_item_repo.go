package store

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"time"
)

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
}

// SaveMemoryItem 写入一条记忆；若同 scope+content 已存在则返回既有 ID，不重复插入。
func (s *Store) SaveMemoryItem(item MemoryItemRecord) (string, error) {
	if item.ID == "" {
		item.ID = fmt.Sprintf("mem_%d", time.Now().UnixNano())
	}
	if item.Kind == "" {
		item.Kind = "fact"
	}
	if item.CreatedAt.IsZero() {
		item.CreatedAt = time.Now()
	}
	item.Confidence = clamp(item.Confidence, 0, 1)
	item.Strength = clamp(item.Strength, 0, 2)
	item.EmotionalSalience = clamp(item.EmotionalSalience, 0, 1)
	tags, err := json.Marshal(item.Tags)
	if err != nil {
		return "", fmt.Errorf("encode memory tags: %w", err)
	}
	res, err := s.db.Exec(`
		INSERT INTO memory_items
			(id, scope, kind, content, tags, source, confidence, strength,
			 use_count, success_count, failure_count, emotional_salience, last_used_at, created_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(scope, content) DO NOTHING
	`, item.ID, item.Scope, item.Kind, item.Content, string(tags), item.Source,
		item.Confidence, item.Strength, item.UseCount, item.SuccessCount, item.FailureCount,
		item.EmotionalSalience, nullableTime(item.LastUsedAt), item.CreatedAt)
	if err != nil {
		return "", fmt.Errorf("save memory item: %w", err)
	}
	if affected, err := res.RowsAffected(); err == nil && affected == 0 {
		var existingID string
		if err := s.db.QueryRow(`SELECT id FROM memory_items WHERE scope = ? AND content = ?`, item.Scope, item.Content).Scan(&existingID); err != nil {
			return "", fmt.Errorf("load existing memory item: %w", err)
		}
		return existingID, nil
	}
	return item.ID, nil
}

// FindMemoryItems 按 scope 与关键词检索记忆，按 strength 降序。
func (s *Store) FindMemoryItems(scope, query, kind string, limit int) ([]MemoryItemRecord, error) {
	return s.findMemoryItems(scope, query, kind, limit, false)
}

// FindMemoryItemsForReview 是管理/调试查询：scope 为空时跨 scope 检索。排序与过滤语义
// 与 FindMemoryItems 一致，但不会被回合内的 memory_recall 作用域校验使用。
func (s *Store) FindMemoryItemsForReview(scope, query, kind string, limit int) ([]MemoryItemRecord, error) {
	return s.findMemoryItems(scope, query, kind, limit, true)
}

func (s *Store) findMemoryItems(scope, query, kind string, limit int, allowAllScopes bool) ([]MemoryItemRecord, error) {
	if limit <= 0 {
		limit = 5
	}
	sql := `SELECT id, scope, kind, content, tags, source, confidence, strength,
		use_count, success_count, failure_count, emotional_salience, last_used_at, created_at
		FROM memory_items WHERE 1 = 1`
	args := make([]any, 0, 4)
	if !allowAllScopes || scope != "" {
		sql += ` AND scope = ?`
		args = append(args, scope)
	}
	if kind != "" {
		sql += ` AND kind = ?`
		args = append(args, kind)
	}
	if query != "" {
		sql += ` AND (content LIKE ? OR tags LIKE ?)`
		args = append(args, "%"+query+"%", "%"+query+"%")
	}
	sql += ` ORDER BY strength DESC, created_at DESC LIMIT ?`
	args = append(args, limit)

	rows, err := s.db.Query(sql, args...)
	if err != nil {
		return nil, fmt.Errorf("find memory items: %w", err)
	}
	defer rows.Close()
	return scanMemoryItems(rows)
}

// ListMemoryItems 列出某个 scope 最近的记忆。
func (s *Store) ListMemoryItems(scope string, limit int) ([]MemoryItemRecord, error) {
	if limit <= 0 {
		limit = 20
	}
	rows, err := s.db.Query(`
		SELECT id, scope, kind, content, tags, source, confidence, strength,
			use_count, success_count, failure_count, emotional_salience, last_used_at, created_at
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
	var tagsJSON string
	var lastUsed *time.Time
	err := s.db.QueryRow(`
		SELECT id, scope, kind, content, tags, source, confidence, strength,
			use_count, success_count, failure_count, emotional_salience, last_used_at, created_at
		FROM memory_items WHERE id = ?
	`, id).Scan(&r.ID, &r.Scope, &r.Kind, &r.Content, &tagsJSON, &r.Source,
		&r.Confidence, &r.Strength, &r.UseCount, &r.SuccessCount, &r.FailureCount,
		&r.EmotionalSalience, &lastUsed, &r.CreatedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return MemoryItemRecord{}, nil
	}
	if err != nil {
		return MemoryItemRecord{}, fmt.Errorf("get memory item: %w", err)
	}
	_ = json.Unmarshal([]byte(tagsJSON), &r.Tags)
	if lastUsed != nil {
		r.LastUsedAt = *lastUsed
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
	now := at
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
		    last_used_at = ?
		WHERE id = ?
	`, successInc, failureInc, strengthDelta, salienceDelta, now, id)
	if err != nil {
		return fmt.Errorf("record memory feedback: %w", err)
	}
	return nil
}

// ListAllMemoryItems 导出某个 scope 的全部长期记忆。
func (s *Store) ListAllMemoryItems(scope string) ([]MemoryItemRecord, error) {
	rows, err := s.db.Query(`
		SELECT id, scope, kind, content, tags, source, confidence, strength,
			use_count, success_count, failure_count, emotional_salience, last_used_at, created_at
		FROM memory_items WHERE scope = ? ORDER BY confidence DESC, strength DESC, created_at DESC
	`, scope)
	if err != nil {
		return nil, fmt.Errorf("list all memory items: %w", err)
	}
	defer rows.Close()
	return scanMemoryItems(rows)
}

// DeleteMemoryItem 删除一条记忆。
func (s *Store) DeleteMemoryItem(id string) error {
	if _, err := s.db.Exec(`DELETE FROM memory_items WHERE id = ?`, id); err != nil {
		return fmt.Errorf("delete memory item: %w", err)
	}
	return nil
}

func scanMemoryItems(rows interface {
	Next() bool
	Scan(...any) error
	Err() error
}) ([]MemoryItemRecord, error) {
	var out []MemoryItemRecord
	for rows.Next() {
		var r MemoryItemRecord
		var tagsJSON string
		var lastUsed *time.Time
		if err := rows.Scan(&r.ID, &r.Scope, &r.Kind, &r.Content, &tagsJSON, &r.Source,
			&r.Confidence, &r.Strength, &r.UseCount, &r.SuccessCount, &r.FailureCount,
			&r.EmotionalSalience, &lastUsed, &r.CreatedAt); err != nil {
			return nil, fmt.Errorf("scan memory item: %w", err)
		}
		_ = json.Unmarshal([]byte(tagsJSON), &r.Tags)
		if lastUsed != nil {
			r.LastUsedAt = *lastUsed
		}
		out = append(out, r)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return out, nil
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
