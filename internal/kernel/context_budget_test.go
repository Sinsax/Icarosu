package kernel_test

import (
	"context"
	"errors"
	"strings"
	"testing"
	"unicode/utf8"

	"icarosu/internal/kernel"
	"icarosu/internal/sdk"
	"icarosu/internal/sdk/testkit"
)

type contextBudgetProvider struct {
	id       string
	priority int
	budget   int
	blocks   []sdk.ContextBlock
	err      error
	panicMsg string
}

func (p *contextBudgetProvider) ID() string    { return p.id }
func (p *contextBudgetProvider) Priority() int { return p.priority }
func (p *contextBudgetProvider) Budget() int   { return p.budget }
func (p *contextBudgetProvider) Provide(context.Context, *sdk.Turn) ([]sdk.ContextBlock, error) {
	if p.panicMsg != "" {
		panic(p.panicMsg)
	}
	return p.blocks, p.err
}

func TestTurnEngineContextBudgetKeepsProviderCapAndStableOrder(t *testing.T) {
	llm := &testkit.FakeLLM{Reply: "ok"}
	engine := kernel.NewTurnEngine(kernel.TurnOptions{
		LLM:              llm,
		MaxContextTokens: 10,
		Providers: []sdk.ContextProvider{
			&contextBudgetProvider{id: "first", priority: 10, budget: 3, blocks: []sdk.ContextBlock{{Source: "first", Content: strings.Repeat("甲", 30)}}},
			&contextBudgetProvider{id: "second", priority: 10, budget: 10, blocks: []sdk.ContextBlock{{Source: "second", Content: "乙"}}},
		},
		Decider: &fakeDecider{decision: sdk.Decision{Kind: sdk.DecisionReply}},
	})
	res, err := engine.Run(context.Background(), messageEvent())
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if len(res.Trace.Blocks) != 2 {
		t.Fatalf("trace blocks = %+v", res.Trace.Blocks)
	}
	first, second := res.Trace.Blocks[0], res.Trace.Blocks[1]
	if first.Source != "first" || !first.Truncated || first.Tokens <= 0 || first.Tokens > 3 {
		t.Fatalf("first provider budget not applied: %+v", first)
	}
	if second.Source != "second" || second.Omitted || second.Truncated || second.Tokens != 1 {
		t.Fatalf("remaining global budget should keep second block: %+v", second)
	}
	if len(llm.Messages) != 1 || len(llm.Messages[0]) != 3 {
		t.Fatalf("messages = %+v", llm.Messages)
	}
	if llm.Messages[0][0].Content != "乙" && llm.Messages[0][1].Content != "乙" {
		t.Fatalf("stable order or content lost: %+v", llm.Messages[0])
	}
}

func TestTurnEngineContextBudgetOneTokenStillKeepsCurrentUserMessage(t *testing.T) {
	llm := &testkit.FakeLLM{Reply: "ok"}
	engine := kernel.NewTurnEngine(kernel.TurnOptions{
		LLM:              llm,
		MaxContextTokens: 1,
		Providers: []sdk.ContextProvider{
			&contextBudgetProvider{id: "long", priority: 10, blocks: []sdk.ContextBlock{
				{Source: "long", Content: strings.Repeat("甲", 30)},
				{Source: "later", Content: "乙"},
			}},
		},
		Decider: &fakeDecider{decision: sdk.Decision{Kind: sdk.DecisionReply}},
	})
	res, err := engine.Run(context.Background(), messageEvent())
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if len(res.Trace.Blocks) != 2 || !res.Trace.Blocks[0].Truncated || res.Trace.Blocks[0].Tokens != 1 {
		t.Fatalf("one-token block should be truncated to an ellipsis: %+v", res.Trace.Blocks)
	}
	if !res.Trace.Blocks[1].Omitted {
		t.Fatalf("second block should be omitted: %+v", res.Trace.Blocks[1])
	}
	if len(llm.Messages) != 1 || len(llm.Messages[0]) != 2 {
		t.Fatalf("messages = %+v", llm.Messages)
	}
	last := llm.Messages[0][len(llm.Messages[0])-1]
	if last.Role != "user" || last.Content != "在吗" {
		t.Fatalf("current user message must never be trimmed: %+v", last)
	}
}

func TestTurnEngineContextBudgetFailOpenAndUTF8Safe(t *testing.T) {
	llm := &testkit.FakeLLM{Reply: "ok"}
	content := strings.Repeat("你好😀世界", 12)
	engine := kernel.NewTurnEngine(kernel.TurnOptions{
		LLM:              llm,
		MaxContextTokens: 3,
		Providers: []sdk.ContextProvider{
			&contextBudgetProvider{id: "err", priority: 100, err: errors.New("provider failed")},
			&contextBudgetProvider{id: "panic", priority: 90, panicMsg: "provider exploded"},
			&contextBudgetProvider{id: "good", priority: 80, blocks: []sdk.ContextBlock{
				{Source: "good", Content: content},
				{Source: "omitted", Content: "剩下", Tokens: 2},
			}},
		},
		Decider: &fakeDecider{decision: sdk.Decision{Kind: sdk.DecisionReply}},
	})
	res, err := engine.Run(context.Background(), messageEvent())
	if err != nil {
		t.Fatalf("context provider failures must fail open: %v", err)
	}
	if res.Decision.Kind != sdk.DecisionReply || llm.Calls != 1 {
		t.Fatalf("main turn did not complete: %+v calls=%d", res.Decision, llm.Calls)
	}
	if len(res.Trace.Errors) != 2 {
		t.Fatalf("trace errors = %+v", res.Trace.Errors)
	}
	if res.Trace.Errors[0].Stage != "context.err" || res.Trace.Errors[1].Stage != "context.panic" {
		t.Fatalf("unexpected context error stages: %+v", res.Trace.Errors)
	}
	if len(res.Trace.Blocks) != 2 {
		t.Fatalf("good provider blocks missing: %+v", res.Trace.Blocks)
	}
	if !res.Trace.Blocks[0].Truncated || res.Trace.Blocks[0].Tokens != 3 {
		t.Fatalf("UTF-8 block should be truncated within budget: %+v", res.Trace.Blocks[0])
	}
	if !res.Trace.Blocks[1].Omitted || res.Trace.Blocks[1].Tokens != 2 {
		t.Fatalf("second block should record original tokens and omission: %+v", res.Trace.Blocks[1])
	}
	for _, msg := range llm.Messages[0] {
		if !utf8.ValidString(msg.Content) {
			t.Fatalf("invalid UTF-8 in LLM message: %q", msg.Content)
		}
	}
	if !strings.HasSuffix(llm.Messages[0][0].Content, "…") {
		t.Fatalf("truncated content should end with ellipsis: %q", llm.Messages[0][0].Content)
	}
}
