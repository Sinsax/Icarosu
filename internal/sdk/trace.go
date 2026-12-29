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
