package kernel_test

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"icarosu/internal/kernel"
	"icarosu/internal/sdk"
)

func boundaryTool(name string, tags ...string) sdk.Tool {
	return sdk.Tool{
		Name:    name,
		Summary: name,
		Schema:  []byte(`{}`),
		Tags:    tags,
		Execute: func(context.Context, sdk.ToolCall) (sdk.ToolResult, error) {
			return sdk.Text(name), nil
		},
	}
}

func registerBoundaryTools(t *testing.T, engine *kernel.TurnEngine, tools []sdk.Tool) {
	t.Helper()
	for _, tool := range tools {
		if err := engine.RegisterTool(tool); err != nil {
			t.Fatalf("RegisterTool(%s): %v", tool.Name, err)
		}
	}
}

func TestToolSelectionEmptyAndDefaultCap(t *testing.T) {
	t.Run("empty", func(t *testing.T) {
		llm := &captureToolsLLM{}
		engine := kernel.NewTurnEngine(kernel.TurnOptions{
			LLM:              llm,
			Decider:          &fakeDecider{decision: sdk.Decision{Kind: sdk.DecisionReply}},
			MaxSelectedTools: 2,
		})
		res, err := engine.Run(context.Background(), messageEvent())
		if err != nil {
			t.Fatalf("Run: %v", err)
		}
		sel := res.Trace.ToolSelection
		if sel == nil || sel.Selector != "all" || sel.Limit != 2 || sel.Fallback || len(sel.Kept) != 0 || len(sel.Dropped) != 0 {
			t.Fatalf("unexpected empty selection trace: %+v", sel)
		}
		if len(llm.defs) != 1 || len(llm.defs[0]) != 0 {
			t.Fatalf("empty tool list definitions = %+v", llm.defs)
		}
	})

	t.Run("default cap", func(t *testing.T) {
		llm := &captureToolsLLM{}
		engine := kernel.NewTurnEngine(kernel.TurnOptions{
			LLM:     llm,
			Decider: &fakeDecider{decision: sdk.Decision{Kind: sdk.DecisionReply}},
		})
		tools := make([]sdk.Tool, 0, 18)
		for i := 0; i < 18; i++ {
			tools = append(tools, boundaryTool(fmt.Sprintf("t%02d", i)))
		}
		registerBoundaryTools(t, engine, tools)
		res, err := engine.Run(context.Background(), messageEvent())
		if err != nil {
			t.Fatalf("Run: %v", err)
		}
		sel := res.Trace.ToolSelection
		if sel == nil || sel.Limit != 16 || len(sel.Kept) != 16 || len(sel.Dropped) != 2 {
			t.Fatalf("default cap trace = %+v", sel)
		}
		if sel.Kept[0] != "t00" || sel.Kept[15] != "t15" || sel.Dropped[0] != "t16" || sel.Dropped[1] != "t17" {
			t.Fatalf("cap should preserve registration order: %+v", sel)
		}
		if sel.Reasons["t16"] != "cap" || sel.Reasons["t17"] != "cap" {
			t.Fatalf("cap reasons = %+v", sel.Reasons)
		}
	})

	t.Run("exact cap", func(t *testing.T) {
		llm := &captureToolsLLM{}
		engine := kernel.NewTurnEngine(kernel.TurnOptions{
			LLM:              llm,
			Decider:          &fakeDecider{decision: sdk.Decision{Kind: sdk.DecisionReply}},
			MaxSelectedTools: 2,
		})
		registerBoundaryTools(t, engine, []sdk.Tool{boundaryTool("a"), boundaryTool("b")})
		res, err := engine.Run(context.Background(), messageEvent())
		if err != nil {
			t.Fatalf("Run: %v", err)
		}
		sel := res.Trace.ToolSelection
		if strings.Join(sel.Kept, ",") != "a,b" || len(sel.Dropped) != 0 {
			t.Fatalf("exact cap should keep every tool: %+v", sel)
		}
	})
}

func TestToolSelectionCriticalToolsAlwaysSurvive(t *testing.T) {
	t.Run("all critical exceed cap", func(t *testing.T) {
		llm := &captureToolsLLM{}
		engine := kernel.NewTurnEngine(kernel.TurnOptions{
			LLM:              llm,
			Decider:          &fakeDecider{decision: sdk.Decision{Kind: sdk.DecisionReply}},
			MaxSelectedTools: 1,
		})
		registerBoundaryTools(t, engine, []sdk.Tool{
			boundaryTool("c1", "critical"),
			boundaryTool("a"),
			boundaryTool("c2", " Critical "),
		})
		res, err := engine.Run(context.Background(), messageEvent())
		if err != nil {
			t.Fatalf("Run: %v", err)
		}
		sel := res.Trace.ToolSelection
		if strings.Join(sel.Kept, ",") != "c1,c2" || strings.Join(sel.Dropped, ",") != "a" {
			t.Fatalf("critical tools not preserved: %+v", sel)
		}
		if sel.Reasons["c1"] != "critical" || sel.Reasons["c2"] != "critical" || sel.Reasons["a"] != "cap" {
			t.Fatalf("critical reasons = %+v", sel.Reasons)
		}
	})

	t.Run("selector empty backfills critical", func(t *testing.T) {
		llm := &captureToolsLLM{}
		selector := &scriptedSelector{names: nil}
		engine := kernel.NewTurnEngine(kernel.TurnOptions{
			LLM:              llm,
			Decider:          &fakeDecider{decision: sdk.Decision{Kind: sdk.DecisionReply}},
			ToolSelector:     selector,
			MaxSelectedTools: 2,
		})
		registerBoundaryTools(t, engine, []sdk.Tool{
			boundaryTool("c1", "critical"),
			boundaryTool("ordinary"),
			boundaryTool("c2", "CRITICAL"),
		})
		res, err := engine.Run(context.Background(), messageEvent())
		if err != nil {
			t.Fatalf("Run: %v", err)
		}
		sel := res.Trace.ToolSelection
		if strings.Join(sel.Kept, ",") != "c1,c2" || strings.Join(sel.Dropped, ",") != "ordinary" {
			t.Fatalf("critical backfill failed: %+v", sel)
		}
		if sel.Selector != "selector.scripted" || sel.Fallback {
			t.Fatalf("selector metadata = %+v", sel)
		}
		if sel.Reasons["ordinary"] != "not_selected" {
			t.Fatalf("unselected reason = %+v", sel.Reasons)
		}
		if len(llm.defs) != 1 || len(llm.defs[0]) != 2 {
			t.Fatalf("LLM should receive critical tools: %+v", llm.defs)
		}
	})
}
