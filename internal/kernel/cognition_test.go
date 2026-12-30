package kernel_test

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"icarosu/internal/kernel"
	"icarosu/internal/sdk"
	"icarosu/internal/sdk/testkit"
)

type workingSetProviderFunc func(context.Context, sdk.ConversationID) (sdk.WorkingSet, error)

func (f workingSetProviderFunc) WorkingSet(ctx context.Context, convID sdk.ConversationID) (sdk.WorkingSet, error) {
	return f(ctx, convID)
}

type emotionProviderFunc func(context.Context, sdk.ConversationID) (sdk.EmotionState, error)

func (f emotionProviderFunc) Emotion(ctx context.Context, convID sdk.ConversationID) (sdk.EmotionState, error) {
	return f(ctx, convID)
}

type learningProviderFunc func(context.Context, sdk.ConversationID) ([]sdk.LearningItem, error)

func (f learningProviderFunc) Learning(ctx context.Context, convID sdk.ConversationID) ([]sdk.LearningItem, error) {
	return f(ctx, convID)
}

type turnHookFuncs struct {
	before func(context.Context, *sdk.Turn) error
	after  func(context.Context, *sdk.Turn, sdk.TurnResult) error
}

func (h turnHookFuncs) BeforeTurn(ctx context.Context, turn *sdk.Turn) error {
	if h.before != nil {
		return h.before(ctx, turn)
	}
	return nil
}

func (h turnHookFuncs) AfterTurn(ctx context.Context, turn *sdk.Turn, res sdk.TurnResult) error {
	if h.after != nil {
		return h.after(ctx, turn, res)
	}
	return nil
}

type inspectContextProvider struct {
	id       string
	priority int
	budget   int
	seen     *sdk.Turn
}

func (p *inspectContextProvider) ID() string    { return p.id }
func (p *inspectContextProvider) Priority() int { return p.priority }
func (p *inspectContextProvider) Budget() int   { return p.budget }
func (p *inspectContextProvider) Provide(ctx context.Context, turn *sdk.Turn) ([]sdk.ContextBlock, error) {
	if p.seen != nil {
		*p.seen = *turn
	}
	return []sdk.ContextBlock{{Source: p.id, Role: "system", Content: "provider saw cognition"}}, nil
}

