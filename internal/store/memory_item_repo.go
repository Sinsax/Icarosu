package store

import (
	"encoding/json"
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

// SaveMemoryItem 写入一条记忆；若同 scope+content 已存在则返回既有 ID。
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
	tags, err := json.Marshal(item.Tags)
	if err != nil {
		return "", fmt.Errorf("encode memory tags: %w", err)
	}
	_, err = s.db.Exec(`
		INSERT INTO memory_items
			(id, scope, kind, content, tags, source, confidence, strength,
			 use_count, success_count, failure_count, emotional_salience, last_used_at, created_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
	`, item.ID, item.Scope, item.Kind, item.Content, string(tags), item.Source,
		item.Confidence, item.Strength, item.UseCount, item.SuccessCount, item.FailureCount,
		item.EmotionalSalience, nullableTime(item.LastUsedAt), item.CreatedAt)
	if err != nil {
		return "", fmt.Errorf("save memory item: %w", err)
	}
	return item.ID, nil
}

// FindMemoryItems 按 scope 与关键词检索记忆，按 strength 降序。
func (s *Store) FindMemoryItems(scope, query, kind string, limit int) ([]MemoryItemRecord, error) {
	if limit <= 0 {
		limit = 5
	}
	sql := `SELECT id, scope, kind, content, tags, source, confidence, strength,
		use_count, success_count, failure_count, emotional_salience, last_used_at, created_at
		FROM memory_items WHERE scope = ?`
	args := []any{scope}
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

// TouchMemoryItem 强化一条记忆：使用次数 +1、strength 提升。
func (s *Store) TouchMemoryItem(id string, boost float64) error {
	now := time.Now()
	_, err := s.db.Exec(`
		UPDATE memory_items
		SET use_count = use_count + 1,
		    strength = strength + ?,
		    last_used_at = ?
		WHERE id = ?
	`, boost, now, id)
	if err != nil {
		return fmt.Errorf("touch memory item: %w", err)
	}
	return nil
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

func nullableTime(t time.Time) any {
	if t.IsZero() {
		return nil
	}
	return t
}
