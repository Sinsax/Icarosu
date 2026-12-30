package sdk

import "time"

// Trace 是一回合的可回放记录。
type Trace struct {
	TurnID         TurnID
	ParentTurnID   TurnID
	JobName        string
	EventID        EventID
	ConversationID ConversationID
	ActorID        ActorID
	Decision       Decision
	Blocks         []TraceBlock
	LLM            []TraceLLM
	Tools          []TraceTool
	Actions        []TraceAction
	LatencyMS      int64
	CostUSD        float64
	Errors         []TraceError
	StartedAt      time.Time

	// 认知调试信息。字段保持可选，旧数据/旧调用方可以留空。
	Tier                 string
	WorkingSummaryTokens int
	WorkingRecentTokens  int
	EmotionBefore        *EmotionState
	EmotionAfter         *EmotionState
	ToolSelection        *TraceToolSelection
	RecalledMemoryIDs    []string
	Summary              *SummaryHealth
	Attention            *TraceAttention
	MemoryRecall         *TraceMemoryRecall
}

// TraceAttention 记录一次注意力准入决策的完整可解释快照。字段均为观测值，
// 不包含聊天正文或完整用户标识；旧插件不填写时保持 nil。
type TraceAttention struct {
	PolicyVersion int
	Mode          string
	Signal        string

	Probability   float64
	RandomValue   float64
	RandomSampled bool

	CooldownRemainingMS int64
	ConsecutiveReplies  int
	ConsecutiveLimit    int
	WindowReplies       int
	WindowLimit         int
	WindowSeconds       int
	BudgetResult        string

	WouldDecision    DecisionKind
	WouldReason      string
	WouldAfterMS     int64
	WouldMaxAttempts int
	DeferAttempt     int
	AfterMS          int64
	MaxAttempts      int
	PolicyApplied    bool

	FinalDecision DecisionKind
	FinalReason   string
}

// TraceToolSelection 记录统一工具选择的保留/丢弃结果与原因。
type TraceToolSelection struct {
	Selector string
	Kept     []string
	Dropped  []string
	Reasons  map[string]string
	// RankingReasons 记录 selector 给出的排序依据（如 emotion/learning/hot）；
	// Reasons 仍保留 critical/cap/fallback/not_selected 等统一执行语义。
	RankingReasons map[string]string
	Limit          int
	Fallback       bool
}

type TraceBlock struct {
	Source    string
	Tokens    int
	Priority  int
	Omitted   bool
	Truncated bool
}

type TraceLLM struct {
	Round     int
	Tools     []string
	LatencyMS int64
	Tokens    int
	Error     string
}

type TraceTool struct {
	Name      string
	LatencyMS int64
	OK        bool
	Error     string
}

type TraceAction struct {
	Adapter string
	Parts   int
	OK      bool
	Error   string
}

type TraceError struct {
	Stage   string
	Code    string
	Message string
}

// TraceMemoryRecall 是一次 memory_recall 的结构化诊断快照。它不保存查询原文和
// 记忆正文，只保留查询摘要/过滤条件、召回状态以及候选的 ID、来源、分数与过滤原因。
type TraceMemoryRecall struct {
	QueryHash          string
	QueryRunes         int
	Kind               string
	Status             string
	Since              time.Time
	Until              time.Time
	Limit              int
	Degraded           bool
	DegradedReason     string
	ZeroResult         bool
	Error              string
	CandidateTruncated bool
	Candidates         []TraceMemoryCandidate
}

// TraceMemoryCandidate 描述一条被召回或硬过滤掉的记忆候选；不包含正文与片段。
type TraceMemoryCandidate struct {
	ID               string
	Kind             string
	Status           string
	Source           string
	SourceEventID    string
	SourceMessageSeq int
	WriteSource      string
	ObservedAt       time.Time
	Score            float64
	ScoreKind        string
	Selected         bool
	FilterReason     string
}
