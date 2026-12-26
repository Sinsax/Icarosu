package kernel_test

import (
	"context"
	"strings"
	"testing"

	"icarosu/internal/kernel"
	"icarosu/internal/sdk"
	"icarosu/internal/sdk/testkit"
)

type adminToolPlugin struct{}

func (adminToolPlugin) ID() string { return "tool.admin_only" }
func (adminToolPlugin) Tools() []sdk.Tool {
	return []sdk.Tool{{
		Name:      "admin_only",
		AdminOnly: true,
		Execute: func(ctx context.Context, call sdk.ToolCall) (sdk.ToolResult, error) {
			return sdk.Text("secret-ok"), nil
		},
	}}
}

func TestAdminOnlyToolGate(t *testing.T) {
	llm := &testkit.FakeLLM{
		Reply:     "done",
		ToolCalls: []sdk.LLMToolCall{{ID: "1", Name: "admin_only", Arguments: "{}"}},
	}
	k := kernel.New(kernel.Options{LLM: llm})
	if err := k.Register(adminToolPlugin{}); err != nil {
		t.Fatalf("Register: %v", err)
	}
	if err := k.Start(context.Background()); err != nil {
		t.Fatalf("Start: %v", err)
	}
	defer func() { _ = k.Stop(context.Background()) }()

	// 非管理员调用被拒绝，错误回填给模型。
	ev := messageEvent()
	res, err := k.Engine().Run(context.Background(), ev)
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if len(res.Trace.Tools) != 1 || res.Trace.Tools[0].OK {
		t.Fatalf("expected denied tool trace, got %+v", res.Trace.Tools)
	}
	last := llm.Messages[len(llm.Messages)-1]
	if len(last) == 0 || !strings.Contains(last[len(last)-1].Content, "permission denied") {
		t.Fatalf("expected permission denied fed back to model, got %+v", last)
	}
}

func TestAdminOnlyToolAllowsAdmin(t *testing.T) {
	llm := &testkit.FakeLLM{
		Reply:     "done",
		ToolCalls: []sdk.LLMToolCall{{ID: "1", Name: "admin_only", Arguments: "{}"}},
	}
	k := kernel.New(kernel.Options{LLM: llm})
	if err := k.Register(adminToolPlugin{}); err != nil {
		t.Fatalf("Register: %v", err)
	}
	if err := k.Start(context.Background()); err != nil {
		t.Fatalf("Start: %v", err)
	}
	defer func() { _ = k.Stop(context.Background()) }()

	ev := messageEvent()
	ev.Actor.IsAdmin = true
	res, err := k.Engine().Run(context.Background(), ev)
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if len(res.Trace.Tools) != 1 || !res.Trace.Tools[0].OK {
		t.Fatalf("expected allowed tool trace, got %+v", res.Trace.Tools)
	}
}