func TestTurnEngineCognitiveSnapshotsAreCapturedAfterBeforeHooks(t *testing.T) {
	var beforeSawSnapshots bool
	var providerTurn sdk.Turn
	var deciderTurn sdk.Turn
	working := sdk.WorkingSet{
		ConversationID: "qq:group:100",
		Summary:        "六字摘要内容",
		SummaryUpTo:    4,
		SummaryHealth: &sdk.SummaryHealth{
			SchemaVersion: 1, SummaryUpTo: 4, Attempts: 3, Successes: 2, Failures: 1,
			ConsecutiveFailures: 1, LastFailureCode: "invalid_json", LastFailureReason: "bad output",
			PendingMessages: 2, PendingTokens: 8,
		},
		Recent: []sdk.MessageSummary{
			{Seq: 5, Text: "你好"},   // 2 runes -> 1 token
			{Seq: 6, Text: "在吗你好"}, // 4 runes -> 2 tokens
		},
		HotMemories: []sdk.MemoryItem{{ID: "m1", Content: "喜欢奶茶", Tags: []string{"drink"}}},
	}
	emotion := sdk.EmotionState{Valence: 0.4, Arousal: 0.5, Dominance: 0.1, Intensity: 0.3, Label: "愉快"}
	learning := []sdk.LearningItem{{ID: "l1", Title: "简短回答", Content: "优先短句", ToolHints: []string{"time_now"}, Tags: []string{"style"}}}

	engine := kernel.NewTurnEngine(kernel.TurnOptions{
		LLM: &testkit.FakeLLM{Reply: "好的"},
		Hooks: []sdk.TurnHook{turnHookFuncs{
			before: func(ctx context.Context, turn *sdk.Turn) error {
				beforeSawSnapshots = turn.Working != nil || turn.Emotion != nil || len(turn.Learning) > 0
				turn.Event.Meta["snapshot_marker"] = "after-hook"
				return nil
			},
			after: func(ctx context.Context, turn *sdk.Turn, res sdk.TurnResult) error {
				// Mutating snapshots here must not leak into provider-owned storage.
				turn.Working.Recent[0].Text = "mutated"
				turn.Working.HotMemories[0].Tags[0] = "mutated"
				turn.Working.SummaryHealth.LastFailureCode = "mutated"
				turn.Emotion.Label = "mutated"
				turn.Learning[0].ToolHints[0] = "mutated"
				turn.Learning[0].Tags[0] = "mutated"
				return nil
			},
		}},
		WorkingSetProvider: workingSetProviderFunc(func(ctx context.Context, convID sdk.ConversationID) (sdk.WorkingSet, error) {
			if convID != "qq:group:100" {
				t.Fatalf("working set conversation = %q", convID)
			}
			return working, nil
		}),
		EmotionProvider: emotionProviderFunc(func(ctx context.Context, convID sdk.ConversationID) (sdk.EmotionState, error) {
			return emotion, nil
		}),
		LearningProvider: learningProviderFunc(func(ctx context.Context, convID sdk.ConversationID) ([]sdk.LearningItem, error) {
			return learning, nil
		}),
		Providers: []sdk.ContextProvider{&inspectContextProvider{id: "inspect.context", priority: 10, seen: &providerTurn}},
		Decider: &hookDecider{fn: func(ctx context.Context, turn *sdk.Turn) (sdk.Decision, error) {
			deciderTurn = *turn
			return sdk.Decision{Kind: sdk.DecisionReply, Reason: "test"}, nil
		}},
	})

	res, err := engine.Run(context.Background(), messageEvent())
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if beforeSawSnapshots {
		t.Fatal("cognitive snapshots must be captured after BeforeTurn hooks")
	}
	if providerTurn.Working == nil || providerTurn.Emotion == nil || len(providerTurn.Learning) != 1 {
		t.Fatalf("context provider did not see snapshots: %+v", providerTurn)
	}
	if deciderTurn.Working == nil || deciderTurn.Emotion == nil || len(deciderTurn.Learning) != 1 {
		t.Fatalf("decider did not see snapshots: %+v", deciderTurn)
	}
	if res.Trace.WorkingSummaryTokens != 3 || res.Trace.WorkingRecentTokens != 3 {
		t.Fatalf("working token estimates = summary:%d recent:%d, want 3/3", res.Trace.WorkingSummaryTokens, res.Trace.WorkingRecentTokens)
	}
	if res.Trace.Summary == nil || res.Trace.Summary.SchemaVersion != 1 || res.Trace.Summary.Attempts != 3 ||
		res.Trace.Summary.Failures != 1 || res.Trace.Summary.LastFailureCode != "invalid_json" ||
		res.Trace.Summary.PendingMessages != 2 || res.Trace.Summary.PendingTokens != 8 {
		t.Fatalf("summary health trace = %+v", res.Trace.Summary)
	}
	if res.Trace.EmotionBefore == nil || res.Trace.EmotionBefore.Label != "愉快" {
		t.Fatalf("emotion before trace = %+v", res.Trace.EmotionBefore)
	}
	// Provider-owned snapshots must not be mutated by the cloned Turn snapshot.
	if working.Recent[0].Text != "你好" || working.HotMemories[0].Tags[0] != "drink" ||
		working.SummaryHealth == nil || working.SummaryHealth.LastFailureCode != "invalid_json" {
		t.Fatalf("working set clone was not isolated: %+v", working)
	}
	if emotion.Label != "愉快" {
		t.Fatalf("emotion snapshot was not isolated: %+v", emotion)
	}
	if learning[0].ToolHints[0] != "time_now" || learning[0].Tags[0] != "style" {
		t.Fatalf("learning clone was not isolated: %+v", learning)
	}
}

type hookDecider struct {
	fn func(context.Context, *sdk.Turn) (sdk.Decision, error)
}

func (d *hookDecider) Decide(ctx context.Context, turn *sdk.Turn) (sdk.Decision, error) {
	return d.fn(ctx, turn)
}

func TestTurnEngineCognitiveProvidersFailOpen(t *testing.T) {
	providers := []struct {
		name string
		opts kernel.TurnOptions
		want string
	}{
		{
			name: "working-set error",
			opts: kernel.TurnOptions{WorkingSetProvider: workingSetProviderFunc(func(context.Context, sdk.ConversationID) (sdk.WorkingSet, error) {
				return sdk.WorkingSet{}, errors.New("working unavailable")
			})},
			want: "provider.working_set",
		},
		{
			name: "emotion panic",
			opts: kernel.TurnOptions{EmotionProvider: emotionProviderFunc(func(context.Context, sdk.ConversationID) (sdk.EmotionState, error) {
				panic("emotion exploded")
			})},
			want: "provider.emotion",
		},
		{
			name: "learning error",
			opts: kernel.TurnOptions{LearningProvider: learningProviderFunc(func(context.Context, sdk.ConversationID) ([]sdk.LearningItem, error) {
				return nil, errors.New("learning unavailable")
			})},
			want: "provider.learning",
		},
	}
	for _, tc := range providers {
		t.Run(tc.name, func(t *testing.T) {
			llm := &testkit.FakeLLM{Reply: "仍然回复"}
			opts := tc.opts
			opts.LLM = llm
			opts.Decider = &fakeDecider{decision: sdk.Decision{Kind: sdk.DecisionReply, Reason: "test"}}
			engine := kernel.NewTurnEngine(opts)
			res, err := engine.Run(context.Background(), messageEvent())
			if err != nil {
				t.Fatalf("provider failure must fail open, got %v", err)
			}
			if res.Decision.Kind != sdk.DecisionReply || llm.Calls != 1 {
				t.Fatalf("main turn did not complete: decision=%+v calls=%d", res.Decision, llm.Calls)
			}
			if res.Trace == nil || len(res.Trace.Errors) != 1 {
				t.Fatalf("expected one provider trace error, got %+v", res.Trace)
			}
			te := res.Trace.Errors[0]
			if te.Stage != tc.want || te.Code != "provider_error" || te.Message == "" {
				t.Fatalf("unexpected trace error: %+v", te)
			}
		})
	}
}

