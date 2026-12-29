package store

import (
	"database/sql"
	"errors"
	"fmt"
	"time"
)

// EmotionStateRecord 是持久化的会话 PAD 情绪状态。
type EmotionStateRecord struct {
	ConversationID string
	Valence        float64
	Arousal        float64
	Dominance      float64
	Intensity      float64
	Label          string
	UpdatedAt      time.Time
}

// LoadEmotionState 读取会话情绪；不存在时返回零值且 err 为 nil。
func (s *Store) LoadEmotionState(conversationID string) (EmotionStateRecord, error) {
	var r EmotionStateRecord
	err := s.db.QueryRow(`
		SELECT conversation_id, valence, arousal, dominance, intensity, label, updated_at
		FROM emotion_states WHERE conversation_id = ?
	`, conversationID).Scan(&r.ConversationID, &r.Valence, &r.Arousal, &r.Dominance, &r.Intensity, &r.Label, &r.UpdatedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return EmotionStateRecord{}, nil
	}
	if err != nil {
		return EmotionStateRecord{}, fmt.Errorf("load emotion state: %w", err)
	}
	return r, nil
}

// SaveEmotionState 保存会话情绪状态。
func (s *Store) SaveEmotionState(state EmotionStateRecord) error {
	if state.ConversationID == "" {
		return fmt.Errorf("conversation_id is required")
	}
	if state.UpdatedAt.IsZero() {
		state.UpdatedAt = time.Now()
	}
	_, err := s.db.Exec(`
		INSERT INTO emotion_states (conversation_id, valence, arousal, dominance, intensity, label, updated_at)
		VALUES (?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(conversation_id) DO UPDATE SET
			valence = excluded.valence,
			arousal = excluded.arousal,
			dominance = excluded.dominance,
			intensity = excluded.intensity,
			label = excluded.label,
			updated_at = excluded.updated_at
	`, state.ConversationID, state.Valence, state.Arousal, state.Dominance, state.Intensity, state.Label, state.UpdatedAt)
	if err != nil {
		return fmt.Errorf("save emotion state: %w", err)
	}
	return nil
}
