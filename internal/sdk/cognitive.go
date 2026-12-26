package sdk

import "time"

// EmotionState 是会话情绪状态（纯数据）。
type EmotionState struct {
	Valence   float64
	Arousal   float64
	Dominance float64
	Intensity float64
	Label     string
	UpdatedAt time.Time
}

// LearningItem 是一条学习条目（纯数据）。
type LearningItem struct {
	ID         string
	Scope      string
	Kind       string
	Title      string
	Content    string
	Trigger    string
	ToolHints  []string
	Tags       []string
	Confidence float64
	Status     string
}

// MessageSummary 是工作集中的消息摘要（纯数据）。
type MessageSummary struct {
	Actor string
	Text  string
}

// WorkingSet 是短期工作区快照（纯数据）。
type WorkingSet struct {
	ConversationID ConversationID
	Recent         []MessageSummary
	Summary        string
	SummaryUpTo    uint64
	Emotion        EmotionState
	UpdatedAt      time.Time
}
