package store

import (
	"fmt"
	"time"
)

// ToolUsageRecord 是一个会话范围内的工具使用统计。
type ToolUsageRecord struct {
	Scope        string
	Tool         string
	UseCount     int
	SuccessCount int
	FailureCount int
	LastUsedAt   time.Time
}

// RecordToolUsage 记录一次工具结果；失败也消耗一次调用，用于热工具衰减与排序。
func (s *Store) RecordToolUsage(scope, tool string, success bool, at time.Time) error {
	if scope == "" || tool == "" {
		return fmt.Errorf("scope and tool are required")
	}
	if at.IsZero() {
		at = time.Now()
	}
	successInc := 0
	failureInc := 0
	if success {
		successInc = 1
	} else {
		failureInc = 1
	}
	_, err := s.db.Exec(`
		INSERT INTO tool_usage (scope, tool, use_count, success_count, failure_count, last_used_at)
		VALUES (?, ?, 1, ?, ?, ?)
		ON CONFLICT(scope, tool) DO UPDATE SET
			use_count = tool_usage.use_count + 1,
			success_count = tool_usage.success_count + excluded.success_count,
			failure_count = tool_usage.failure_count + excluded.failure_count,
			last_used_at = excluded.last_used_at
	`, scope, tool, successInc, failureInc, at)
	if err != nil {
		return fmt.Errorf("record tool usage: %w", err)
	}
	return nil
}

// ListToolUsage 返回会话工具使用记录，最近使用的优先。
func (s *Store) ListToolUsage(scope string, limit int) ([]ToolUsageRecord, error) {
	if limit <= 0 {
		limit = 20
	}
	rows, err := s.db.Query(`
		SELECT scope, tool, use_count, success_count, failure_count, last_used_at
		FROM tool_usage WHERE scope = ?
		ORDER BY use_count DESC, last_used_at DESC, tool ASC LIMIT ?
	`, scope, limit)
	if err != nil {
		return nil, fmt.Errorf("list tool usage: %w", err)
	}
	defer rows.Close()
	var out []ToolUsageRecord
	for rows.Next() {
		var r ToolUsageRecord
		var lastUsed *time.Time
		if err := rows.Scan(&r.Scope, &r.Tool, &r.UseCount, &r.SuccessCount, &r.FailureCount, &lastUsed); err != nil {
			return nil, fmt.Errorf("scan tool usage: %w", err)
		}
		if lastUsed != nil {
			r.LastUsedAt = *lastUsed
		}
		out = append(out, r)
	}
	return out, rows.Err()
}
