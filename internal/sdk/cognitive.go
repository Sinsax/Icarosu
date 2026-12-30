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

// LearningItem 是一条学习条目（技能/表达/黑话，纯数据）。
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

	// Phase 9 治理与证据元数据。字段为兼容扩展，旧数据缺省时保持零值。
	Frozen           bool
	SupersedesID     string
	SourceEventID    string
	SourceMessageSeq int
	WriteSource      string
	ObservedAt       time.Time
	UpdatedAt        time.Time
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

	// Phase 8 可追溯与检索元数据。字段为兼容扩展，旧数据缺省时保持零值。
	Status           string
	SourceEventID    string
	SourceMessageSeq int
	WriteSource      string
	ObservedAt       time.Time
	UpdatedAt        time.Time
	Score            float64
	Snippet          string
	Frozen           bool
	SupersedesID     string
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

// SummaryHealth 是上下文压缩与摘要协议的可观测快照。字段均为可选观测信息，
// 不参与策略判定；旧持久化数据没有这些字段时保持零值。
type SummaryHealth struct {
	SchemaVersion        int
	SummaryUpTo          uint64
	LastAttemptAt        time.Time
	LastCompressedAt     time.Time
	LastFailureAt        time.Time
	LastFailureCode      string
	LastFailureReason    string
	Attempts             int64
	Successes            int64
	Failures             int64
	ConsecutiveFailures  int
	LastInputTokens      int
	LastOutputTokens     int
	LastCompressionRatio float64
	LastDurationMS       int64
	PendingMessages      int
	PendingTokens        int
	Inflight             bool
	RetryPending         bool
	NextRetryAt          time.Time
}

// WorkingSet 是短期工作区快照。它是可重建的投影，不是长期记忆真相。
type WorkingSet struct {
	ConversationID ConversationID
	Recent         []MessageSummary
	Summary        string
	SummaryUpTo    uint64
	SummaryHealth  *SummaryHealth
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

// MemoryRecallFilter 是管理/调试长期记忆检索的结构化过滤条件。时间字段使用零值表示不限。
type MemoryRecallFilter struct {
	Scope  string
	Query  string
	Kind   string
	Status string
	Since  time.Time
	Until  time.Time
	Limit  int
}

// MemoryRecallView 是管理/调试用的只读长期记忆检索接口。它与回合内的 memory_recall
// 工具分开：后者仍强制当前会话/global 作用域，管理查询可为空 scope 以跨会话排查。
type MemoryRecallView interface {
	RecallMemories(ctx context.Context, scope, query, kind string, limit int) ([]MemoryItem, error)
}

// MemoryRecallFilterView 是 MemoryRecallView 的兼容扩展：支持状态与观察时间范围过滤。
// 旧的只读视图仍可只实现 MemoryRecallView；Admin 工具会在高级过滤参数出现时要求本接口。
type MemoryRecallFilterView interface {
	RecallMemoriesFiltered(ctx context.Context, filter MemoryRecallFilter) ([]MemoryItem, error)
}

// MemoryGovernanceRequest 是一次显式长期记忆纠偏请求。纠偏会创建新条目，
// 并把旧条目标记为 superseded，而不是物理覆盖或删除旧证据。
type MemoryGovernanceRequest struct {
	Scope            string
	TargetID         string
	Content          string
	Kind             string
	Tags             []string
	Source           string
	Confidence       float64
	Strength         float64
	Frozen           bool
	Reason           string
	ActorID          string
	ActorIsAdmin     bool
	SourceEventID    string
	SourceMessageSeq int
	CrossScope       bool
	DryRun           bool
	Confirm          bool
}

// MemoryTargetRequest 是对既有长期记忆执行软删除或恢复的治理请求。
type MemoryTargetRequest struct {
	Scope        string
	TargetID     string
	Reason       string
	ActorID      string
	ActorIsAdmin bool
	CrossScope   bool
	DryRun       bool
	Confirm      bool
}

// LearningCorrectionRequest 是一次显式学习条目纠偏请求。省略的字段会继承旧条目，
// 新条目引用 supersedes 旧条目，旧条目转为 superseded。
type LearningCorrectionRequest struct {
	Scope            string
	TargetID         string
	Kind             string
	Title            string
	Content          string
	Trigger          string
	ToolHints        []string
	Tags             []string
	Confidence       float64
	Status           string
	Frozen           bool
	Reason           string
	ActorID          string
	ActorIsAdmin     bool
	SourceEventID    string
	SourceMessageSeq int
	CrossScope       bool
	DryRun           bool
	Confirm          bool
}

// CognitiveMutationResult 是认知治理操作的可序列化结果。DryRun=true 时不落库。
type CognitiveMutationResult struct {
	Domain       string
	Action       string
	Scope        string
	TargetID     string
	RelatedID    string
	SupersedesID string
	BeforeStatus string
	AfterStatus  string
	CrossScope   bool
	DryRun       bool
	Applied      bool
	AuditID      int64
}

// CognitiveAuditOptions 描述普通但可审计的学习写入（teach/review/automatic extract）。
type CognitiveAuditOptions struct {
	Action           string
	Scope            string
	ActorID          string
	ActorIsAdmin     bool
	Reason           string
	CrossScope       bool
	SourceEventID    string
	SourceMessageSeq int
	DryRun           bool
	Confirm          bool
}

// CognitiveAudit 是脱敏后的认知写入审计视图。ActorRef 是操作者标识的不可逆短摘要，
// Reason 已截断并过滤凭证；本结构不包含条目正文。
type CognitiveAudit struct {
	ID               int64
	Domain           string
	Action           string
	Scope            string
	TargetID         string
	RelatedID        string
	SupersedesID     string
	BeforeStatus     string
	AfterStatus      string
	SourceEventID    string
	SourceMessageSeq int
	ActorRef         string
	Reason           string
	CrossScope       bool
	CreatedAt        time.Time
}

// CognitiveAuditFilter 是只读审计查询条件。零值表示不限制。
type CognitiveAuditFilter struct {
	Domain     string
	Scope      string
	TargetID   string
	CrossScope *bool
	Limit      int
}

// MemoryGovernance 是管理/调试层执行长期记忆纠偏、软删除与恢复的可选接口。
type MemoryGovernance interface {
	CorrectMemory(ctx context.Context, req MemoryGovernanceRequest) (CognitiveMutationResult, error)
	ForgetMemory(ctx context.Context, req MemoryTargetRequest) (CognitiveMutationResult, error)
	RestoreMemory(ctx context.Context, req MemoryTargetRequest) (CognitiveMutationResult, error)
}

// LearningGovernance 是管理/调试层执行学习条目纠偏的可选接口。
type LearningGovernance interface {
	CorrectLearning(ctx context.Context, req LearningCorrectionRequest) (CognitiveMutationResult, error)
}

// CognitiveAuditView 是只读审计查询接口。
type CognitiveAuditView interface {
	ListCognitiveAudits(ctx context.Context, filter CognitiveAuditFilter) ([]CognitiveAudit, error)
}
