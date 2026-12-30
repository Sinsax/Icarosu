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
	LearningStatusCandidate  = "candidate"
	LearningStatusActive     = "active"
	LearningStatusPinned     = "pinned"
	LearningStatusArchived   = "archived"
	LearningStatusSuperseded = "superseded"
	LearningStatusDeleted    = "deleted"
)

// LearningKindExpression / LearningKindJargon / LearningKindSkill 是学习领域的最小规范类型集。
// fact/preference/episode/profile 属于长期记忆，不通过 learning 公共写入口保存。
const (
	LearningKindExpression = "expression"
	LearningKindJargon     = "jargon"
	LearningKindSkill      = "skill"
)

// ValidLearningStatus 判断状态是否属于学习条目的合法生命周期。
func ValidLearningStatus(status string) bool {
	switch strings.ToLower(strings.TrimSpace(status)) {
	case LearningStatusCandidate, LearningStatusActive, LearningStatusPinned, LearningStatusArchived,
		LearningStatusSuperseded, LearningStatusDeleted:
		return true
	default:
		return false
	}
}

// IsCanonicalLearningKind 报告 kind 是否为学习领域的规范类型。
func IsCanonicalLearningKind(kind string) bool {
	switch strings.ToLower(strings.TrimSpace(kind)) {
	case LearningKindExpression, LearningKindJargon, LearningKindSkill:
		return true
	default:
		return false
	}
}

// normalizeLearningKindForWrite 只接受学习领域规范类型。记忆类型、旧记忆别名与旧学习别名
// 都在公共写边界显式拒绝，避免已迁移的交叉类型重新扩散。
func normalizeLearningKindForWrite(kind string) (string, error) {
	k := strings.ToLower(strings.TrimSpace(kind))
	if k == "" {
		return "", fmt.Errorf("learning kind is required")
	}
	if IsCanonicalLearningKind(k) {
		return k, nil
	}
	if legacy := normalizeLearningKindRead(k); legacy != "" {
		return "", fmt.Errorf("learning kind %q is a legacy alias; use canonical kind %q", kind, legacy)
	}
	if memoryKind := normalizeMemoryKindRead(k); memoryKind != "" {
		return "", fmt.Errorf("memory kind %q is not valid for learning; allowed learning kinds are expression, jargon, skill", kind)
	}
	return "", fmt.Errorf("invalid learning kind %q; allowed learning kinds are expression, jargon, skill", kind)
}

// normalizeLearningKindForRead 为迁移后的读取路径保留旧别名兼容；未知值原样小写返回，
// 不把损坏数据伪装成合法类型。公共写入口仍只接受规范类型。
func normalizeLearningKindForRead(kind string) string {
	if canonical := normalizeLearningKindRead(kind); canonical != "" {
		return canonical
	}
	return strings.ToLower(strings.TrimSpace(kind))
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

// LearningItemRecord 是一条学习条目（技能/表达/黑话）。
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

	// Phase 9 治理与证据字段。
	Frozen           bool
	SupersedesID     string
	SourceEventID    string
	SourceMessageSeq int
	WriteSource      string
	ObservedAt       time.Time
	UpdatedAt        time.Time
}

const learningItemColumns = `id, scope, kind, title, content, trigger, tool_hints, tags, confidence, status,
	use_count, success_count, failure_count, last_used_at, created_at,
	frozen, supersedes_id, source_event_id, source_message_seq, write_source, observed_at, updated_at`

type learningItemScanner interface {
	Scan(dest ...any) error
}

func scanLearningItemRow(scanner learningItemScanner, r *LearningItemRecord) error {
	var hintsJSON, tagsJSON string
	var lastUsed, observedAt, updatedAt *time.Time
	var frozen int
	if err := scanner.Scan(&r.ID, &r.Scope, &r.Kind, &r.Title, &r.Content, &r.Trigger,
		&hintsJSON, &tagsJSON, &r.Confidence, &r.Status, &r.UseCount, &r.SuccessCount,
		&r.FailureCount, &lastUsed, &r.CreatedAt, &frozen, &r.SupersedesID,
		&r.SourceEventID, &r.SourceMessageSeq, &r.WriteSource, &observedAt, &updatedAt); err != nil {
		return err
	}
	r.Frozen = frozen != 0
	_ = json.Unmarshal([]byte(hintsJSON), &r.ToolHints)
	_ = json.Unmarshal([]byte(tagsJSON), &r.Tags)
	if lastUsed != nil {
		r.LastUsedAt = *lastUsed
	}
	if observedAt != nil {
		r.ObservedAt = *observedAt
	}
	if updatedAt != nil {
		r.UpdatedAt = *updatedAt
	}
	r.Kind = normalizeLearningKindForRead(r.Kind)
	return nil
}

