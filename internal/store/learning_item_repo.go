package store

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"strings"
	"sync/atomic"
	"time"
)

// 学习条目的合法生命周期状态。
const (
	LearningStatusCandidate = "candidate"
	LearningStatusActive    = "active"
	LearningStatusPinned    = "pinned"
	LearningStatusArchived  = "archived"
)

// ValidLearningStatus 判断状态是否属于学习条目的合法生命周期。
func ValidLearningStatus(status string) bool {
	switch strings.ToLower(strings.TrimSpace(status)) {
	case LearningStatusCandidate, LearningStatusActive, LearningStatusPinned, LearningStatusArchived:
		return true
	default:
		return false
	}
}

func normalizeLearningStatus(status string) (string, error) {
	status = strings.ToLower(strings.TrimSpace(status))
	if status == "" {
		status = LearningStatusCandidate
	}
	if !ValidLearningStatus(status) {
		return "", fmt.Errorf("invalid learning status %q", status)
	}
	return status, nil
}

var learningIDSeq atomic.Uint64

func newLearningID() string {
	return fmt.Sprintf("learn_%d_%d", time.Now().UnixNano(), learningIDSeq.Add(1))
}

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

// SaveLearningItem 保存学习条目；同 scope+kind+content 时合并且返回既有 ID。
// 去重是学习闭环的基础，避免后台抽取重复写同一条目。
func (s *Store) SaveLearningItem(item LearningItemRecord) (string, error) {
	item.Scope = strings.TrimSpace(item.Scope)
	item.Kind = strings.ToLower(strings.TrimSpace(item.Kind))
	item.Title = strings.TrimSpace(item.Title)
	item.Content = strings.TrimSpace(item.Content)
	item.Trigger = strings.TrimSpace(item.Trigger)
	if item.Scope == "" || item.Kind == "" || item.Content == "" {
		return "", fmt.Errorf("scope, kind and content are required")
	}
	status, err := normalizeLearningStatus(item.Status)
	if err != nil {
		return "", err
	}
	item.Status = status
	if item.ID == "" {
		item.ID = newLearningID()
	}
	if item.CreatedAt.IsZero() {
		item.CreatedAt = time.Now()
	}
	item.Confidence = clamp(item.Confidence, 0, 1)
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
		ON CONFLICT(scope, kind, content) DO UPDATE SET
			title = CASE WHEN excluded.title <> '' THEN excluded.title ELSE learning_items.title END,
			trigger = CASE WHEN excluded.trigger <> '' THEN excluded.trigger ELSE learning_items.trigger END,
			tool_hints = CASE WHEN excluded.tool_hints <> '[]' AND excluded.tool_hints <> '' THEN excluded.tool_hints ELSE learning_items.tool_hints END,
			tags = CASE WHEN excluded.tags <> '[]' AND excluded.tags <> '' THEN excluded.tags ELSE learning_items.tags END,
			confidence = MAX(learning_items.confidence, excluded.confidence),
			status = CASE
				WHEN learning_items.status = 'pinned' THEN 'pinned'
				WHEN learning_items.status = 'archived' THEN 'archived'
				WHEN excluded.status = 'pinned' THEN 'pinned'
			WHEN learning_items.status = 'candidate' AND excluded.status = 'active' THEN 'active'
				ELSE learning_items.status
			END
	`, item.ID, item.Scope, item.Kind, item.Title, item.Content, item.Trigger,
		string(hints), string(tags), item.Confidence, item.Status,
		item.UseCount, item.SuccessCount, item.FailureCount, nullableTime(item.LastUsedAt), item.CreatedAt)
	if err != nil {
		return "", fmt.Errorf("save learning item: %w", err)
	}
	var id string
	if err := s.db.QueryRow(`
		SELECT id FROM learning_items WHERE scope = ? AND kind = ? AND content = ?
	`, item.Scope, item.Kind, item.Content).Scan(&id); err != nil {
		return "", fmt.Errorf("load saved learning item: %w", err)
	}
	return id, nil
}

// GetLearningItem 按 ID 读取学习条目；不存在时返回零值且 err 为 nil。
func (s *Store) GetLearningItem(id string) (LearningItemRecord, error) {
	var r LearningItemRecord
	var hintsJSON, tagsJSON string
	var lastUsed *time.Time
	err := s.db.QueryRow(`
		SELECT id, scope, kind, title, content, trigger, tool_hints, tags, confidence, status,
			use_count, success_count, failure_count, last_used_at, created_at
		FROM learning_items WHERE id = ?
	`, id).Scan(&r.ID, &r.Scope, &r.Kind, &r.Title, &r.Content, &r.Trigger,
		&hintsJSON, &tagsJSON, &r.Confidence, &r.Status, &r.UseCount, &r.SuccessCount,
		&r.FailureCount, &lastUsed, &r.CreatedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return LearningItemRecord{}, nil
	}
	if err != nil {
		return LearningItemRecord{}, fmt.Errorf("get learning item: %w", err)
	}
	_ = json.Unmarshal([]byte(hintsJSON), &r.ToolHints)
	_ = json.Unmarshal([]byte(tagsJSON), &r.Tags)
	if lastUsed != nil {
		r.LastUsedAt = *lastUsed
	}
	return r, nil
}

// ListLearningItems 列出某个 scope 的学习条目，可按 status 过滤。
func (s *Store) ListLearningItems(scope, status string, limit int) ([]LearningItemRecord, error) {
	return s.listLearningItems(scope, status, limit, false)
}

// ListLearningItemsForReview 管理审核查询：scope 为空时跨 scope 列出，其余过滤语义与
// ListLearningItems 相同。普通回合注入仍应使用 ListLearningItems，保持 scope 隔离。
func (s *Store) ListLearningItemsForReview(scope, status string, limit int) ([]LearningItemRecord, error) {
	return s.listLearningItems(scope, status, limit, true)
}

func (s *Store) listLearningItems(scope, status string, limit int, allowAllScopes bool) ([]LearningItemRecord, error) {
	if limit <= 0 {
		limit = 20
	}
	status = strings.ToLower(strings.TrimSpace(status))
	if status != "" && !ValidLearningStatus(status) {
		return nil, fmt.Errorf("invalid learning status %q", status)
	}
	sqlText := `SELECT id, scope, kind, title, content, trigger, tool_hints, tags, confidence, status,
		use_count, success_count, failure_count, last_used_at, created_at
		FROM learning_items WHERE 1 = 1`
	args := make([]any, 0, 2)
	if !allowAllScopes || strings.TrimSpace(scope) != "" {
		sqlText += ` AND scope = ?`
		args = append(args, scope)
	}
	if status != "" {
		sqlText += ` AND status = ?`
		args = append(args, status)
	}
	sqlText += ` ORDER BY confidence DESC, created_at DESC, id ASC LIMIT ?`
	args = append(args, limit)

	rows, err := s.db.Query(sqlText, args...)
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

// UpdateLearningItem 整体更新学习条目，供验证/强化/归档逻辑使用。
func (s *Store) UpdateLearningItem(item LearningItemRecord) error {
	if strings.TrimSpace(item.ID) == "" {
		return fmt.Errorf("learning item id is required")
	}
	status, err := normalizeLearningStatus(item.Status)
	if err != nil {
		return err
	}
	item.Status = status
	item.Confidence = clamp(item.Confidence, 0, 1)
	hints, err := json.Marshal(item.ToolHints)
	if err != nil {
		return fmt.Errorf("encode learning tool hints: %w", err)
	}
	tags, err := json.Marshal(item.Tags)
	if err != nil {
		return fmt.Errorf("encode learning tags: %w", err)
	}
	_, err = s.db.Exec(`
		UPDATE learning_items SET
			title = ?, content = ?, trigger = ?, tool_hints = ?, tags = ?,
			confidence = ?, status = ?, use_count = ?, success_count = ?,
			failure_count = ?, last_used_at = ?
		WHERE id = ?
	`, item.Title, item.Content, item.Trigger, string(hints), string(tags),
		item.Confidence, item.Status, item.UseCount, item.SuccessCount,
		item.FailureCount, nullableTime(item.LastUsedAt), item.ID)
	if err != nil {
		return fmt.Errorf("update learning item: %w", err)
	}
	return nil
}

// SetLearningStatus 更新学习条目状态（candidate/active/pinned/archived）。
func (s *Store) SetLearningStatus(id, status string) error {
	if strings.TrimSpace(id) == "" {
		return fmt.Errorf("learning item id is required")
	}
	status, err := normalizeLearningStatus(status)
	if err != nil {
		return err
	}
	res, err := s.db.Exec(`UPDATE learning_items SET status = ? WHERE id = ?`, status, id)
	if err != nil {
		return fmt.Errorf("set learning status: %w", err)
	}
	affected, err := res.RowsAffected()
	if err != nil {
		return fmt.Errorf("set learning status rows affected: %w", err)
	}
	if affected == 0 {
		return fmt.Errorf("learning item %q not found", id)
	}
	return nil
}

// RecordLearningFeedbackAt 原子记录一次成功/失败使用反馈，并按状态机更新 confidence 与生命周期。
// pinned 永不自动降级或归档，archived 不会被自动反馈复活。
func (s *Store) RecordLearningFeedbackAt(id string, success bool, at time.Time, minConfidence float64, promoteAfter ...int) (LearningItemRecord, error) {
	if strings.TrimSpace(id) == "" {
		return LearningItemRecord{}, fmt.Errorf("learning item id is required")
	}
	if at.IsZero() {
		at = time.Now()
	}
	if minConfidence <= 0 || minConfidence > 1 {
		minConfidence = 0.5
	}
	promoteThreshold := 2
	if len(promoteAfter) > 0 && promoteAfter[0] > 0 {
		promoteThreshold = promoteAfter[0]
	}
	tx, err := s.db.Begin()
	if err != nil {
		return LearningItemRecord{}, fmt.Errorf("begin learning feedback: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	var r LearningItemRecord
	var hintsJSON, tagsJSON string
	var lastUsed *time.Time
	err = tx.QueryRow(`
		SELECT id, scope, kind, title, content, trigger, tool_hints, tags, confidence, status,
			use_count, success_count, failure_count, last_used_at, created_at
		FROM learning_items WHERE id = ?
	`, id).Scan(&r.ID, &r.Scope, &r.Kind, &r.Title, &r.Content, &r.Trigger,
		&hintsJSON, &tagsJSON, &r.Confidence, &r.Status, &r.UseCount, &r.SuccessCount,
		&r.FailureCount, &lastUsed, &r.CreatedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return LearningItemRecord{}, nil
	}
	if err != nil {
		return LearningItemRecord{}, fmt.Errorf("load learning item for feedback: %w", err)
	}
	_ = json.Unmarshal([]byte(hintsJSON), &r.ToolHints)
	_ = json.Unmarshal([]byte(tagsJSON), &r.Tags)
	if lastUsed != nil {
		r.LastUsedAt = *lastUsed
	}

	if r.Status == LearningStatusArchived {
		return r, nil
	}
	r.UseCount++
	r.LastUsedAt = at
	next := r
	if success {
		r.SuccessCount++
		next.Confidence = roundConfidence(r.Confidence + 0.10)
		if r.Status == LearningStatusPinned {
			next.Status = LearningStatusPinned
		} else if r.Status == LearningStatusCandidate {
			if r.Kind == "skill" {
				if r.SuccessCount >= promoteThreshold && next.Confidence >= maxFloat(minConfidence, 0.65) {
					next.Status = LearningStatusActive
				}
			} else if next.Confidence >= maxFloat(0.8, minConfidence) || (r.SuccessCount >= promoteThreshold && next.Confidence >= minConfidence) {
				next.Status = LearningStatusActive
			}
		}
	} else {
		r.FailureCount++
		next.Confidence = roundConfidence(r.Confidence - 0.15)
		if r.Status == LearningStatusPinned {
			next.Status = LearningStatusPinned
		} else if next.Confidence <= 0.2 || (r.FailureCount >= 2 && next.Confidence < minConfidence) {
			next.Status = LearningStatusArchived
		}
	}
	next.UseCount = r.UseCount
	next.SuccessCount = r.SuccessCount
	next.FailureCount = r.FailureCount
	next.LastUsedAt = r.LastUsedAt

	_, err = tx.Exec(`
		UPDATE learning_items
		SET confidence = ?, status = ?, use_count = ?, success_count = ?, failure_count = ?, last_used_at = ?
		WHERE id = ?
	`, next.Confidence, next.Status, next.UseCount, next.SuccessCount, next.FailureCount, nullableTime(next.LastUsedAt), next.ID)
	if err != nil {
		return LearningItemRecord{}, fmt.Errorf("apply learning feedback: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return LearningItemRecord{}, fmt.Errorf("commit learning feedback: %w", err)
	}
	return next, nil
}

// RecordLearningFeedback 使用当前时间记录一次学习反馈。
func (s *Store) RecordLearningFeedback(id string, success bool, minConfidence float64, promoteAfter ...int) (LearningItemRecord, error) {
	return s.RecordLearningFeedbackAt(id, success, time.Now(), minConfidence, promoteAfter...)
}

func roundConfidence(v float64) float64 {
	return math.Round(clamp(v, 0, 1)*100) / 100
}

func maxFloat(a, b float64) float64 {
	if a > b {
		return a
	}
	return b
}

// ListAllLearningItems 导出某个 scope 的全部学习条目（包含 archived）。
func (s *Store) ListAllLearningItems(scope string) ([]LearningItemRecord, error) {
	return s.ListLearningItems(scope, "", 100000)
}
