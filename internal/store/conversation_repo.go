package store

import (
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"
)

// ConversationMessageRecord 是会话原始消息归档的一条记录。
type ConversationMessageRecord struct {
	Seq            int64
	ConversationID string
	EventID        string
	ActorID        string
	ActorName      string
	Role           string
	Content        string
	CreatedAt      time.Time
}

// ConversationStateRecord 保存滚动摘要及其已覆盖的消息序号水位。
type ConversationStateRecord struct {
	ConversationID string
	Kind           string
	Summary        string
	SummaryUpTo    uint64
	UpdatedAt      time.Time
}

// AppendConversationMessage 追加一条原始消息。相同 event_id + role 重放时返回既有序号，
// 不产生重复归档。
func (s *Store) AppendConversationMessage(msg ConversationMessageRecord) (int64, error) {
	if msg.ConversationID == "" {
		return 0, fmt.Errorf("conversation_id is required")
	}
	if msg.Role == "" {
		msg.Role = "user"
	}
	if msg.CreatedAt.IsZero() {
		msg.CreatedAt = time.Now()
	}
	var eventID any
	if msg.EventID != "" {
		eventID = msg.EventID
	}
	res, err := s.db.Exec(`
		INSERT OR IGNORE INTO conversation_messages
			(conversation_id, event_id, actor_id, actor_name, role, content, created_at)
		VALUES (?, ?, ?, ?, ?, ?, ?)
	`, msg.ConversationID, eventID, msg.ActorID, msg.ActorName, msg.Role, msg.Content, msg.CreatedAt)
	if err != nil {
		return 0, fmt.Errorf("append conversation message: %w", err)
	}
	if affected, err := res.RowsAffected(); err == nil && affected > 0 {
		if seq, err := res.LastInsertId(); err == nil {
			return seq, nil
		}
	}
	if msg.EventID == "" {
		var seq int64
		if err := s.db.QueryRow(`SELECT MAX(seq) FROM conversation_messages WHERE conversation_id = ?`, msg.ConversationID).Scan(&seq); err != nil {
			return 0, fmt.Errorf("load conversation message seq: %w", err)
		}
		return seq, nil
	}
	var seq int64
	if err := s.db.QueryRow(`
		SELECT seq FROM conversation_messages
		WHERE conversation_id = ? AND event_id = ? AND role = ?
	`, msg.ConversationID, msg.EventID, msg.Role).Scan(&seq); err != nil {
		return 0, fmt.Errorf("load existing conversation message: %w", err)
	}
	return seq, nil
}

// ListConversationMessagesAfter 按 seq 升序列出水位之后的原始消息。
func (s *Store) ListConversationMessagesAfter(conversationID string, afterSeq uint64, limit int) ([]ConversationMessageRecord, error) {
	if limit <= 0 {
		limit = 200
	}
	rows, err := s.db.Query(`
		SELECT seq, conversation_id, COALESCE(event_id, ''), actor_id, actor_name, role, content, created_at
		FROM conversation_messages
		WHERE conversation_id = ? AND seq > ?
		ORDER BY seq ASC LIMIT ?
	`, conversationID, afterSeq, limit)
	if err != nil {
		return nil, fmt.Errorf("list conversation messages after: %w", err)
	}
	defer rows.Close()
	return scanConversationMessages(rows)
}

// ListRecentConversationMessages 返回最近 limit 条，但结果保持时间正序，便于直接构建工作区。
func (s *Store) ListRecentConversationMessages(conversationID string, limit int) ([]ConversationMessageRecord, error) {
	if limit <= 0 {
		limit = 20
	}
	rows, err := s.db.Query(`
		SELECT seq, conversation_id, COALESCE(event_id, ''), actor_id, actor_name, role, content, created_at
		FROM (
			SELECT seq, conversation_id, event_id, actor_id, actor_name, role, content, created_at
			FROM conversation_messages
			WHERE conversation_id = ?
			ORDER BY seq DESC LIMIT ?
		)
		ORDER BY seq ASC
	`, conversationID, limit)
	if err != nil {
		return nil, fmt.Errorf("list recent conversation messages: %w", err)
	}
	defer rows.Close()
	return scanConversationMessages(rows)
}

