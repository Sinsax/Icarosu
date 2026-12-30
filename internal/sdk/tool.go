package sdk

import (
	"context"
	"encoding/json"
	"fmt"
	"time"
)

// ToolSpec 是运行期工具的只读描述，用于工具选择与 Trace。
type ToolSpec struct {
	Name      string
	Summary   string
	Schema    json.RawMessage
	Manual    string
	AdminOnly bool
	Tags      []string
	Timeout   time.Duration
}

// Tool 是运行期可执行工具。
type Tool struct {
	Name      string
	Summary   string
	Schema    json.RawMessage
	Manual    string
	AdminOnly bool
	Tags      []string
	Timeout   time.Duration
	Execute   func(ctx context.Context, call ToolCall) (ToolResult, error)
}

// Spec 返回工具描述。
func (t Tool) Spec() ToolSpec {
	return ToolSpec{
		Name:      t.Name,
		Summary:   t.Summary,
		Schema:    t.Schema,
		Manual:    t.Manual,
		AdminOnly: t.AdminOnly,
		Tags:      append([]string(nil), t.Tags...),
		Timeout:   t.Timeout,
	}
}

// ToolSelector 是可选接口：按回合选择可用工具（单例）。
type ToolSelector interface {
	SelectTools(ctx context.Context, turn *Turn, all []ToolSpec) ([]ToolSpec, error)
}

// ToolSelectionReasoner 是 ToolSelector 的可选扩展：为每个工具提供可调试的
// 排序依据。内核把它写入 Trace.ToolSelection.RankingReasons，不改变通用
// Reasons 中 critical/cap/fallback/not_selected 等执行语义。
type ToolSelectionReasoner interface {
	ToolSelectionReasons(ctx context.Context, turn *Turn, all []ToolSpec) map[string]string
}

// ToolInvoker 是工具清单与执行的统一入口，供主回合与后台 Agent 复用。
type ToolInvoker interface {
	ListTools() []ToolSpec
	Invoke(ctx context.Context, call ToolCall) (ToolResult, error)
}

// ToolCall 是一次工具调用。
type ToolCall struct {
	ID           ToolCallID
	Name         string
	Arguments    json.RawMessage
	Conversation Conversation
	Actor        Actor
	TurnID       TurnID
	EventID      EventID // 触发本回合的原始事件；后台/旧插件调用可保持零值
}

// ToolResult 是工具执行结果。
type ToolResult struct {
	Text  string
	Parts []Part
	Meta  map[string]string
}

// Text 构造纯文本工具结果。
func Text(s string) ToolResult { return ToolResult{Text: s} }

// ResultText 把工具结果变成给 LLM 的文本。
func ResultText(res ToolResult) string {
	if res.Text != "" {
		return res.Text
	}
	if len(res.Parts) > 0 {
		var kinds string
		for i, p := range res.Parts {
			if i > 0 {
				kinds += ","
			}
			kinds += string(p.Type)
		}
		return "tool returned parts: " + kinds
	}
	return "ok"
}

// ValidateToolName 检查 LLM function name 兼容性。
func ValidateToolName(name string) error {
	if name == "" {
		return fmt.Errorf("tool name is empty")
	}
	for i, r := range name {
		if r >= 'a' && r <= 'z' || r >= '0' && r <= '9' || r == '_' {
			continue
		}
		return fmt.Errorf("tool name %q has invalid character %q at %d", name, r, i)
	}
	if name[0] >= '0' && name[0] <= '9' {
		return fmt.Errorf("tool name %q must not start with a digit", name)
	}
	return nil
}
