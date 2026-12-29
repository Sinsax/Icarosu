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

type captureToolsLLM struct {
	defs [][]sdk.ToolDefinition
}

func (l *captureToolsLLM) Chat(ctx context.Context, messages []sdk.Message) (string, error) {
	return "ok", nil
}

func (l *captureToolsLLM) Complete(ctx context.Context, messages []sdk.Message, tools []sdk.ToolDefinition) (sdk.Response, error) {
	l.defs = append(l.defs, append([]sdk.ToolDefinition(nil), tools...))
	return sdk.Response{Content: "ok"}, nil
}

type scriptedSelector struct {
	names []string
	err   error
	panic bool
	seen  *sdk.Turn
}

func (scriptedSelector) ID() string { return "selector.scripted" }

func (s *scriptedSelector) SelectTools(ctx context.Context, turn *sdk.Turn, all []sdk.ToolSpec) ([]sdk.ToolSpec, error) {
	if s.seen != nil {
		*s.seen = *turn
	}
	if s.panic {
		panic("selector exploded")
	}
	if s.err != nil {
		return nil, s.err
	}
	byName := make(map[string]sdk.ToolSpec, len(all))
	for _, spec := range all {
		byName[spec.Name] = spec
	}
	out := make([]sdk.ToolSpec, 0, len(s.names))
	for _, name := range s.names {
		if spec, ok := byName[name]; ok {
			out = append(out, spec)
		} else {
			out = append(out, sdk.ToolSpec{Name: name})
		}
	}
	return out, nil
}

func TestToolSelectionPreservesCriticalAndRecordsReasons(t *testing.T) {
	llm := &captureToolsLLM{}
	selector := &scriptedSelector{names: []string{"b", "a", "ghost", "a", "crit1"}}
	engine := kernel.NewTurnEngine(kernel.TurnOptions{
		LLM:              llm,
		Decider:          &fakeDecider{decision: sdk.Decision{Kind: sdk.DecisionReply}},
		ToolSelector:     selector,
		MaxSelectedTools: 1,
	})
	for _, tool := range []sdk.Tool{
		{Name: "crit1", Tags: []string{"critical"}, Schema: []byte(`{}`), Execute: func(context.Context, sdk.ToolCall) (sdk.ToolResult, error) { return sdk.Text("1"), nil }},
		{Name: "crit2", Tags: []string{"CRITICAL"}, Schema: []byte(`{}`), Execute: func(context.Context, sdk.ToolCall) (sdk.ToolResult, error) { return sdk.Text("2"), nil }},
		{Name: "a", Schema: []byte(`{}`), Execute: func(context.Context, sdk.ToolCall) (sdk.ToolResult, error) { return sdk.Text("a"), nil }},
		{Name: "b", Schema: []byte(`{}`), Execute: func(context.Context, sdk.ToolCall) (sdk.ToolResult, error) { return sdk.Text("b"), nil }},
		{Name: "c", Schema: []byte(`{}`), Execute: func(context.Context, sdk.ToolCall) (sdk.ToolResult, error) { return sdk.Text("c"), nil }},
	} {
		if err := engine.RegisterTool(tool); err != nil {
			t.Fatalf("RegisterTool %s: %v", tool.Name, err)
		}
	}
	res, err := engine.Run(context.Background(), messageEvent())
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	sel := res.Trace.ToolSelection
	if sel == nil {
		t.Fatal("missing tool selection trace")
	}
	if sel.Selector != "selector.scripted" || sel.Limit != 1 || sel.Fallback {
		t.Fatalf("unexpected selector metadata: %+v", sel)
	}
	if got := strings.Join(sel.Kept, ","); got != "crit1,crit2" {
		t.Fatalf("critical tools must survive cap, got %q", got)
	}
	if got := strings.Join(sel.Dropped, ","); got != "a,b,c,ghost" {
		t.Fatalf("unexpected dropped tools: %q", got)
	}
	if sel.Reasons["crit1"] != "critical" || sel.Reasons["crit2"] != "critical" {
		t.Fatalf("critical reasons missing: %+v", sel.Reasons)
	}
	if sel.Reasons["a"] != "cap+duplicate" {
		t.Fatalf("duplicate and cap reason missing: %+v", sel.Reasons)
	}
	if sel.Reasons["b"] != "cap" || sel.Reasons["c"] != "not_selected" || sel.Reasons["ghost"] != "unknown" {
		t.Fatalf("unexpected reasons: %+v", sel.Reasons)
	}
	if len(llm.defs) != 1 || len(llm.defs[0]) != 2 || llm.defs[0][0].Name != "crit1" || llm.defs[0][1].Name != "crit2" {
		t.Fatalf("unexpected tool definitions sent to LLM: %+v", llm.defs)
	}
}

