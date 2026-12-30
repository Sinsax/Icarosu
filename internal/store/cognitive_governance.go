package store

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"
	"unicode/utf8"

	"icarosu/internal/sdk"
)

func requireGovernanceConfirm(dryRun, confirm bool) error {
	if !dryRun && !confirm {
		return fmt.Errorf("explicit confirm=true is required for cognitive governance writes; use dry_run=true to preview")
	}
	return nil
}

func governanceCrossScope(requestedScope, targetScope string, crossScope, actorIsAdmin bool) (bool, error) {
	requestedScope = strings.TrimSpace(requestedScope)
	targetScope = strings.TrimSpace(targetScope)
	if requestedScope == "" {
		return false, fmt.Errorf("scope is required")
	}
	if err := validateMemoryScope(requestedScope); err != nil {
		return false, err
	}
	if requestedScope == targetScope {
		return false, nil
	}
	if !crossScope {
		return false, fmt.Errorf("target is outside the requested scope; cross-scope cognitive writes require cross_scope=true")
	}
	if !actorIsAdmin {
		return false, fmt.Errorf("cross-scope cognitive writes require an administrator")
	}
	return true, nil
}

func governanceNow(at time.Time) time.Time {
	if at.IsZero() {
		return time.Now().UTC()
	}
	return at.UTC()
}

