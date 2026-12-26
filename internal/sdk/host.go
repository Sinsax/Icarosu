package sdk

import (
	"context"
	"encoding/json"
	"time"
)

// LLMToolCall 是模型返回的工具调用请求。
type LLMToolCall struct {
	ID        string
	Name      string
	Arguments string
}

// Message 是平台中立的 LLM 对话消息。
type Message struct {
	Role       string
	Content    string
	ToolCallID string
	ToolCalls  []LLMToolCall
}

// ToolDefinition 是 LLM function-calling 定义。
type ToolDefinition struct {
	Name        string
	Description string
	Parameters  json.RawMessage
}

// Response 是一次 LLM 单轮调用的完整结果。
type Response struct {
	Content   string
	Reasoning string
	ToolCalls []LLMToolCall
}

// LLM 是模型能力契约。工具调用循环由内核负责，模型实现只做单轮调用。
type LLM interface {
	Chat(ctx context.Context, messages []Message) (string, error)
	Complete(ctx context.Context, messages []Message, tools []ToolDefinition) (Response, error)
}

// ActionSink 是动作出口。
type ActionSink interface {
	Send(ctx context.Context, a Action) error
}

// Clock 是可注入时钟。
type Clock interface {
	Now() time.Time
}
