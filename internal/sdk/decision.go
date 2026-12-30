package sdk

import "time"

// DecisionKind 是回合决策类型。
type DecisionKind string

const (
	DecisionReply   DecisionKind = "reply"
	DecisionSilent  DecisionKind = "silent"
	DecisionObserve DecisionKind = "observe"
	DecisionDefer   DecisionKind = "defer"
)

// Decision 是 Decider 对一条事件的决策。
type Decision struct {
	Kind       DecisionKind `json:"kind"`
	Reason     string       `json:"reason,omitempty"`
	Confidence float64      `json:"confidence,omitempty"`
	Defer      *Deferral    `json:"defer,omitempty"`
	// CancelDeferrals 声明本回合应撤销的延迟重投键。典型用途是硬触发回复
	// 到达后，撤销同一会话中尚未触发的软触发延迟事件，避免旧事件在之后
	// 再次插话或阻塞新的决策路径。
	CancelDeferrals []string `json:"cancel_deferrals,omitempty"`
}

// Deferral 描述“稍后再看”的约束。
type Deferral struct {
	After       time.Duration `json:"after"`
	Reason      string        `json:"reason,omitempty"`
	CancelKey   string        `json:"cancel_key,omitempty"`
	MaxAttempts int           `json:"max_attempts,omitempty"`
}

// TurnResult 是一个回合的结果。
type TurnResult struct {
	TurnID   TurnID
	Decision Decision
	Actions  []Action
	Trace    *Trace
	Err      error
}