// CorrectMemory 原子创建一条纠正后的长期记忆、将旧条目标记为 superseded，并写入脱敏审计。
// 同一旧条目被并发纠偏时，条件 UPDATE 保证最多一次成功。
func (s *Store) CorrectMemory(req sdk.MemoryGovernanceRequest) (sdk.CognitiveMutationResult, error) {
	if strings.TrimSpace(req.TargetID) == "" {
		return sdk.CognitiveMutationResult{}, fmt.Errorf("memory target_id is required")
	}
	if err := requireGovernanceConfirm(req.DryRun, req.Confirm); err != nil {
		return sdk.CognitiveMutationResult{}, err
	}
	req.Scope = strings.TrimSpace(req.Scope)
	req.TargetID = strings.TrimSpace(req.TargetID)
	req.Content = strings.TrimSpace(req.Content)
	if req.Content == "" {
		return sdk.CognitiveMutationResult{}, fmt.Errorf("memory content is required")
	}
	if err := validateMemoryScope(req.Scope); err != nil {
		return sdk.CognitiveMutationResult{}, err
	}
	if req.SourceMessageSeq < 0 {
		return sdk.CognitiveMutationResult{}, fmt.Errorf("memory source_message_seq must not be negative")
	}

	tx, err := s.db.Begin()
	if err != nil {
		return sdk.CognitiveMutationResult{}, fmt.Errorf("begin memory correction: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	var old MemoryItemRecord
	err = scanMemoryItemRow(tx.QueryRow(`SELECT `+memoryItemColumns+` FROM memory_items WHERE id = ?`, req.TargetID), &old)
	if errors.Is(err, sql.ErrNoRows) {
		return sdk.CognitiveMutationResult{}, fmt.Errorf("memory item %q not found", req.TargetID)
	}
	if err != nil {
		return sdk.CognitiveMutationResult{}, fmt.Errorf("load memory item for correction: %w", err)
	}
	cross, err := governanceCrossScope(req.Scope, old.Scope, req.CrossScope, req.ActorIsAdmin)
	if err != nil {
		return sdk.CognitiveMutationResult{}, err
	}
	switch old.Status {
	case MemoryStatusActive, MemoryStatusArchived:
	case MemoryStatusSuperseded:
		return sdk.CognitiveMutationResult{}, fmt.Errorf("memory item %q is already superseded; use memory_restore first", old.ID)
	case MemoryStatusDeleted:
		return sdk.CognitiveMutationResult{}, fmt.Errorf("memory item %q is deleted; use memory_restore first", old.ID)
	default:
		return sdk.CognitiveMutationResult{}, fmt.Errorf("memory item %q has invalid status %q", old.ID, old.Status)
	}
	if chainActiveID, chainErr := findActiveMemoryChainConflictTx(tx, old.Scope, old.ID); chainErr != nil {
		return sdk.CognitiveMutationResult{}, chainErr
	} else if chainActiveID != "" {
		return sdk.CognitiveMutationResult{}, fmt.Errorf("memory item %q belongs to a supersede chain with active item %q; deactivate the other chain item before correction", old.ID, chainActiveID)
	}
	if childID, childErr := findMemorySupersedeChildTx(tx, old.Scope, old.ID); childErr != nil {
		return sdk.CognitiveMutationResult{}, childErr
	} else if childID != "" {
		return sdk.CognitiveMutationResult{}, fmt.Errorf("memory item %q already has supersede descendant %q; corrections may only extend a leaf version", old.ID, childID)
	}
	if old.Content == req.Content {
		return sdk.CognitiveMutationResult{}, fmt.Errorf("corrected memory content must differ from the target content")
	}

	kind := strings.TrimSpace(req.Kind)
	if kind == "" {
		kind = old.Kind
	}
	kind, err = normalizeMemoryKindForWrite(kind)
	if err != nil {
		return sdk.CognitiveMutationResult{}, err
	}
	tags := req.Tags
	if tags == nil {
		tags = append([]string(nil), old.Tags...)
	} else {
		tags = append([]string(nil), tags...)
	}
	source := strings.TrimSpace(req.Source)
	if source == "" {
		source = old.Source
	}
	confidence := old.Confidence
	if req.Confidence > 0 {
		confidence = clamp(req.Confidence, 0, 1)
	}
	strength := old.Strength
	if req.Strength > 0 {
		strength = clamp(req.Strength, 0, 2)
	}
	sourceEventID := strings.TrimSpace(req.SourceEventID)
	if sourceEventID == "" {
		sourceEventID = old.SourceEventID
	}
	sourceMessageSeq := req.SourceMessageSeq
	if sourceMessageSeq == 0 {
		sourceMessageSeq = old.SourceMessageSeq
	}

	var conflictID, conflictStatus string
	err = tx.QueryRow(`SELECT id, status FROM memory_items WHERE scope = ? AND content = ? AND id <> ? LIMIT 1`,
		old.Scope, req.Content, old.ID).Scan(&conflictID, &conflictStatus)
	if err == nil {
		return sdk.CognitiveMutationResult{}, fmt.Errorf("memory content already exists as %q in state %q; refusing duplicate active correction", conflictID, conflictStatus)
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return sdk.CognitiveMutationResult{}, fmt.Errorf("check memory correction conflict: %w", err)
	}

	newID := newMemoryID()
	now := time.Now().UTC()
	result := sdk.CognitiveMutationResult{
		Domain:       "memory",
		Action:       "correct",
		Scope:        old.Scope,
		TargetID:     old.ID,
		SupersedesID: old.ID,
		BeforeStatus: old.Status,
		AfterStatus:  MemoryStatusActive,
		CrossScope:   cross,
		DryRun:       req.DryRun,
	}
	if req.DryRun {
		return result, nil
	}

	frozen := 0
	if req.Frozen {
		frozen = 1
	}
	tagsJSON, err := json.Marshal(tags)
	if err != nil {
		return sdk.CognitiveMutationResult{}, fmt.Errorf("encode corrected memory tags: %w", err)
	}
	res, err := tx.Exec(`
		UPDATE memory_items SET status = ?, updated_at = ?
		WHERE id = ? AND scope = ? AND status = ? AND frozen = ?
	`, MemoryStatusSuperseded, dbTimeValue(now), old.ID, old.Scope, old.Status, boolInt(old.Frozen))
	if err != nil {
		return sdk.CognitiveMutationResult{}, fmt.Errorf("supersede old memory item: %w", err)
	}
	if affected, err := res.RowsAffected(); err != nil || affected != 1 {
		if err != nil {
			return sdk.CognitiveMutationResult{}, fmt.Errorf("check superseded memory rows: %w", err)
		}
		return sdk.CognitiveMutationResult{}, fmt.Errorf("memory item %q changed concurrently; correction not applied", old.ID)
	}

	_, err = tx.Exec(`
		INSERT INTO memory_items
			(id, scope, kind, content, tags, source, confidence, strength,
			 use_count, success_count, failure_count, emotional_salience, last_used_at, created_at,
			 status, source_event_id, source_message_seq, write_source, observed_at, updated_at,
			 frozen, supersedes_id)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, 0, 0, 0, 0, NULL, ?, ?, ?, ?, ?, ?, ?, ?, ?)
	`, newID, old.Scope, kind, req.Content, string(tagsJSON), source, confidence, strength,
		dbTimeValue(now), MemoryStatusActive, sourceEventID, sourceMessageSeq, "governance_correct",
		dbTimeValue(now), dbTimeValue(now), frozen, old.ID)
	if err != nil {
		return sdk.CognitiveMutationResult{}, fmt.Errorf("insert corrected memory item: %w", err)
	}

	auditID, err := insertCognitiveAuditTx(tx, cognitiveAuditInsert{
		Domain:           "memory",
		Action:           "correct",
		Scope:            old.Scope,
		TargetID:         old.ID,
		RelatedID:        newID,
		SupersedesID:     old.ID,
		BeforeStatus:     old.Status,
		AfterStatus:      MemoryStatusActive,
		SourceEventID:    sourceEventID,
		SourceMessageSeq: sourceMessageSeq,
		ActorID:          req.ActorID,
		Reason:           req.Reason,
		CrossScope:       cross,
		CreatedAt:        now,
	}, old.Content, req.Content)
	if err != nil {
		return sdk.CognitiveMutationResult{}, err
	}
	if err := tx.Commit(); err != nil {
		return sdk.CognitiveMutationResult{}, fmt.Errorf("commit memory correction: %w", err)
	}
	result.RelatedID = newID
	result.Applied = true
	result.AuditID = auditID
	return result, nil
}

// ForgetMemory 将长期记忆标记为 deleted tombstone，保留行与纠偏链供管理员恢复。
func (s *Store) ForgetMemory(req sdk.MemoryTargetRequest) (sdk.CognitiveMutationResult, error) {
	if strings.TrimSpace(req.TargetID) == "" {
		return sdk.CognitiveMutationResult{}, fmt.Errorf("memory target_id is required")
	}
	if err := requireGovernanceConfirm(req.DryRun, req.Confirm); err != nil {
		return sdk.CognitiveMutationResult{}, err
	}
	req.Scope = strings.TrimSpace(req.Scope)
	req.TargetID = strings.TrimSpace(req.TargetID)
	if err := validateMemoryScope(req.Scope); err != nil {
		return sdk.CognitiveMutationResult{}, err
	}

	tx, err := s.db.Begin()
	if err != nil {
		return sdk.CognitiveMutationResult{}, fmt.Errorf("begin memory forget: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	var old MemoryItemRecord
	err = scanMemoryItemRow(tx.QueryRow(`SELECT `+memoryItemColumns+` FROM memory_items WHERE id = ?`, req.TargetID), &old)
	if errors.Is(err, sql.ErrNoRows) {
		return sdk.CognitiveMutationResult{}, fmt.Errorf("memory item %q not found", req.TargetID)
	}
	if err != nil {
		return sdk.CognitiveMutationResult{}, fmt.Errorf("load memory item for forget: %w", err)
	}
	cross, err := governanceCrossScope(req.Scope, old.Scope, req.CrossScope, req.ActorIsAdmin)
	if err != nil {
		return sdk.CognitiveMutationResult{}, err
	}
	if old.Status == MemoryStatusDeleted {
		return sdk.CognitiveMutationResult{}, fmt.Errorf("memory item %q is already deleted", old.ID)
	}
	result := sdk.CognitiveMutationResult{
		Domain:       "memory",
		Action:       "forget",
		Scope:        old.Scope,
		TargetID:     old.ID,
		SupersedesID: old.SupersedesID,
		BeforeStatus: old.Status,
		AfterStatus:  MemoryStatusDeleted,
		CrossScope:   cross,
		DryRun:       req.DryRun,
	}
	if req.DryRun {
		return result, nil
	}

	now := time.Now().UTC()
	res, err := tx.Exec(`
		UPDATE memory_items SET status = ?, updated_at = ?
		WHERE id = ? AND scope = ? AND status = ? AND frozen = ?
	`, MemoryStatusDeleted, dbTimeValue(now), old.ID, old.Scope, old.Status, boolInt(old.Frozen))
	if err != nil {
		return sdk.CognitiveMutationResult{}, fmt.Errorf("soft delete memory item: %w", err)
	}
	if affected, err := res.RowsAffected(); err != nil || affected != 1 {
		if err != nil {
			return sdk.CognitiveMutationResult{}, fmt.Errorf("check soft-deleted memory rows: %w", err)
		}
		return sdk.CognitiveMutationResult{}, fmt.Errorf("memory item %q changed concurrently; forget not applied", old.ID)
	}
	auditID, err := insertCognitiveAuditTx(tx, cognitiveAuditInsert{
		Domain:           "memory",
		Action:           "forget",
		Scope:            old.Scope,
		TargetID:         old.ID,
		SupersedesID:     old.SupersedesID,
		BeforeStatus:     old.Status,
		AfterStatus:      MemoryStatusDeleted,
		SourceEventID:    old.SourceEventID,
		SourceMessageSeq: old.SourceMessageSeq,
		ActorID:          req.ActorID,
		Reason:           req.Reason,
		CrossScope:       cross,
		CreatedAt:        now,
	}, old.Content)
	if err != nil {
		return sdk.CognitiveMutationResult{}, err
	}
	if err := tx.Commit(); err != nil {
		return sdk.CognitiveMutationResult{}, fmt.Errorf("commit memory forget: %w", err)
	}
	result.Applied = true
	result.AuditID = auditID
	return result, nil
}

// RestoreMemory 恢复 archived/superseded/deleted 条目。若 superseded 条目仍有 active 后继，
// 或同 scope 已有同内容条目，则拒绝恢复，避免产生双活或重复内容。
func (s *Store) RestoreMemory(req sdk.MemoryTargetRequest) (sdk.CognitiveMutationResult, error) {
	if strings.TrimSpace(req.TargetID) == "" {
		return sdk.CognitiveMutationResult{}, fmt.Errorf("memory target_id is required")
	}
	if err := requireGovernanceConfirm(req.DryRun, req.Confirm); err != nil {
		return sdk.CognitiveMutationResult{}, err
	}
	req.Scope = strings.TrimSpace(req.Scope)
	req.TargetID = strings.TrimSpace(req.TargetID)
	if err := validateMemoryScope(req.Scope); err != nil {
		return sdk.CognitiveMutationResult{}, err
	}

	tx, err := s.db.Begin()
	if err != nil {
		return sdk.CognitiveMutationResult{}, fmt.Errorf("begin memory restore: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	var old MemoryItemRecord
	err = scanMemoryItemRow(tx.QueryRow(`SELECT `+memoryItemColumns+` FROM memory_items WHERE id = ?`, req.TargetID), &old)
	if errors.Is(err, sql.ErrNoRows) {
		return sdk.CognitiveMutationResult{}, fmt.Errorf("memory item %q not found", req.TargetID)
	}
	if err != nil {
		return sdk.CognitiveMutationResult{}, fmt.Errorf("load memory item for restore: %w", err)
	}
	cross, err := governanceCrossScope(req.Scope, old.Scope, req.CrossScope, req.ActorIsAdmin)
	if err != nil {
		return sdk.CognitiveMutationResult{}, err
	}
	switch old.Status {
	case MemoryStatusArchived, MemoryStatusSuperseded, MemoryStatusDeleted:
	case MemoryStatusActive:
		return sdk.CognitiveMutationResult{}, fmt.Errorf("memory item %q is already active", old.ID)
	default:
		return sdk.CognitiveMutationResult{}, fmt.Errorf("memory item %q has invalid status %q", old.ID, old.Status)
	}
	chainActiveID, err := findActiveMemoryChainConflictTx(tx, old.Scope, old.ID)
	if err != nil {
		return sdk.CognitiveMutationResult{}, err
	}
	if chainActiveID != "" {
		return sdk.CognitiveMutationResult{}, fmt.Errorf("memory item %q belongs to a supersede chain with active item %q; deactivate the other chain item before restore", old.ID, chainActiveID)
	}
	var conflictID, conflictStatus string
	err = tx.QueryRow(`SELECT id, status FROM memory_items WHERE scope = ? AND content = ? AND id <> ? LIMIT 1`,
		old.Scope, old.Content, old.ID).Scan(&conflictID, &conflictStatus)
	if err == nil {
		return sdk.CognitiveMutationResult{}, fmt.Errorf("memory content already exists as %q in state %q", conflictID, conflictStatus)
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return sdk.CognitiveMutationResult{}, fmt.Errorf("check memory restore conflict: %w", err)
	}

	result := sdk.CognitiveMutationResult{
		Domain:       "memory",
		Action:       "restore",
		Scope:        old.Scope,
		TargetID:     old.ID,
		SupersedesID: old.SupersedesID,
		BeforeStatus: old.Status,
		AfterStatus:  MemoryStatusActive,
		CrossScope:   cross,
		DryRun:       req.DryRun,
	}
	if req.DryRun {
		return result, nil
	}
	now := time.Now().UTC()
	res, err := tx.Exec(`
		UPDATE memory_items SET status = ?, updated_at = ?
		WHERE id = ? AND scope = ? AND status = ? AND frozen = ?
	`, MemoryStatusActive, dbTimeValue(now), old.ID, old.Scope, old.Status, boolInt(old.Frozen))
	if err != nil {
		return sdk.CognitiveMutationResult{}, fmt.Errorf("restore memory item: %w", err)
	}
	if affected, err := res.RowsAffected(); err != nil || affected != 1 {
		if err != nil {
			return sdk.CognitiveMutationResult{}, fmt.Errorf("check restored memory rows: %w", err)
		}
		return sdk.CognitiveMutationResult{}, fmt.Errorf("memory item %q changed concurrently; restore not applied", old.ID)
	}
	auditID, err := insertCognitiveAuditTx(tx, cognitiveAuditInsert{
		Domain:           "memory",
		Action:           "restore",
		Scope:            old.Scope,
		TargetID:         old.ID,
		SupersedesID:     old.SupersedesID,
		BeforeStatus:     old.Status,
		AfterStatus:      MemoryStatusActive,
		SourceEventID:    old.SourceEventID,
		SourceMessageSeq: old.SourceMessageSeq,
		ActorID:          req.ActorID,
		Reason:           req.Reason,
		CrossScope:       cross,
		CreatedAt:        now,
	}, old.Content)
	if err != nil {
		return sdk.CognitiveMutationResult{}, err
	}
	if err := tx.Commit(); err != nil {
		return sdk.CognitiveMutationResult{}, fmt.Errorf("commit memory restore: %w", err)
	}
	result.Applied = true
	result.AuditID = auditID
	return result, nil
}

// findMemorySupersedeChildTx / findLearningSupersedeChildTx 返回直接后继；
// 纠偏只允许扩展链尾，避免基于任意旧版本分叉出多个活版本。
func findMemorySupersedeChildTx(tx *sql.Tx, scope, targetID string) (string, error) {
	var childID string
	err := tx.QueryRow(`SELECT id FROM memory_items WHERE scope = ? AND supersedes_id = ? LIMIT 1`, scope, targetID).Scan(&childID)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	if err != nil {
		return "", fmt.Errorf("check memory supersede children: %w", err)
	}
	return childID, nil
}

func findLearningSupersedeChildTx(tx *sql.Tx, scope, targetID string) (string, error) {
	var childID string
	err := tx.QueryRow(`SELECT id FROM learning_items WHERE scope = ? AND supersedes_id = ? LIMIT 1`, scope, targetID).Scan(&childID)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	if err != nil {
		return "", fmt.Errorf("check learning supersede children: %w", err)
	}
	return childID, nil
}

// findActiveLearningChainConflictTx 检查目标所在的整个 supersede 连通分量（祖先、传递后继与
// 兄弟分支），不只看直接父子。pinned 也视为 live，避免 candidate 晋升或恢复时出现双活。
func findActiveLearningChainConflictTx(tx *sql.Tx, scope, targetID string) (string, error) {
	return findLiveSupersedeComponentConflictTx(tx, "learning_items", scope, targetID,
		LearningStatusActive, LearningStatusPinned)
}

// findActiveMemoryChainConflictTx 在目标所属纠偏链的整个连通分量中查找 active 条目。
func findActiveMemoryChainConflictTx(tx *sql.Tx, scope, targetID string) (string, error) {
	return findLiveSupersedeComponentConflictTx(tx, "memory_items", scope, targetID, MemoryStatusActive)
}

type supersedeQueryer interface {
	Query(query string, args ...any) (*sql.Rows, error)
}

func findLiveSupersedeComponentConflictTx(q supersedeQueryer, table, scope, targetID string, liveStatuses ...string) (string, error) {
	if table != "memory_items" && table != "learning_items" {
		return "", fmt.Errorf("unsupported supersede table %q", table)
	}
	rows, err := q.Query(`SELECT id, supersedes_id, status FROM `+table+` WHERE scope = ?`, scope)
	if err != nil {
		return "", fmt.Errorf("load %s supersede component: %w", table, err)
	}
	statuses := make(map[string]string)
	adjacency := make(map[string][]string)
	for rows.Next() {
		var id, parent, status string
		if err := rows.Scan(&id, &parent, &status); err != nil {
			_ = rows.Close()
			return "", fmt.Errorf("scan %s supersede component: %w", table, err)
		}
		id = strings.TrimSpace(id)
		parent = strings.TrimSpace(parent)
		statuses[id] = strings.ToLower(strings.TrimSpace(status))
		if parent != "" {
			adjacency[id] = append(adjacency[id], parent)
			adjacency[parent] = append(adjacency[parent], id)
		}
	}
	if err := rows.Err(); err != nil {
		_ = rows.Close()
		return "", fmt.Errorf("iterate %s supersede component: %w", table, err)
	}
	if err := rows.Close(); err != nil {
		return "", err
	}
	live := make(map[string]bool, len(liveStatuses))
	for _, status := range liveStatuses {
		live[strings.ToLower(strings.TrimSpace(status))] = true
	}
	seen := map[string]bool{targetID: true}
	queue := []string{targetID}
	for len(queue) > 0 {
		current := queue[0]
		queue = queue[1:]
		for _, neighbor := range adjacency[current] {
			if seen[neighbor] {
				continue
			}
			seen[neighbor] = true
			if neighbor != targetID && live[statuses[neighbor]] {
				return neighbor, nil
			}
			queue = append(queue, neighbor)
		}
	}
	return "", nil
}

// CorrectLearning 原子创建一条纠正后的学习条目、将旧条目标记为 superseded，并写入审计。
func (s *Store) CorrectLearning(req sdk.LearningCorrectionRequest) (sdk.CognitiveMutationResult, error) {
	if strings.TrimSpace(req.TargetID) == "" {
		return sdk.CognitiveMutationResult{}, fmt.Errorf("learning target_id is required")
	}
	if err := requireGovernanceConfirm(req.DryRun, req.Confirm); err != nil {
		return sdk.CognitiveMutationResult{}, err
	}
	req.Scope = strings.TrimSpace(req.Scope)
	req.TargetID = strings.TrimSpace(req.TargetID)
	if err := validateMemoryScope(req.Scope); err != nil {
		return sdk.CognitiveMutationResult{}, err
	}
	if req.SourceMessageSeq < 0 {
		return sdk.CognitiveMutationResult{}, fmt.Errorf("learning source_message_seq must not be negative")
	}

	tx, err := s.db.Begin()
	if err != nil {
		return sdk.CognitiveMutationResult{}, fmt.Errorf("begin learning correction: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	var old LearningItemRecord
	err = scanLearningItemRow(tx.QueryRow(`SELECT `+learningItemColumns+` FROM learning_items WHERE id = ?`, req.TargetID), &old)
	if errors.Is(err, sql.ErrNoRows) {
		return sdk.CognitiveMutationResult{}, fmt.Errorf("learning item %q not found", req.TargetID)
	}
	if err != nil {
		return sdk.CognitiveMutationResult{}, fmt.Errorf("load learning item for correction: %w", err)
	}
	cross, err := governanceCrossScope(req.Scope, old.Scope, req.CrossScope, req.ActorIsAdmin)
	if err != nil {
		return sdk.CognitiveMutationResult{}, err
	}
	switch old.Status {
	case LearningStatusCandidate, LearningStatusActive, LearningStatusPinned, LearningStatusArchived:
	case LearningStatusSuperseded:
		return sdk.CognitiveMutationResult{}, fmt.Errorf("learning item %q is already superseded", old.ID)
	case LearningStatusDeleted:
		return sdk.CognitiveMutationResult{}, fmt.Errorf("learning item %q is deleted; review/restore it through an explicit governance operation first", old.ID)
	default:
		return sdk.CognitiveMutationResult{}, fmt.Errorf("learning item %q has invalid status %q", old.ID, old.Status)
	}

	kind := strings.TrimSpace(req.Kind)
	if kind == "" {
		kind = old.Kind
	}
	kind, err = normalizeLearningKindForWrite(kind)
	if err != nil {
		return sdk.CognitiveMutationResult{}, err
	}
	content := strings.TrimSpace(req.Content)
	if content == "" {
		content = old.Content
	}
	if utf8.RuneCountInString(content) > 500 {
		return sdk.CognitiveMutationResult{}, fmt.Errorf("learning content is too long (max 500 runes)")
	}
	title := strings.TrimSpace(req.Title)
	if title == "" {
		title = old.Title
	}
	if utf8.RuneCountInString(title) > 80 {
		return sdk.CognitiveMutationResult{}, fmt.Errorf("learning title is too long (max 80 runes)")
	}
	trigger := strings.TrimSpace(req.Trigger)
	if trigger == "" {
		trigger = old.Trigger
	}
	if utf8.RuneCountInString(trigger) > 160 {
		return sdk.CognitiveMutationResult{}, fmt.Errorf("learning trigger is too long (max 160 runes)")
	}
	hints := req.ToolHints
	if hints == nil {
		hints = append([]string(nil), old.ToolHints...)
	} else {
		hints = append([]string(nil), hints...)
	}
	tags := req.Tags
	if tags == nil {
		tags = append([]string(nil), old.Tags...)
	} else {
		tags = append([]string(nil), tags...)
	}
	confidence := old.Confidence
	if req.Confidence > 0 {
		confidence = clamp(req.Confidence, 0, 1)
	}
	status := strings.ToLower(strings.TrimSpace(req.Status))
	if status == "" {
		status = LearningStatusActive
	}
	switch status {
	case LearningStatusCandidate, LearningStatusActive, LearningStatusPinned:
	default:
		return sdk.CognitiveMutationResult{}, fmt.Errorf("invalid corrected learning status %q; allowed statuses are candidate, active, pinned", req.Status)
	}
	if kind == old.Kind && content == old.Content {
		return sdk.CognitiveMutationResult{}, fmt.Errorf("corrected learning kind/content must differ from the target")
	}
	if chainActiveID, chainErr := findActiveLearningChainConflictTx(tx, old.Scope, old.ID); chainErr != nil {
		return sdk.CognitiveMutationResult{}, chainErr
	} else if chainActiveID != "" {
		return sdk.CognitiveMutationResult{}, fmt.Errorf("learning item %q belongs to a supersede chain with active item %q; deactivate the other chain item before correction", old.ID, chainActiveID)
	}
	if childID, childErr := findLearningSupersedeChildTx(tx, old.Scope, old.ID); childErr != nil {
		return sdk.CognitiveMutationResult{}, childErr
	} else if childID != "" {
		return sdk.CognitiveMutationResult{}, fmt.Errorf("learning item %q already has supersede descendant %q; corrections may only extend a leaf version", old.ID, childID)
	}

	var conflictID, conflictStatus string
	err = tx.QueryRow(`SELECT id, status FROM learning_items WHERE scope = ? AND kind = ? AND content = ? AND id <> ? LIMIT 1`,
		old.Scope, kind, content, old.ID).Scan(&conflictID, &conflictStatus)
	if err == nil {
		return sdk.CognitiveMutationResult{}, fmt.Errorf("learning content already exists as %q in state %q; refusing duplicate correction", conflictID, conflictStatus)
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return sdk.CognitiveMutationResult{}, fmt.Errorf("check learning correction conflict: %w", err)
	}

	newID := newLearningID()
	now := time.Now().UTC()
	result := sdk.CognitiveMutationResult{
		Domain:       "learning",
		Action:       "correct",
		Scope:        old.Scope,
		TargetID:     old.ID,
		SupersedesID: old.ID,
		BeforeStatus: old.Status,
		AfterStatus:  status,
		CrossScope:   cross,
		DryRun:       req.DryRun,
	}
	if req.DryRun {
		return result, nil
	}

	res, err := tx.Exec(`
		UPDATE learning_items SET status = ?, updated_at = ?
		WHERE id = ? AND scope = ? AND status = ? AND frozen = ?
	`, LearningStatusSuperseded, dbTimeValue(now), old.ID, old.Scope, old.Status, boolInt(old.Frozen))
	if err != nil {
		return sdk.CognitiveMutationResult{}, fmt.Errorf("supersede old learning item: %w", err)
	}
	if affected, err := res.RowsAffected(); err != nil || affected != 1 {
		if err != nil {
			return sdk.CognitiveMutationResult{}, fmt.Errorf("check superseded learning rows: %w", err)
		}
		return sdk.CognitiveMutationResult{}, fmt.Errorf("learning item %q changed concurrently; correction not applied", old.ID)
	}
	hintsJSON, err := json.Marshal(hints)
	if err != nil {
		return sdk.CognitiveMutationResult{}, fmt.Errorf("encode corrected learning tool hints: %w", err)
	}
	tagsJSON, err := json.Marshal(tags)
	if err != nil {
		return sdk.CognitiveMutationResult{}, fmt.Errorf("encode corrected learning tags: %w", err)
	}
	sourceEventID := strings.TrimSpace(req.SourceEventID)
	if sourceEventID == "" {
		sourceEventID = old.SourceEventID
	}
	sourceMessageSeq := req.SourceMessageSeq
	if sourceMessageSeq == 0 {
		sourceMessageSeq = old.SourceMessageSeq
	}
	_, err = tx.Exec(`
		INSERT INTO learning_items
			(id, scope, kind, title, content, trigger, tool_hints, tags, confidence, status,
			 use_count, success_count, failure_count, last_used_at, created_at,
			 frozen, supersedes_id, source_event_id, source_message_seq, write_source, observed_at, updated_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, 0, 0, 0, NULL, ?, ?, ?, ?, ?, ?, ?, ?)
	`, newID, old.Scope, kind, title, content, trigger, string(hintsJSON), string(tagsJSON),
		confidence, status, dbTimeValue(now), boolInt(req.Frozen), old.ID, sourceEventID,
		sourceMessageSeq, "governance_correct", dbTimeValue(now), dbTimeValue(now))
	if err != nil {
		return sdk.CognitiveMutationResult{}, fmt.Errorf("insert corrected learning item: %w", err)
	}

	auditID, err := insertCognitiveAuditTx(tx, cognitiveAuditInsert{
		Domain:           "learning",
		Action:           "correct",
		Scope:            old.Scope,
		TargetID:         old.ID,
		RelatedID:        newID,
		SupersedesID:     old.ID,
		BeforeStatus:     old.Status,
		AfterStatus:      status,
		SourceEventID:    sourceEventID,
		SourceMessageSeq: sourceMessageSeq,
		ActorID:          req.ActorID,
		Reason:           req.Reason,
		CrossScope:       cross,
		CreatedAt:        now,
	}, old.Content, content)
	if err != nil {
		return sdk.CognitiveMutationResult{}, err
	}
	if err := tx.Commit(); err != nil {
		return sdk.CognitiveMutationResult{}, fmt.Errorf("commit learning correction: %w", err)
	}
	result.RelatedID = newID
	result.Applied = true
	result.AuditID = auditID
	return result, nil
}

// SaveLearningItemAudited 保留 SaveLearningItem 的合并/保护语义，同时把本次写入与脱敏审计
// 放进同一事务。自动抽取与 learning_teach 使用该入口；普通测试 fake 可继续走 SaveLearningItem。
func (s *Store) SaveLearningItemAudited(item LearningItemRecord, opts sdk.CognitiveAuditOptions) (string, sdk.CognitiveMutationResult, error) {
	if err := validateCognitiveAuditOptions(item.Scope, opts); err != nil {
		return "", sdk.CognitiveMutationResult{}, err
	}
	requestScope := strings.TrimSpace(opts.Scope)
	itemScope := strings.TrimSpace(item.Scope)
	if requestScope != "" && requestScope != itemScope && (!opts.CrossScope || !opts.ActorIsAdmin) {
		return "", sdk.CognitiveMutationResult{}, fmt.Errorf("learning write target is outside the requested scope; cross-scope writes require cross_scope=true and an administrator")
	}
	item.Scope = strings.TrimSpace(item.Scope)
	item.Kind = strings.ToLower(strings.TrimSpace(item.Kind))
	item.Title = strings.TrimSpace(item.Title)
	item.Content = strings.TrimSpace(item.Content)
	item.Trigger = strings.TrimSpace(item.Trigger)
	item.SourceEventID = strings.TrimSpace(item.SourceEventID)
	item.SupersedesID = strings.TrimSpace(item.SupersedesID)
	item.WriteSource = strings.TrimSpace(item.WriteSource)
	if item.Scope == "" || item.Kind == "" || item.Content == "" {
		return "", sdk.CognitiveMutationResult{}, fmt.Errorf("scope, kind and content are required")
	}
	if err := validateMemoryScope(item.Scope); err != nil {
		return "", sdk.CognitiveMutationResult{}, err
	}
	if item.SourceMessageSeq < 0 {
		return "", sdk.CognitiveMutationResult{}, fmt.Errorf("learning source_message_seq must not be negative")
	}
	if item.SupersedesID != "" {
		return "", sdk.CognitiveMutationResult{}, fmt.Errorf("learning supersedes_id is managed by correction governance; use learning_correct")
	}
	kind, err := normalizeLearningKindForWrite(item.Kind)
	if err != nil {
		return "", sdk.CognitiveMutationResult{}, err
	}
	item.Kind = kind
	status, err := normalizeLearningStatus(item.Status)
	if err != nil {
		return "", sdk.CognitiveMutationResult{}, err
	}
	item.Status = status
	if item.ID == "" {
		item.ID = newLearningID()
	}
	now := time.Now().UTC()
	if item.CreatedAt.IsZero() {
		item.CreatedAt = now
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
	hintsJSON, err := json.Marshal(item.ToolHints)
	if err != nil {
		return "", sdk.CognitiveMutationResult{}, fmt.Errorf("encode learning tool hints: %w", err)
	}
	tagsJSON, err := json.Marshal(item.Tags)
	if err != nil {
		return "", sdk.CognitiveMutationResult{}, fmt.Errorf("encode learning tags: %w", err)
	}

	tx, err := s.db.Begin()
	if err != nil {
		return "", sdk.CognitiveMutationResult{}, fmt.Errorf("begin audited learning save: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	var existing LearningItemRecord
	found := false
	err = scanLearningItemRow(tx.QueryRow(`SELECT `+learningItemColumns+` FROM learning_items WHERE scope = ? AND kind = ? AND content = ?`,
		item.Scope, item.Kind, item.Content), &existing)
	if err == nil {
		found = true
	} else if !errors.Is(err, sql.ErrNoRows) {
		return "", sdk.CognitiveMutationResult{}, fmt.Errorf("load existing learning item for audited save: %w", err)
	}

	action := strings.TrimSpace(opts.Action)
	if action == "" {
		action = "teach"
	}
	beforeStatus := ""
	if found {
		beforeStatus = existing.Status
	}
	result := sdk.CognitiveMutationResult{
		Domain:       "learning",
		Action:       action,
		Scope:        item.Scope,
		TargetID:     item.ID,
		BeforeStatus: beforeStatus,
		AfterStatus:  item.Status,
		CrossScope:   opts.CrossScope,
		DryRun:       opts.DryRun,
	}
	if found && (item.Status == LearningStatusActive || item.Status == LearningStatusPinned) &&
		(existing.Status == LearningStatusCandidate || existing.Status == LearningStatusActive) {
		activeID, chainErr := findActiveLearningChainConflictTx(tx, item.Scope, existing.ID)
		if chainErr != nil {
			return "", sdk.CognitiveMutationResult{}, chainErr
		}
		if activeID != "" {
			return "", sdk.CognitiveMutationResult{}, fmt.Errorf("learning item %q cannot be promoted: supersede chain already has active item %q", existing.ID, activeID)
		}
	}
	if opts.DryRun {
		if found {
			result.TargetID = existing.ID
			result.AfterStatus = existing.Status
		}
		return result.TargetID, result, nil
	}

	frozen := boolInt(item.Frozen)
	execResult, err := tx.Exec(`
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
		string(hintsJSON), string(tagsJSON), item.Confidence, item.Status,
		item.UseCount, item.SuccessCount, item.FailureCount, dbTimeValue(item.LastUsedAt), dbTimeValue(item.CreatedAt),
		frozen, item.SupersedesID, item.SourceEventID, item.SourceMessageSeq, item.WriteSource,
		dbTimeValue(item.ObservedAt), dbTimeValue(item.UpdatedAt))
	if err != nil {
		return "", sdk.CognitiveMutationResult{}, fmt.Errorf("save learning item with audit: %w", err)
	}
	var currentID, currentStatus, currentSupersedes string
	if err := tx.QueryRow(`SELECT id, status, supersedes_id FROM learning_items WHERE scope = ? AND kind = ? AND content = ?`,
		item.Scope, item.Kind, item.Content).Scan(&currentID, &currentStatus, &currentSupersedes); err != nil {
		return "", sdk.CognitiveMutationResult{}, fmt.Errorf("reload audited learning item: %w", err)
	}
	affected, _ := execResult.RowsAffected()

	sourceEventID := strings.TrimSpace(opts.SourceEventID)
	if sourceEventID == "" {
		sourceEventID = item.SourceEventID
	}
	sourceMessageSeq := opts.SourceMessageSeq
	if sourceMessageSeq == 0 {
		sourceMessageSeq = item.SourceMessageSeq
	}
	auditID, err := insertCognitiveAuditTx(tx, cognitiveAuditInsert{
		Domain:           "learning",
		Action:           action,
		Scope:            item.Scope,
		TargetID:         currentID,
		SupersedesID:     currentSupersedes,
		BeforeStatus:     beforeStatus,
		AfterStatus:      currentStatus,
		SourceEventID:    sourceEventID,
		SourceMessageSeq: sourceMessageSeq,
		ActorID:          opts.ActorID,
		Reason:           opts.Reason,
		CrossScope:       opts.CrossScope,
		CreatedAt:        now,
	}, existing.Content, item.Content)
	if err != nil {
		return "", sdk.CognitiveMutationResult{}, err
	}
	if err := tx.Commit(); err != nil {
		return "", sdk.CognitiveMutationResult{}, fmt.Errorf("commit audited learning save: %w", err)
	}
	result.TargetID = currentID
	result.SupersedesID = currentSupersedes
	result.AfterStatus = currentStatus
	result.AuditID = auditID
	result.Applied = affected > 0
	return currentID, result, nil
}

// SaveMemoryItemAudited 保留 SaveMemoryItem 的 (scope, content) 去重与保护语义，
// 并把写入/重复尝试与脱敏审计放在同一事务。memory_save 在真实 Store 上走该入口。
func (s *Store) SaveMemoryItemAudited(item MemoryItemRecord, opts sdk.CognitiveAuditOptions) (string, sdk.CognitiveMutationResult, error) {
	if err := validateCognitiveAuditOptions(item.Scope, opts); err != nil {
		return "", sdk.CognitiveMutationResult{}, err
	}
	if requestScope, itemScope := strings.TrimSpace(opts.Scope), strings.TrimSpace(item.Scope); requestScope != "" && requestScope != itemScope && (!opts.CrossScope || !opts.ActorIsAdmin) {
		return "", sdk.CognitiveMutationResult{}, fmt.Errorf("memory write target is outside the requested scope; cross-scope writes require cross_scope=true and an administrator")
	}
	item.Scope = strings.TrimSpace(item.Scope)
	item.Content = strings.TrimSpace(item.Content)
	if item.Scope == "" || item.Content == "" {
		return "", sdk.CognitiveMutationResult{}, fmt.Errorf("memory scope and content are required")
	}
	if err := validateMemoryScope(item.Scope); err != nil {
		return "", sdk.CognitiveMutationResult{}, err
	}
	if item.SourceMessageSeq < 0 {
		return "", sdk.CognitiveMutationResult{}, fmt.Errorf("memory source_message_seq must not be negative")
	}
	kind, err := normalizeMemoryKindForWrite(item.Kind)
	if err != nil {
		return "", sdk.CognitiveMutationResult{}, err
	}
	item.Kind = kind
	status := strings.ToLower(strings.TrimSpace(item.Status))
	if status == "" {
		status = MemoryStatusActive
	}
	if !ValidMemoryStatus(status) {
		return "", sdk.CognitiveMutationResult{}, fmt.Errorf("invalid memory status %q", item.Status)
	}
	item.Status = status
	if item.ID == "" {
		item.ID = newMemoryID()
	}
	now := time.Now().UTC()
	if item.CreatedAt.IsZero() {
		item.CreatedAt = now
	}
	if item.ObservedAt.IsZero() {
		item.ObservedAt = item.CreatedAt
	}
	if item.UpdatedAt.IsZero() {
		item.UpdatedAt = item.CreatedAt
	}
	item.WriteSource = strings.TrimSpace(item.WriteSource)
	if item.WriteSource == "" {
		item.WriteSource = "direct"
	}
	item.SourceEventID = strings.TrimSpace(item.SourceEventID)
	item.SupersedesID = strings.TrimSpace(item.SupersedesID)
	if len([]rune(item.SupersedesID)) > 256 {
		return "", sdk.CognitiveMutationResult{}, fmt.Errorf("memory supersedes_id is too long")
	}
	if item.SupersedesID != "" {
		return "", sdk.CognitiveMutationResult{}, fmt.Errorf("memory supersedes_id is managed by correction governance; use memory_correct")
	}
	item.Confidence = clamp(item.Confidence, 0, 1)
	item.Strength = clamp(item.Strength, 0, 2)
	item.EmotionalSalience = clamp(item.EmotionalSalience, 0, 1)
	if item.Tags == nil {
		item.Tags = []string{}
	}
	tagsJSON, err := json.Marshal(item.Tags)
	if err != nil {
		return "", sdk.CognitiveMutationResult{}, fmt.Errorf("encode memory tags: %w", err)
	}

	tx, err := s.db.Begin()
	if err != nil {
		return "", sdk.CognitiveMutationResult{}, fmt.Errorf("begin audited memory save: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	var existing MemoryItemRecord
	found := false
	err = scanMemoryItemRow(tx.QueryRow(`SELECT `+memoryItemColumns+` FROM memory_items WHERE scope = ? AND content = ?`,
		item.Scope, item.Content), &existing)
	if err == nil {
		found = true
	} else if !errors.Is(err, sql.ErrNoRows) {
		return "", sdk.CognitiveMutationResult{}, fmt.Errorf("load existing memory item for audited save: %w", err)
	}
	if found && (existing.Frozen || strings.ToLower(strings.TrimSpace(existing.Status)) != MemoryStatusActive) {
		return "", sdk.CognitiveMutationResult{}, fmt.Errorf("memory item with same content is in protected state (%s); use correction or restore", existing.Status)
	}

	action := strings.TrimSpace(opts.Action)
	if action == "" {
		action = "save"
	}
	beforeStatus := ""
	if found {
		beforeStatus = existing.Status
	}
	result := sdk.CognitiveMutationResult{
		Domain:       "memory",
		Action:       action,
		Scope:        item.Scope,
		TargetID:     item.ID,
		BeforeStatus: beforeStatus,
		AfterStatus:  item.Status,
		CrossScope:   opts.CrossScope,
		DryRun:       opts.DryRun,
	}
	if opts.DryRun {
		if found {
			result.TargetID = existing.ID
			result.AfterStatus = existing.Status
		}
		return result.TargetID, result, nil
	}

	frozen := boolInt(item.Frozen)
	execResult, err := tx.Exec(`
		INSERT INTO memory_items
			(id, scope, kind, content, tags, source, confidence, strength,
			 use_count, success_count, failure_count, emotional_salience, last_used_at, created_at,
			 status, source_event_id, source_message_seq, write_source, observed_at, updated_at,
			 frozen, supersedes_id)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(scope, content) DO NOTHING
	`, item.ID, item.Scope, item.Kind, item.Content, string(tagsJSON), item.Source,
		item.Confidence, item.Strength, item.UseCount, item.SuccessCount, item.FailureCount,
		item.EmotionalSalience, dbTimeValue(item.LastUsedAt), dbTimeValue(item.CreatedAt),
		item.Status, item.SourceEventID, item.SourceMessageSeq, item.WriteSource,
		dbTimeValue(item.ObservedAt), dbTimeValue(item.UpdatedAt), frozen, item.SupersedesID)
	if err != nil {
		return "", sdk.CognitiveMutationResult{}, fmt.Errorf("save memory item with audit: %w", err)
	}
	affected, _ := execResult.RowsAffected()
	currentID := item.ID
	currentStatus := item.Status
	currentSupersedes := item.SupersedesID
	if affected == 0 {
		var current MemoryItemRecord
		if err := scanMemoryItemRow(tx.QueryRow(`SELECT `+memoryItemColumns+` FROM memory_items WHERE scope = ? AND content = ?`,
			item.Scope, item.Content), &current); err != nil {
			return "", sdk.CognitiveMutationResult{}, fmt.Errorf("reload audited memory item: %w", err)
		}
		if current.Frozen || strings.ToLower(strings.TrimSpace(current.Status)) != MemoryStatusActive {
			return "", sdk.CognitiveMutationResult{}, fmt.Errorf("memory item with same content is in protected state (%s); use correction or restore", current.Status)
		}
		currentID = current.ID
		currentStatus = current.Status
		currentSupersedes = current.SupersedesID
	}

	sourceEventID := strings.TrimSpace(opts.SourceEventID)
	if sourceEventID == "" {
		sourceEventID = item.SourceEventID
	}
	sourceMessageSeq := opts.SourceMessageSeq
	if sourceMessageSeq == 0 {
		sourceMessageSeq = item.SourceMessageSeq
	}
	auditID, err := insertCognitiveAuditTx(tx, cognitiveAuditInsert{
		Domain:           "memory",
		Action:           action,
		Scope:            item.Scope,
		TargetID:         currentID,
		SupersedesID:     currentSupersedes,
		BeforeStatus:     beforeStatus,
		AfterStatus:      currentStatus,
		SourceEventID:    sourceEventID,
		SourceMessageSeq: sourceMessageSeq,
		ActorID:          opts.ActorID,
		Reason:           opts.Reason,
		CrossScope:       opts.CrossScope,
		CreatedAt:        now,
	}, existing.Content, item.Content)
	if err != nil {
		return "", sdk.CognitiveMutationResult{}, err
	}
	if err := tx.Commit(); err != nil {
		return "", sdk.CognitiveMutationResult{}, fmt.Errorf("commit audited memory save: %w", err)
	}
	result.TargetID = currentID
	result.AfterStatus = currentStatus
	result.SupersedesID = currentSupersedes
	result.AuditID = auditID
	result.Applied = affected > 0
	return currentID, result, nil
}

// SetLearningStatusAudited 是 learning_review 的审计路径。archive/pin/approve 兼容旧确认流程；
// 显式删除/替换状态在非 dry-run 时仍要求 confirm=true。
func (s *Store) SetLearningStatusAudited(id, status string, opts sdk.CognitiveAuditOptions) (sdk.CognitiveMutationResult, error) {
	id = strings.TrimSpace(id)
	if id == "" {
		return sdk.CognitiveMutationResult{}, fmt.Errorf("learning item id is required")
	}
	status, err := normalizeLearningStatus(status)
	if err != nil {
		return sdk.CognitiveMutationResult{}, err
	}
	if (status == LearningStatusDeleted || status == LearningStatusSuperseded) && !opts.DryRun && !opts.Confirm {
		return sdk.CognitiveMutationResult{}, fmt.Errorf("explicit confirm=true is required for destructive learning status %q", status)
	}
	if opts.CrossScope && !opts.ActorIsAdmin {
		return sdk.CognitiveMutationResult{}, fmt.Errorf("cross-scope cognitive writes require an administrator")
	}
	if opts.SourceMessageSeq < 0 {
		return sdk.CognitiveMutationResult{}, fmt.Errorf("learning source_message_seq must not be negative")
	}
	requestScope := strings.TrimSpace(opts.Scope)
	if requestScope == "" {
		return sdk.CognitiveMutationResult{}, fmt.Errorf("scope is required for audited learning status updates")
	}
	if err := validateMemoryScope(requestScope); err != nil {
		return sdk.CognitiveMutationResult{}, err
	}

	tx, err := s.db.Begin()
	if err != nil {
		return sdk.CognitiveMutationResult{}, fmt.Errorf("begin audited learning status update: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	var current LearningItemRecord
	err = scanLearningItemRow(tx.QueryRow(`SELECT `+learningItemColumns+` FROM learning_items WHERE id = ?`, id), &current)
	if errors.Is(err, sql.ErrNoRows) {
		return sdk.CognitiveMutationResult{}, fmt.Errorf("learning item %q not found", id)
	}
	if err != nil {
		return sdk.CognitiveMutationResult{}, fmt.Errorf("load learning item for audited review: %w", err)
	}
	cross, crossErr := governanceCrossScope(requestScope, current.Scope, opts.CrossScope, opts.ActorIsAdmin)
	if crossErr != nil {
		return sdk.CognitiveMutationResult{}, crossErr
	}
	protected := current.Frozen || current.Status == LearningStatusSuperseded || current.Status == LearningStatusDeleted
	restoring := (current.Status == LearningStatusSuperseded || current.Status == LearningStatusDeleted) &&
		(status == LearningStatusCandidate || status == LearningStatusActive || status == LearningStatusPinned)
	if protected {
		if !restoring {
			return sdk.CognitiveMutationResult{}, fmt.Errorf("learning item %q is protected from ordinary status updates", current.ID)
		}
		if !opts.ActorIsAdmin {
			return sdk.CognitiveMutationResult{}, fmt.Errorf("restoring a protected learning item requires an administrator")
		}
		if !opts.DryRun && !opts.Confirm {
			return sdk.CognitiveMutationResult{}, fmt.Errorf("explicit confirm=true is required to restore protected learning item %q", current.ID)
		}
		activeID, chainErr := findActiveLearningChainConflictTx(tx, current.Scope, current.ID)
		if chainErr != nil {
			return sdk.CognitiveMutationResult{}, chainErr
		}
		if activeID != "" {
			return sdk.CognitiveMutationResult{}, fmt.Errorf("learning item %q belongs to a supersede chain with active item %q; deactivate the other chain item before restore", current.ID, activeID)
		}
	} else if status == LearningStatusCandidate || status == LearningStatusActive || status == LearningStatusPinned {
		activeID, chainErr := findActiveLearningChainConflictTx(tx, current.Scope, current.ID)
		if chainErr != nil {
			return sdk.CognitiveMutationResult{}, chainErr
		}
		if activeID != "" {
			return sdk.CognitiveMutationResult{}, fmt.Errorf("learning item %q belongs to a supersede chain with active item %q; deactivate the other chain item before status update", current.ID, activeID)
		}
	}
	result := sdk.CognitiveMutationResult{
		Domain:       "learning",
		Action:       "review",
		Scope:        current.Scope,
		TargetID:     current.ID,
		SupersedesID: current.SupersedesID,
		BeforeStatus: current.Status,
		AfterStatus:  status,
		CrossScope:   cross,
		DryRun:       opts.DryRun,
	}
	if opts.DryRun {
		return result, nil
	}

	now := time.Now().UTC()
	var res sql.Result
	if restoring {
		res, err = tx.Exec(`
			UPDATE learning_items SET status = ?, updated_at = ?
			WHERE id = ? AND status = ?
		`, status, dbTimeValue(now), current.ID, current.Status)
	} else {
		res, err = tx.Exec(`
			UPDATE learning_items SET status = ?, updated_at = ?
			WHERE id = ? AND status = ? AND frozen = 0 AND status NOT IN ('superseded', 'deleted')
		`, status, dbTimeValue(now), current.ID, current.Status)
	}
	if err != nil {
		return sdk.CognitiveMutationResult{}, fmt.Errorf("apply audited learning status: %w", err)
	}
	if affected, err := res.RowsAffected(); err != nil || affected != 1 {
		if err != nil {
			return sdk.CognitiveMutationResult{}, fmt.Errorf("check audited learning status rows: %w", err)
		}
		return sdk.CognitiveMutationResult{}, fmt.Errorf("learning item %q changed concurrently; status not applied", current.ID)
	}
	action := strings.TrimSpace(opts.Action)
	if action == "" {
		action = "review"
	}
	result.Action = action
	sourceEventID := strings.TrimSpace(opts.SourceEventID)
	sourceMessageSeq := opts.SourceMessageSeq
	if sourceEventID == "" {
		sourceEventID = current.SourceEventID
		if sourceMessageSeq == 0 {
			sourceMessageSeq = current.SourceMessageSeq
		}
	}
	auditID, err := insertCognitiveAuditTx(tx, cognitiveAuditInsert{
		Domain:           "learning",
		Action:           action,
		Scope:            current.Scope,
		TargetID:         current.ID,
		SupersedesID:     current.SupersedesID,
		BeforeStatus:     current.Status,
		AfterStatus:      status,
		SourceEventID:    sourceEventID,
		SourceMessageSeq: sourceMessageSeq,
		ActorID:          opts.ActorID,
		Reason:           opts.Reason,
		CrossScope:       cross,
		CreatedAt:        now,
	}, current.Content)
	if err != nil {
		return sdk.CognitiveMutationResult{}, err
	}
	if err := tx.Commit(); err != nil {
		return sdk.CognitiveMutationResult{}, fmt.Errorf("commit audited learning status: %w", err)
	}
	result.Applied = true
	result.AuditID = auditID
	return result, nil
}

func validateCognitiveAuditOptions(scope string, opts sdk.CognitiveAuditOptions) error {
	if opts.CrossScope && !opts.ActorIsAdmin {
		return fmt.Errorf("cross-scope cognitive writes require an administrator")
	}
	if opts.SourceMessageSeq < 0 {
		return fmt.Errorf("cognitive source_message_seq must not be negative")
	}
	scope = strings.TrimSpace(scope)
	if scope == "" {
		return fmt.Errorf("scope is required")
	}
	return validateMemoryScope(scope)
}

func boolInt(v bool) int {
	if v {
		return 1
	}
	return 0
}
