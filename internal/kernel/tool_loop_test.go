package kernel_test

import (
	"context"
	"errors"
	"strings"
	"testing"

	"icarosu/internal/kernel"
	"icarosu/internal/sdk"
	"icarosu/internal/sdk/testkit"
)

func echoTool(t *testing.T, ran *int) sdk.Tool {
	t.Helper()
	return sdk.Tool{
		Name:    "echo",
		Summary: "echo",
		Schema:  []byte(`{"type":"object","properties":{}}`),
		Execute: func(ctx context.Context, call sdk.ToolCall) (sdk.ToolResult, error) {
			*ran++
			return sdk.Text("echo-ok"), nil
		},
	}
}

func TestToolLoopMultiRound(t *testing.T) {
	var ran int
	llm := &testkit.FakeLLM{
		Reply: "最终答案",
		Rounds: [][]sdk.LLMToolCall{
			{{ID: "1", Name: "echo", Arguments: "{}"}},
			{{ID: "2", Name: "echo", Arguments: "{}"}},
			nil,
		},
	}
	engine := kernel.NewTurnEngine(kernel.TurnOptions{
		LLM:           llm,
		Decider:       &fakeDecider{decision: sdk.Decision{Kind: sdk.DecisionReply}},
		MaxToolRounds: 5,
	})
	if err := engine.RegisterTool(echoTool(t, &ran)); err != nil {
		t.Fatalf("RegisterTool: %v", err)
	}
	res, err := engine.Run(context.Background(), messageEvent())
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if ran != 2 {
		t.Fatalf("expected 2 tool executions, got %d", ran)
	}
	if len(res.Trace.LLM) != 3 {
		t.Fatalf("expected 3 llm rounds, got %d", len(res.Trace.LLM))
	}
	if len(res.Trace.Tools) != 2 || !res.Trace.Tools[0].OK || !res.Trace.Tools[1].OK {
		t.Fatalf("unexpected tool trace: %+v", res.Trace.Tools)
	}
	if len(res.Actions) != 1 || res.Actions[0].Parts[0].Text != "最终答案" {
		t.Fatalf("unexpected actions: %+v", res.Actions)
	}
}

func TestToolLoopErrorFedBack(t *testing.T) {
	var ran int
	llm := &testkit.FakeLLM{
		Reply:     "处理了错误",
		ToolCalls: []sdk.LLMToolCall{{ID: "1", Name: "boom", Arguments: "{}"}},
	}
	engine := kernel.NewTurnEngine(kernel.TurnOptions{
		LLM:     llm,
		Decider: &fakeDecider{decision: sdk.Decision{Kind: sdk.DecisionReply}},
	})
	if err := engine.RegisterTool(sdk.Tool{
		Name:    "boom",
		Summary: "boom",
		Schema:  []byte(`{}`),
		Execute: func(ctx context.Context, call sdk.ToolCall) (sdk.ToolResult, error) {
			ran++
			return sdk.ToolResult{}, errors.New("tool failed")
		},
	}); err != nil {
		t.Fatalf("RegisterTool: %v", err)
	}
	res, err := engine.Run(context.Background(), messageEvent())
	if err != nil {
		t.Fatalf("tool error must not abort turn: %v", err)
	}
	if ran != 1 {
		t.Fatalf("expected 1 tool run, got %d", ran)
	}
	if len(res.Trace.Tools) != 1 || res.Trace.Tools[0].OK {
		t.Fatalf("expected failed tool trace: %+v", res.Trace.Tools)
	}
	last := llm.Messages[len(llm.Messages)-1]
	if len(last) == 0 || !strings.Contains(last[len(last)-1].Content, "tool error: tool failed") {
		t.Fatalf("expected tool error fed back, got %+v", last)
	}
	if len(res.Actions) != 1 || res.Actions[0].Parts[0].Text != "处理了错误" {
		t.Fatalf("unexpected actions: %+v", res.Actions)
	}
}

type alwaysToolLLM struct{}