// ListConversationMessages 按时间正序导出会话的全部原始消息。
func (s *Store) ListConversationMessages(conversationID string) ([]ConversationMessageRecord, error) {
	rows, err := s.db.Query(`
		SELECT seq, conversation_id, COALESCE(event_id, ''), actor_id, actor_name, role, content, created_at
		FROM conversation_messages WHERE conversation_id = ? ORDER BY seq ASC
	`, conversationID)
	if err != nil {
		return nil, fmt.Errorf("list conversation messages: %w", err)
	}
	defer rows.Close()
	return scanConversationMessages(rows)
}

// DeleteConversationMessagesUpTo 删除指定水位及之前的原始消息，返回删除条数。
// 该操作只用于显式 retention/compaction；默认长期归档不会自动清理。
func (s *Store) DeleteConversationMessagesUpTo(conversationID string, uptoSeq uint64) (int64, error) {
	if conversationID == "" {
		return 0, fmt.Errorf("conversation_id is required")
	}
	res, err := s.db.Exec(`
		DELETE FROM conversation_messages
		WHERE conversation_id = ? AND seq <= ?
	`, conversationID, uptoSeq)
	if err != nil {
		return 0, fmt.Errorf("delete conversation messages up to seq: %w", err)
	}
	affected, err := res.RowsAffected()
	if err != nil {
		return 0, fmt.Errorf("count deleted conversation messages: %w", err)
	}
	return affected, nil
}

// FindConversationMessageSeq 按会话、事件和角色查找原始消息序号。找不到时返回 0，
// 用于显式记忆写入在不阻断保存的前提下补充可追溯证据。
func (s *Store) FindConversationMessageSeq(conversationID, eventID, role string) (int, error) {
	conversationID = strings.TrimSpace(conversationID)
	eventID = strings.TrimSpace(eventID)
	role = strings.TrimSpace(role)
	if role == "" {
		role = "user"
	}
	if conversationID == "" || eventID == "" {
		return 0, nil
	}
	var seq int64
	err := s.db.QueryRow(`
		SELECT seq FROM conversation_messages
		WHERE conversation_id = ? AND event_id = ? AND role = ?
	`, conversationID, eventID, role).Scan(&seq)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, nil
	}
	if err != nil {
		return 0, fmt.Errorf("find conversation message seq: %w", err)
	}
	if seq < 0 {
		return 0, nil
	}
	return int(seq), nil
}

func scanConversationMessages(rows *sql.Rows) ([]ConversationMessageRecord, error) {
	var out []ConversationMessageRecord
	for rows.Next() {
		var r ConversationMessageRecord
		if err := rows.Scan(&r.Seq, &r.ConversationID, &r.EventID, &r.ActorID, &r.ActorName, &r.Role, &r.Content, &r.CreatedAt); err != nil {
			return nil, fmt.Errorf("scan conversation message: %w", err)
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// GetConversationState 返回会话摘要状态；不存在时返回零值且 err 为 nil。
func (s *Store) GetConversationState(conversationID string) (ConversationStateRecord, error) {
	var r ConversationStateRecord
	err := s.db.QueryRow(`
		SELECT conversation_id, kind, summary, summary_upto, updated_at
		FROM conversation_states WHERE conversation_id = ?
	`, conversationID).Scan(&r.ConversationID, &r.Kind, &r.Summary, &r.SummaryUpTo, &r.UpdatedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return ConversationStateRecord{}, nil
	}
	if err != nil {
		return ConversationStateRecord{}, fmt.Errorf("get conversation state: %w", err)
	}
	return r, nil
}

// SaveConversationState 原子更新滚动摘要与水位。
func (s *Store) SaveConversationState(state ConversationStateRecord) error {
	if state.ConversationID == "" {
		return fmt.Errorf("conversation_id is required")
	}
	if state.UpdatedAt.IsZero() {
		state.UpdatedAt = time.Now()
	}
	_, err := s.db.Exec(`
		INSERT INTO conversation_states (conversation_id, kind, summary, summary_upto, updated_at)
		VALUES (?, ?, ?, ?, ?)
		ON CONFLICT(conversation_id) DO UPDATE SET
			kind = excluded.kind,
			summary = excluded.summary,
			summary_upto = excluded.summary_upto,
			updated_at = excluded.updated_at
	`, state.ConversationID, state.Kind, state.Summary, state.SummaryUpTo, state.UpdatedAt)
	if err != nil {
		return fmt.Errorf("save conversation state: %w", err)
	}
	return nil
}
