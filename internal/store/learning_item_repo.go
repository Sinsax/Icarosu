package store

import (
	"encoding/json"
	"fmt"
	"time"
)

// LearningItemRecord 是一条学习条目（技能/表达/黑话/事实）。
type LearningItemRecord struct {
	ID           string
	Scope        string
	Kind         string
	Title        string
	Content      string
	Trigger      string
	ToolHints    []string
	Tags         []string
	Confidence   float64
	Status       string
	UseCount     int
	SuccessCount int
	FailureCount int
	LastUsedAt   time.Time
	CreatedAt    time.Time
}

// SaveLearningItem 保存学习条目。
func (s *Store) SaveLearningItem(item LearningItemRecord) (string, error) {
	if item.ID == "" {
		item.ID = fmt.Sprintf("learn_%d", time.Now().UnixNano())
	}
	if item.Status == "" {
		item.Status = "candidate"
	}
	if item.CreatedAt.IsZero() {
		item.CreatedAt = time.Now()
	}
	hints, err := json.Marshal(item.ToolHints)
	if err != nil {
		return "", fmt.Errorf("encode learning tool hints: %w", err)
	}
	tags, err := json.Marshal(item.Tags)
	if err != nil {
		return "", fmt.Errorf("encode learning tags: %w", err)
	}
	_, err = s.db.Exec(`
		INSERT INTO learning_items
			(id, scope, kind, title, content, trigger, tool_hints, tags, confidence, status,
			 use_count, success_count, failure_count, last_used_at, created_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
	`, item.ID, item.Scope, item.Kind, item.Title, item.Content, item.Trigger,
		string(hints), string(tags), item.Confidence, item.Status,
		item.UseCount, item.SuccessCount, item.FailureCount, nullableTime(item.LastUsedAt), item.CreatedAt)
	if err != nil {
		return "", fmt.Errorf("save learning item: %w", err)
	}
	return item.ID, nil
}

// ListLearningItems 列出某个 scope 的学习条目，可按 status 过滤。
func (s *Store) ListLearningItems(scope, status string, limit int) ([]LearningItemRecord, error) {
	if limit <= 0 {
		limit = 20
	}
	sql := `SELECT id, scope, kind, title, content, trigger, tool_hints, tags, confidence, status,
		use_count, success_count, failure_count, last_used_at, created_at
		FROM learning_items WHERE scope = ?`
	args := []any{scope}
	if status != "" {
		sql += ` AND status = ?`
		args = append(args, status)
	}
	sql += ` ORDER BY confidence DESC, created_at DESC LIMIT ?`
	args = append(args, limit)

	rows, err := s.db.Query(sql, args...)
	if err != nil {
		return nil, fmt.Errorf("list learning items: %w", err)
	}
	defer rows.Close()
	var out []LearningItemRecord
	for rows.Next() {
		var r LearningItemRecord
		var hintsJSON, tagsJSON string
		var lastUsed *time.Time
		if err := rows.Scan(&r.ID, &r.Scope, &r.Kind, &r.Title, &r.Content, &r.Trigger,
			&hintsJSON, &tagsJSON, &r.Confidence, &r.Status, &r.UseCount, &r.SuccessCount,
			&r.FailureCount, &lastUsed, &r.CreatedAt); err != nil {
			return nil, fmt.Errorf("scan learning item: %w", err)
		}
		_ = json.Unmarshal([]byte(hintsJSON), &r.ToolHints)
		_ = json.Unmarshal([]byte(tagsJSON), &r.Tags)
		if lastUsed != nil {
			r.LastUsedAt = *lastUsed
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// SetLearningStatus 更新学习条目状态（candidate/active/pinned/archived）。
func (s *Store) SetLearningStatus(id, status string) error {
	if _, err := s.db.Exec(`UPDATE learning_items SET status = ? WHERE id = ?`, status, id); err != nil {
		return fmt.Errorf("set learning status: %w", err)
	}
	return nil
}