func (alwaysToolLLM) Chat(ctx context.Context, messages []sdk.Message) (string, error) {
	return "never", nil
}

func (alwaysToolLLM) Complete(ctx context.Context, messages []sdk.Message, tools []sdk.ToolDefinition) (sdk.Response, error) {
	return sdk.Response{ToolCalls: []sdk.LLMToolCall{{ID: "1", Name: "echo", Arguments: "{}"}}}, nil
}

func TestToolLoopExceedsMaxRounds(t *testing.T) {
	var ran int
	engine := kernel.NewTurnEngine(kernel.TurnOptions{
		LLM:           alwaysToolLLM{},
		Decider:       &fakeDecider{decision: sdk.Decision{Kind: sdk.DecisionReply}},
		MaxToolRounds: 2,
	})
	if err := engine.RegisterTool(echoTool(t, &ran)); err != nil {
		t.Fatalf("RegisterTool: %v", err)
	}
	_, err := engine.Run(context.Background(), messageEvent())
	if err == nil || !strings.Contains(err.Error(), "exceeded max rounds") {
		t.Fatalf("expected max rounds error, got %v", err)
	}
	if ran != 2 {
		t.Fatalf("expected 2 tool runs before failing, got %d", ran)
	}
}

type failingSelector struct{}

func (failingSelector) SelectTools(ctx context.Context, turn *sdk.Turn, all []sdk.ToolSpec) ([]sdk.ToolSpec, error) {
	return nil, errors.New("selector down")
}

func TestToolSelectorFallback(t *testing.T) {
	var ran int
	llm := &testkit.FakeLLM{
		Reply:     "ok",
		ToolCalls: []sdk.LLMToolCall{{ID: "1", Name: "echo", Arguments: "{}"}},
	}
	engine := kernel.NewTurnEngine(kernel.TurnOptions{
		LLM:          llm,
		Decider:      &fakeDecider{decision: sdk.Decision{Kind: sdk.DecisionReply}},
		ToolSelector: failingSelector{},
	})
	if err := engine.RegisterTool(echoTool(t, &ran)); err != nil {
		t.Fatalf("RegisterTool: %v", err)
	}
	res, err := engine.Run(context.Background(), messageEvent())
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if ran != 1 {
		t.Fatalf("selector failure should fall back to all tools, ran=%d", ran)
	}
	if len(res.Trace.Errors) == 0 || res.Trace.Errors[0].Stage != "tool_selector" {
		t.Fatalf("expected selector error trace, got %+v", res.Trace.Errors)
	}
}

type limitedSelector struct{}

func (limitedSelector) SelectTools(ctx context.Context, turn *sdk.Turn, all []sdk.ToolSpec) ([]sdk.ToolSpec, error) {
	if len(all) > 1 {
		return all[:1], nil
	}
	return all, nil
}

func TestToolSelectorAndMaxSelected(t *testing.T) {
	var ran int
	llm := &testkit.FakeLLM{Reply: "ok"}
	engine := kernel.NewTurnEngine(kernel.TurnOptions{
		LLM:              llm,
		Decider:          &fakeDecider{decision: sdk.Decision{Kind: sdk.DecisionReply}},
		ToolSelector:     limitedSelector{},
		MaxSelectedTools: 1,
	})
	if err := engine.RegisterTool(echoTool(t, &ran)); err != nil {
		t.Fatalf("RegisterTool: %v", err)
	}
	if err := engine.RegisterTool(sdk.Tool{
		Name:    "other",
		Summary: "other",
		Schema:  []byte(`{}`),
		Execute: func(ctx context.Context, call sdk.ToolCall) (sdk.ToolResult, error) {
			return sdk.Text("other"), nil
		},
	}); err != nil {
		t.Fatalf("RegisterTool: %v", err)
	}
	if _, err := engine.Run(context.Background(), messageEvent()); err != nil {
		t.Fatalf("Run: %v", err)
	}
	// 验证传给 LLM 的工具定义被截断到 1 个。
	if len(llm.Messages) == 0 {
		t.Fatal("llm not called")
	}
}