type workingSetPlugin struct{ id string }

func (p workingSetPlugin) ID() string { return p.id }
func (p workingSetPlugin) WorkingSet(context.Context, sdk.ConversationID) (sdk.WorkingSet, error) {
	return sdk.WorkingSet{}, nil
}

type emotionPlugin struct{ id string }

func (p emotionPlugin) ID() string { return p.id }
func (p emotionPlugin) Emotion(context.Context, sdk.ConversationID) (sdk.EmotionState, error) {
	return sdk.EmotionState{}, nil
}

type learningPlugin struct{ id string }

func (p learningPlugin) ID() string { return p.id }
func (p learningPlugin) Learning(context.Context, sdk.ConversationID) ([]sdk.LearningItem, error) {
	return nil, nil
}

func TestKernelRejectsDuplicateCognitiveProviders(t *testing.T) {
	tests := []struct {
		name    string
		plugins []sdk.Plugin
		want    string
	}{
		{name: "working set", plugins: []sdk.Plugin{workingSetPlugin{"working.a"}, workingSetPlugin{"working.b"}}, want: "working set"},
		{name: "emotion", plugins: []sdk.Plugin{emotionPlugin{"emotion.a"}, emotionPlugin{"emotion.b"}}, want: "emotion"},
		{name: "learning", plugins: []sdk.Plugin{learningPlugin{"learning.a"}, learningPlugin{"learning.b"}}, want: "learning"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			k := kernel.New(kernel.Options{})
			err := k.Register(tc.plugins...)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("Register error = %v, want substring %q", err, tc.want)
			}
		})
	}
}

func TestTurnEngineAfterTurnFinalizesActionsTraceAndLatency(t *testing.T) {
	engine := kernel.NewTurnEngine(kernel.TurnOptions{
		LLM:     &testkit.FakeLLM{Reply: "原始回复"},
		Actions: &testkit.FakeActionSink{},
		Decider: &fakeDecider{decision: sdk.Decision{Kind: sdk.DecisionReply, Reason: "test"}},
		Hooks: []sdk.TurnHook{turnHookFuncs{after: func(ctx context.Context, turn *sdk.Turn, res sdk.TurnResult) error {
			turn.Actions = []sdk.Action{{
				ID:     "replaced",
				TurnID: turn.ID,
				Actor:  turn.Event.Self,
				Parts:  []sdk.Part{{Type: sdk.PartText, Text: "hook action"}},
			}}
			turn.Trace.Errors = append(turn.Trace.Errors, sdk.TraceError{Stage: "hook.after", Code: "annotation", Message: "observed"})
			time.Sleep(2 * time.Millisecond)
			return nil
		}}},
	})
	res, err := engine.Run(context.Background(), messageEvent())
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if len(res.Actions) != 1 || res.Actions[0].ID != "replaced" {
		t.Fatalf("AfterTurn action changes not reflected: %+v", res.Actions)
	}
	if res.Trace == nil || len(res.Trace.Errors) != 1 || res.Trace.Errors[0].Code != "annotation" {
		t.Fatalf("AfterTurn trace changes not reflected: %+v", res.Trace)
	}
	if res.Trace.LatencyMS < 1 {
		t.Fatalf("trace latency should include AfterTurn hook duration, got %d", res.Trace.LatencyMS)
	}
}

func TestTurnEngineAfterTurnReplacedTraceStillGetsLatencyAndHookErrors(t *testing.T) {
	var replacement *sdk.Trace
	engine := kernel.NewTurnEngine(kernel.TurnOptions{
		LLM:     &testkit.FakeLLM{Reply: "ok"},
		Decider: &fakeDecider{decision: sdk.Decision{Kind: sdk.DecisionReply, Reason: "test"}},
		Hooks: []sdk.TurnHook{
			turnHookFuncs{after: func(ctx context.Context, turn *sdk.Turn, res sdk.TurnResult) error {
				replacement = &sdk.Trace{TurnID: turn.ID, Decision: res.Decision}
				turn.Trace = replacement
				time.Sleep(2 * time.Millisecond)
				return nil
			}},
			turnHookFuncs{after: func(ctx context.Context, turn *sdk.Turn, res sdk.TurnResult) error {
				return fmt.Errorf("after hook panic")
			}},
		},
	})
	res, err := engine.Run(context.Background(), messageEvent())
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if res.Trace != replacement {
		t.Fatalf("replacement trace not returned: got=%p want=%p", res.Trace, replacement)
	}
	if res.Trace.LatencyMS < 1 {
		t.Fatalf("replacement trace latency not finalized: %d", res.Trace.LatencyMS)
	}
	if len(res.Trace.Errors) != 1 || res.Trace.Errors[0].Stage != "hook.after" {
		t.Fatalf("hook panic not recorded on final trace: %+v", res.Trace.Errors)
	}
}
