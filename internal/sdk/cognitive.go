package sdk

import (
	"context"
	"time"
)

// EmotionState 是会话情绪状态（PAD 模型，纯数据）。
type EmotionState struct {
	Valence   float64 // -1..1
	Arousal   float64 // 0..1
	Dominance float64 // -1..1
	Intensity float64 // 0..1
	Label     string
	UpdatedAt time.Time
}

// LearningItem 是一条学习条目（技能/表达/黑话/事实等，纯数据）。
type LearningItem struct {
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

// MemoryItem 是短期工作区可以引用的一条长期记忆摘要（纯数据）。
type MemoryItem struct {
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

// MessageSummary 是工作集中的一条消息。Seq 为长期归档中的单调序号。
type MessageSummary struct {
	Seq       uint64
	EventID   EventID
	ActorID   ActorID
	Actor     string
	Role      string // user / assistant / system
	Text      string
	CreatedAt time.Time
}

// ToolHotness 是近期工具使用统计，供统一工具选择排序。
type ToolHotness struct {
	Tool         string
	UseCount     int
	SuccessCount int
	FailureCount int
	LastUsedAt   time.Time
	Weight       float64
}

// WorkingSet 是短期工作区快照。它是可重建的投影，不是长期记忆真相。
type WorkingSet struct {
	ConversationID ConversationID
	Recent         []MessageSummary
	Summary        string
	SummaryUpTo    uint64
	Scene          string
	HotTools       []ToolHotness
	HotMemories    []MemoryItem
	Emotion        EmotionState
	UpdatedAt      time.Time
}

// WorkingSetProvider 在回合开始时提供工作区快照（单例）。
type WorkingSetProvider interface {
	WorkingSet(ctx context.Context, convID ConversationID) (WorkingSet, error)
}

// EmotionProvider 在回合开始时提供会话情绪快照（单例）。
type EmotionProvider interface {
	Emotion(ctx context.Context, convID ConversationID) (EmotionState, error)
}

// LearningProvider 在回合开始时提供当前会话激活的学习条目（单例）。
type LearningProvider interface {
	Learning(ctx context.Context, convID ConversationID) ([]LearningItem, error)
}

// CognitiveView 是管理/调试界面读取认知状态的可选只读接口。
// 与 AdminView 分开，避免迫使现有只读视图实现额外方法。
type CognitiveView interface {
	WorkingSet(ctx context.Context, convID ConversationID) (WorkingSet, error)
	Emotion(ctx context.Context, convID ConversationID) (EmotionState, error)
	Learning(ctx context.Context, scope, status string, limit int) ([]LearningItem, error)
}

// MemoryRecallView 是管理/调试用的只读长期记忆检索接口。它与回合内的 memory_recall
// 工具分开：后者仍强制当前会话/global 作用域，管理查询可为空 scope 以跨会话排查。
type MemoryRecallView interface {
	RecallMemories(ctx context.Context, scope, query, kind string, limit int) ([]MemoryItem, error)
}