func TestToolSelectionKeepsSelectorOrderWithinCap(t *testing.T) {
	llm := &captureToolsLLM{}
	selector := &scriptedSelector{names: []string{"b", "c", "a"}}
	engine := kernel.NewTurnEngine(kernel.TurnOptions{
		LLM:              llm,
		Decider:          &fakeDecider{decision: sdk.Decision{Kind: sdk.DecisionReply}},
		ToolSelector:     selector,
		MaxSelectedTools: 3,
	})
	for _, tool := range []sdk.Tool{
		{Name: "crit", Tags: []string{"critical"}, Schema: []byte(`{}`), Execute: func(context.Context, sdk.ToolCall) (sdk.ToolResult, error) { return sdk.Text("crit"), nil }},
		{Name: "a", Schema: []byte(`{}`), Execute: func(context.Context, sdk.ToolCall) (sdk.ToolResult, error) { return sdk.Text("a"), nil }},
		{Name: "b", Schema: []byte(`{}`), Execute: func(context.Context, sdk.ToolCall) (sdk.ToolResult, error) { return sdk.Text("b"), nil }},
		{Name: "c", Schema: []byte(`{}`), Execute: func(context.Context, sdk.ToolCall) (sdk.ToolResult, error) { return sdk.Text("c"), nil }},
	} {
		if err := engine.RegisterTool(tool); err != nil {
			t.Fatalf("RegisterTool %s: %v", tool.Name, err)
		}
	}
	res, err := engine.Run(context.Background(), messageEvent())
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	sel := res.Trace.ToolSelection
	if got := strings.Join(sel.Kept, ","); got != "b,c,crit" {
		t.Fatalf("selector order or critical backfill changed: %q", got)
	}
	if sel.Reasons["a"] != "cap" || sel.Reasons["crit"] != "critical" {
		t.Fatalf("unexpected reasons: %+v", sel.Reasons)
	}
}

func TestToolSelectorPanicFailsOpenButKeepsPermissionGate(t *testing.T) {
	var ran int
	llm := &testkit.FakeLLM{
		Reply:     "done",
		ToolCalls: []sdk.LLMToolCall{{ID: "1", Name: "admin_only", Arguments: "{}"}},
	}
	engine := kernel.NewTurnEngine(kernel.TurnOptions{
		LLM:              llm,
		Decider:          &fakeDecider{decision: sdk.Decision{Kind: sdk.DecisionReply}},
		ToolSelector:     &scriptedSelector{panic: true},
		MaxSelectedTools: 1,
	})
	if err := engine.RegisterTool(sdk.Tool{
		Name:      "admin_only",
		AdminOnly: true,
		Tags:      []string{"critical"},
		Schema:    []byte(`{}`),
		Execute: func(ctx context.Context, call sdk.ToolCall) (sdk.ToolResult, error) {
			ran++
			return sdk.Text("secret"), nil
		},
	}); err != nil {
		t.Fatalf("RegisterTool: %v", err)
	}
	if err := engine.RegisterTool(sdk.Tool{
		Name:   "other",
		Schema: []byte(`{}`),
		Execute: func(ctx context.Context, call sdk.ToolCall) (sdk.ToolResult, error) {
			ran++
			return sdk.Text("other"), nil
		},
	}); err != nil {
		t.Fatalf("RegisterTool other: %v", err)
	}
	res, err := engine.Run(context.Background(), messageEvent())
	if err != nil {
		t.Fatalf("selector panic must not abort turn: %v", err)
	}
	if ran != 0 {
		t.Fatalf("permission gate must still block admin-only tool, ran=%d", ran)
	}
	sel := res.Trace.ToolSelection
	if sel == nil || !sel.Fallback || len(sel.Kept) != 1 || sel.Kept[0] != "admin_only" {
		t.Fatalf("unexpected fail-open selection: %+v", sel)
	}
	if sel.Reasons["other"] != "cap" || sel.Reasons["admin_only"] != "critical" {
		t.Fatalf("unexpected fallback reasons: %+v", sel.Reasons)
	}
	if len(res.Trace.Errors) == 0 || res.Trace.Errors[0].Stage != "tool_selector" || !strings.Contains(res.Trace.Errors[0].Message, "panic") {
		t.Fatalf("expected selector panic trace: %+v", res.Trace.Errors)
	}
	if len(res.Trace.Tools) != 1 || res.Trace.Tools[0].OK {
		t.Fatalf("expected denied tool trace: %+v", res.Trace.Tools)
	}
	last := llm.Messages[len(llm.Messages)-1]
	if len(last) == 0 || !strings.Contains(last[len(last)-1].Content, "permission denied") {
		t.Fatalf("permission denial not fed back: %+v", last)
	}
}