// SaveLearningItem 保存学习条目；同 scope+kind+content 时合并且返回既有 ID。
// frozen/pinned/superseded/deleted 条目不会被自动 upsert 合并或复活，只返回既有 ID。
func (s *Store) SaveLearningItem(item LearningItemRecord) (string, error) {
	item.Scope = strings.TrimSpace(item.Scope)
	item.Kind = strings.ToLower(strings.TrimSpace(item.Kind))
	item.Title = strings.TrimSpace(item.Title)
	item.Content = strings.TrimSpace(item.Content)
	item.Trigger = strings.TrimSpace(item.Trigger)
	item.SourceEventID = strings.TrimSpace(item.SourceEventID)
	item.SupersedesID = strings.TrimSpace(item.SupersedesID)
	item.WriteSource = strings.TrimSpace(item.WriteSource)
	if item.Scope == "" || item.Kind == "" || item.Content == "" {
		return "", fmt.Errorf("scope, kind and content are required")
	}
	if err := validateMemoryScope(item.Scope); err != nil {
		return "", err
	}
	if item.SourceMessageSeq < 0 {
		return "", fmt.Errorf("learning source_message_seq must not be negative")
	}
	if len([]rune(item.SupersedesID)) > 256 {
		return "", fmt.Errorf("learning supersedes_id is too long")
	}
	if item.SupersedesID != "" {
		return "", fmt.Errorf("learning supersedes_id is managed by correction governance; use learning_correct")
	}
	kind, err := normalizeLearningKindForWrite(item.Kind)
	if err != nil {
		return "", err
	}
	item.Kind = kind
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
	if item.ObservedAt.IsZero() {
		item.ObservedAt = item.CreatedAt
	}
	if item.UpdatedAt.IsZero() {
		item.UpdatedAt = item.CreatedAt
	}
	if item.WriteSource == "" {
		item.WriteSource = "direct"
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
	tx, err := s.db.Begin()
	if err != nil {
		return "", fmt.Errorf("begin learning item save: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	if item.Status == LearningStatusActive || item.Status == LearningStatusPinned {
		var existingID, existingStatus string
		err := tx.QueryRow(`SELECT id, status FROM learning_items WHERE scope = ? AND kind = ? AND content = ?`,
			item.Scope, item.Kind, item.Content).Scan(&existingID, &existingStatus)
		if err == nil && (existingStatus == LearningStatusCandidate || existingStatus == LearningStatusActive) {
			if activeID, chainErr := findActiveLearningChainConflictTx(tx, item.Scope, existingID); chainErr != nil {
				return "", chainErr
			} else if activeID != "" {
				return "", fmt.Errorf("learning item %q cannot be promoted: supersede chain already has active item %q", existingID, activeID)
			}
		} else if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return "", fmt.Errorf("check learning promotion chain: %w", err)
		}
	}
	frozen := 0
	if item.Frozen {
		frozen = 1
	}
	_, err = tx.Exec(`
		INSERT INTO learning_items
			(id, scope, kind, title, content, trigger, tool_hints, tags, confidence, status,
			 use_count, success_count, failure_count, last_used_at, created_at,
			 frozen, supersedes_id, source_event_id, source_message_seq, write_source, observed_at, updated_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(scope, kind, content) DO UPDATE SET
			title = CASE WHEN excluded.title <> '' THEN excluded.title ELSE learning_items.title END,
			trigger = CASE WHEN excluded.trigger <> '' THEN excluded.trigger ELSE learning_items.trigger END,
			tool_hints = CASE WHEN excluded.tool_hints <> '[]' AND excluded.tool_hints <> '' THEN excluded.tool_hints ELSE learning_items.tool_hints END,
			tags = CASE WHEN excluded.tags <> '[]' AND excluded.tags <> '' THEN excluded.tags ELSE learning_items.tags END,
			confidence = MAX(learning_items.confidence, excluded.confidence),
			status = CASE
				WHEN learning_items.status = 'archived' THEN 'archived'
				WHEN excluded.status = 'pinned' THEN 'pinned'
				WHEN learning_items.status = 'candidate' AND excluded.status = 'active' THEN 'active'
				ELSE learning_items.status
			END,
			updated_at = excluded.updated_at
		WHERE learning_items.frozen = 0
		  AND learning_items.status NOT IN ('pinned', 'archived', 'superseded', 'deleted')
	`, item.ID, item.Scope, item.Kind, item.Title, item.Content, item.Trigger,
		string(hints), string(tags), item.Confidence, item.Status,
		item.UseCount, item.SuccessCount, item.FailureCount, dbTimeValue(item.LastUsedAt), dbTimeValue(item.CreatedAt),
		frozen, item.SupersedesID, item.SourceEventID, item.SourceMessageSeq, item.WriteSource,
		dbTimeValue(item.ObservedAt), dbTimeValue(item.UpdatedAt))
	if err != nil {
		return "", fmt.Errorf("save learning item: %w", err)
	}
	var id string
	if err := tx.QueryRow(`
		SELECT id FROM learning_items WHERE scope = ? AND kind = ? AND content = ?
	`, item.Scope, item.Kind, item.Content).Scan(&id); err != nil {
		return "", fmt.Errorf("load saved learning item: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return "", fmt.Errorf("commit learning item save: %w", err)
	}
	return id, nil
}

// GetLearningItem 按 ID 读取学习条目；不存在时返回零值且 err 为 nil。
func (s *Store) GetLearningItem(id string) (LearningItemRecord, error) {
	var r LearningItemRecord
	err := scanLearningItemRow(s.db.QueryRow(`SELECT `+learningItemColumns+` FROM learning_items WHERE id = ?`, id), &r)
	if errors.Is(err, sql.ErrNoRows) {
		return LearningItemRecord{}, nil
	}
	if err != nil {
		return LearningItemRecord{}, fmt.Errorf("get learning item: %w", err)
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
	sqlText := `SELECT ` + learningItemColumns + ` FROM learning_items WHERE 1 = 1`
	args := make([]any, 0, 3)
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
		if err := scanLearningItemRow(rows, &r); err != nil {
			return nil, fmt.Errorf("scan learning item: %w", err)
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// UpdateLearningItem 更新可自动维护的学习条目元数据与计数；它是普通入口，不改变状态，
// 也不触碰 frozen/pinned/archived/superseded/deleted。状态迁移必须走 SetLearningStatus 或审计治理路径。
func (s *Store) UpdateLearningItem(item LearningItemRecord) error {
	if strings.TrimSpace(item.ID) == "" {
		return fmt.Errorf("learning item id is required")
	}
	kind, err := normalizeLearningKindForWrite(item.Kind)
	if err != nil {
		return err
	}
	item.Kind = kind
	status, err := normalizeLearningStatus(item.Status)
	if err != nil {
		return err
	}
	item.Status = status
	item.Confidence = clamp(item.Confidence, 0, 1)
	if item.UpdatedAt.IsZero() {
		item.UpdatedAt = time.Now()
	}
	hints, err := json.Marshal(item.ToolHints)
	if err != nil {
		return fmt.Errorf("encode learning tool hints: %w", err)
	}
	tags, err := json.Marshal(item.Tags)
	if err != nil {
		return fmt.Errorf("encode learning tags: %w", err)
	}
	res, err := s.db.Exec(`
		UPDATE learning_items SET
			kind = ?, title = ?, content = ?, trigger = ?, tool_hints = ?, tags = ?,
			confidence = ?, use_count = ?, success_count = ?,
			failure_count = ?, last_used_at = ?, updated_at = ?
		WHERE id = ? AND frozen = 0
		  AND status NOT IN ('pinned', 'archived', 'superseded', 'deleted')
	`, item.Kind, item.Title, item.Content, item.Trigger, string(hints), string(tags),
		item.Confidence, item.UseCount, item.SuccessCount,
		item.FailureCount, dbTimeValue(item.LastUsedAt), dbTimeValue(item.UpdatedAt), item.ID)
	if err != nil {
		return fmt.Errorf("update learning item: %w", err)
	}
	if affected, err := res.RowsAffected(); err == nil && affected == 0 {
		current, getErr := s.GetLearningItem(item.ID)
		if getErr != nil {
			return getErr
		}
		if current.ID == "" {
			return fmt.Errorf("learning item %q not found", item.ID)
		}
		return fmt.Errorf("learning item %q is protected from ordinary updates", item.ID)
	}
	return nil
}

// SetLearningStatus 显式更新学习条目状态。frozen/deleted/superseded 条目需要走治理路径。
func (s *Store) SetLearningStatus(id, status string) error {
	if strings.TrimSpace(id) == "" {
		return fmt.Errorf("learning item id is required")
	}
	status, err := normalizeLearningStatus(status)
	if err != nil {
		return err
	}
	res, err := s.db.Exec(`UPDATE learning_items SET status = ?, updated_at = ?
		WHERE id = ? AND frozen = 0 AND status NOT IN ('superseded', 'deleted')`,
		status, dbTimeValue(time.Now()), id)
	if err != nil {
		return fmt.Errorf("set learning status: %w", err)
	}
	affected, err := res.RowsAffected()
	if err != nil {
		return fmt.Errorf("set learning status rows affected: %w", err)
	}
	if affected == 0 {
		current, getErr := s.GetLearningItem(id)
		if getErr != nil {
			return getErr
		}
		if current.ID == "" {
			return fmt.Errorf("learning item %q not found", id)
		}
		return fmt.Errorf("learning item %q is protected from ordinary status updates", id)
	}
	return nil
}

// RecordLearningFeedbackAt 原子记录一次成功/失败使用反馈，并按状态机更新 confidence 与生命周期。
// pinned/frozen/archived/superseded/deleted 永远不会被自动反馈触碰。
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
	err = scanLearningItemRow(tx.QueryRow(`SELECT `+learningItemColumns+` FROM learning_items WHERE id = ?`, id), &r)
	if errors.Is(err, sql.ErrNoRows) {
		return LearningItemRecord{}, nil
	}
	if err != nil {
		return LearningItemRecord{}, fmt.Errorf("load learning item for feedback: %w", err)
	}
	if r.Frozen || r.Status == LearningStatusPinned || r.Status == LearningStatusArchived ||
		r.Status == LearningStatusSuperseded || r.Status == LearningStatusDeleted {
		return r, nil
	}

	r.UseCount++
	r.LastUsedAt = at
	next := r
	if success {
		r.SuccessCount++
		next.Confidence = roundConfidence(r.Confidence + 0.10)
		if r.Status == LearningStatusCandidate {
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
		if next.Confidence <= 0.2 || (r.FailureCount >= 2 && next.Confidence < minConfidence) {
			next.Status = LearningStatusArchived
		}
	}
	next.UseCount = r.UseCount
	next.SuccessCount = r.SuccessCount
	next.FailureCount = r.FailureCount
	next.LastUsedAt = r.LastUsedAt
	next.UpdatedAt = at
	if next.Status == LearningStatusActive && r.Status != LearningStatusActive {
		if activeID, chainErr := findActiveLearningChainConflictTx(tx, r.Scope, r.ID); chainErr != nil {
			return LearningItemRecord{}, chainErr
		} else if activeID != "" {
			return LearningItemRecord{}, fmt.Errorf("learning item %q cannot be promoted: supersede chain already has active item %q", r.ID, activeID)
		}
	}

	_, err = tx.Exec(`
		UPDATE learning_items
		SET confidence = ?, status = ?, use_count = ?, success_count = ?, failure_count = ?, last_used_at = ?, updated_at = ?
		WHERE id = ? AND frozen = 0 AND status = ?
	`, next.Confidence, next.Status, next.UseCount, next.SuccessCount, next.FailureCount,
		dbTimeValue(next.LastUsedAt), dbTimeValue(next.UpdatedAt), next.ID, r.Status)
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

// ListAllLearningItems 导出某个 scope 的全部学习条目（包含 archived/deleted）。
func (s *Store) ListAllLearningItems(scope string) ([]LearningItemRecord, error) {
	return s.ListLearningItems(scope, "", 100000)
}
