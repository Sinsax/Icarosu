package sdk

import (
	"context"
	"time"
)

// Job 是一次通用后台任务描述。Runner 不关心任务做什么，只负责并发、取消、超时与关闭等待。
type Job struct {
	Name      string
	CancelKey string        // 同 key 新任务替换旧任务
	Deadline  time.Duration // 0 表示不额外设置超时
}

// Runner 是通用后台任务执行器：并发上限由内核实现决定，Stop 时取消并等待。
type Runner interface {
	Go(ctx context.Context, job Job, fn func(ctx context.Context) error) (cancel func())
}

// AgentRequest 是“子 Agent”这一种用途的任务描述：在后台用 LLM + 工具循环生成结果。
type AgentRequest struct {
	Name         string
	Conversation Conversation
	Actor        Actor
	ParentTurn   TurnID
	CancelKey    string
	Messages     []Message
	Tools        []string // 允许的工具名；nil = 全部
	MaxRounds    int
	Deadline     time.Duration
	// NextContext 可选：每轮工具调用前刷新动态上下文。
	NextContext func(ctx context.Context) ([]Message, error)
}

// AgentResult 是子 Agent 任务的执行结果。
type AgentResult struct {
	Text  string
	Trace Trace
	Err   error
}

// Agent 是建立在通用 Runner 之上的一种用途：后台运行 LLM + 工具循环。
type Agent interface {
	Go(ctx context.Context, req AgentRequest, done func(AgentResult)) (cancel func())
}

// Emitter 把事件重新投递进会话队列。
type Emitter interface {
	Emit(ctx context.Context, ev Event) error
	EmitAfter(ctx context.Context, delay time.Duration, ev Event) error
}

// KeyedEmitter 是 Emitter 的可选扩展：同一 CancelKey 的延迟事件互相替换，
// 并可由 Decider 通过 Decision.CancelDeferrals 显式撤销。只实现 Emitter 的
// 旧调用方保持原有行为。
type KeyedEmitter interface {
	Emitter
	EmitAfterKeyed(ctx context.Context, delay time.Duration, ev Event, cancelKey string) error
	CancelDeferred(cancelKey string)
}

// Responder 是可选接口：替代内核默认“LLM + 工具循环”的生成策略（单例）。
type Responder interface {
	ID() string
	Respond(ctx context.Context, turn *Turn) (string, error)
}
