package kernel_test

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"icarosu/internal/kernel"
	"icarosu/internal/sdk"
	"icarosu/internal/sdk/testkit"
)

type fakeProvider struct {
	blocks []sdk.ContextBlock
}

func (p *fakeProvider) ID() string    { return "fake.context" }
func (p *fakeProvider) Priority() int { return 10 }
func (p *fakeProvider) Budget() int   { return 100 }
func (p *fakeProvider) Provide(ctx context.Context, t *sdk.Turn) ([]sdk.ContextBlock, error) {
	return p.blocks, nil
}

type fakeDecider struct {
	decision sdk.Decision
	err      error
}

func (d *fakeDecider) Decide(ctx context.Context, t *sdk.Turn) (sdk.Decision, error) {
	return d.decision, d.err
}

type fakePolicy struct {
	err error
}

func (p *fakePolicy) Check(ctx context.Context, t *sdk.Turn) error { return p.err }

func messageEvent() sdk.Event {
	return sdk.Event{
		ID:   "e1",
		Kind: "message.created",
		Conversation: sdk.Conversation{
			ID:        "qq:group:100",
			AdapterID: "onebot",
			Kind:      "group",
			Metadata:  map[string]string{"native_id": "100"},
		},
		Actor:    sdk.Actor{ID: "qq:user:200", Name: "小明"},
		Self:     "qq:user:1",
		Mentions: []sdk.ActorID{"qq:user:1"},
		Parts:    []sdk.Part{{Type: sdk.PartText, Text: "在吗"}},
		Meta:     map[string]string{"native_message_id": "9"},
	}
}

func TestTurnEngineReplyWithContextAndTool(t *testing.T) {
	llm := &testkit.FakeLLM{
		Reply:     "在的",
		ToolCalls: []sdk.LLMToolCall{{Name: "echo", Arguments: "{}"}},
	}
	sink := &testkit.FakeActionSink{}
	engine := kernel.NewTurnEngine(kernel.TurnOptions{
		LLM:     llm,
		Actions: sink,
		Providers: []sdk.ContextProvider{&fakeProvider{blocks: []sdk.ContextBlock{{
			Source: "fake", Content: "背景", Role: "system", Tokens: 10,
		}}}},
		Decider: &fakeDecider{decision: sdk.Decision{Kind: sdk.DecisionReply, Reason: "test"}},
	})
	var toolRan bool
	if err := engine.RegisterTool(sdk.Tool{
		Name:    "echo",
		Summary: "echo",
		Schema:  []byte("{}"),
		Execute: func(ctx context.Context, call sdk.ToolCall) (sdk.ToolResult, error) {
			toolRan = true
			return sdk.Text("ok"), nil
		},
	}); err != nil {
		t.Fatalf("RegisterTool: %v", err)
	}

	res, err := engine.Run(context.Background(), messageEvent())
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if !toolRan {
		t.Fatal("tool should run")
	}
	if res.Decision.Kind != sdk.DecisionReply || len(res.Actions) != 1 {
		t.Fatalf("unexpected result: %+v", res)
	}
	if len(sink.Actions) != 1 || sink.Actions[0].Parts[0].Text != "在的" {
		t.Fatalf("unexpected sent actions: %+v", sink.Actions)
	}
	if res.Trace == nil || len(res.Trace.Blocks) != 1 || len(res.Trace.LLM) != 2 {
		t.Fatalf("unexpected trace: %+v", res.Trace)
	}
	if len(res.Trace.Tools) != 1 || res.Trace.Tools[0].Name != "echo" || !res.Trace.Tools[0].OK {
		t.Fatalf("unexpected tool trace: %+v", res.Trace.Tools)
	}
	if len(res.Trace.LLM[0].Tools) != 1 || res.Trace.LLM[0].Tools[0] != "echo" {
		t.Fatalf("unexpected llm tool trace: %+v", res.Trace.LLM[0])
	}
}

type tightProvider struct{}

func (tightProvider) ID() string    { return "tight" }
func (tightProvider) Priority() int { return 100 }
func (tightProvider) Budget() int   { return 5 }
func (tightProvider) Provide(ctx context.Context, t *sdk.Turn) ([]sdk.ContextBlock, error) {
	return []sdk.ContextBlock{{Source: "tight", Role: "system", Content: "too big", Tokens: 10}}, nil
}

type blockingOutput struct{}

func (blockingOutput) CheckOutput(ctx context.Context, t *sdk.Turn, reply string) error {
	return errors.New("blocked output")
}

func TestTurnEngineOutputPolicySilences(t *testing.T) {
	sink := &testkit.FakeActionSink{}
	attention := &sdk.TraceAttention{
		PolicyVersion: 2,
		Mode:          "active",
		FinalDecision: sdk.DecisionReply,
		FinalReason:   "random",
	}
	engine := kernel.NewTurnEngine(kernel.TurnOptions{
		LLM:            &testkit.FakeLLM{Reply: "bad"},
		Actions:        sink,
		OutputPolicies: []sdk.OutputPolicy{blockingOutput{}},
		Hooks: []sdk.TurnHook{turnHookFuncs{before: func(ctx context.Context, turn *sdk.Turn) error {
			turn.Trace.Attention = attention
			return nil
		}}},
		Decider: &fakeDecider{decision: sdk.Decision{Kind: sdk.DecisionReply}},
	})
	res, err := engine.Run(context.Background(), messageEvent())
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if res.Decision.Kind != sdk.DecisionSilent || res.Decision.Reason != "output_policy" {
		t.Fatalf("unexpected decision: %+v", res.Decision)
	}
	if len(sink.Actions) != 0 || len(res.Actions) != 0 {
		t.Fatalf("output policy should prevent actions: %+v", sink.Actions)
	}
	if res.Trace == nil || res.Trace.Decision.Kind != sdk.DecisionSilent || res.Trace.Decision.Reason != "output_policy" {
		t.Fatalf("trace decision not synchronized: %+v", res.Trace)
	}
	if res.Trace.Attention == nil || res.Trace.Attention.FinalDecision != sdk.DecisionSilent || res.Trace.Attention.FinalReason != "output_policy" {
		t.Fatalf("attention final decision not synchronized: %+v", res.Trace.Attention)
	}
}

func TestTurnEngineProviderBudget(t *testing.T) {
	engine := kernel.NewTurnEngine(kernel.TurnOptions{
		LLM:       &testkit.FakeLLM{Reply: "ok"},
		Providers: []sdk.ContextProvider{tightProvider{}},
		Decider:   &fakeDecider{decision: sdk.Decision{Kind: sdk.DecisionReply}},
	})
	res, err := engine.Run(context.Background(), messageEvent())
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	// 预算不足时截断而不是整块丢弃。
	if res.Trace == nil || len(res.Trace.Blocks) != 1 || !res.Trace.Blocks[0].Truncated || res.Trace.Blocks[0].Omitted {
		t.Fatalf("provider budget should truncate block: %+v", res.Trace)
	}
	if res.Trace.Blocks[0].Tokens > 5 || res.Trace.Blocks[0].Tokens <= 0 {
		t.Fatalf("truncated block should fit budget: %+v", res.Trace.Blocks[0])
	}
}

type fixedProvider struct {
	id       string
	priority int
	budget   int
	blocks   []sdk.ContextBlock
}

func (p *fixedProvider) ID() string    { return p.id }
func (p *fixedProvider) Priority() int { return p.priority }
func (p *fixedProvider) Budget() int   { return p.budget }
func (p *fixedProvider) Provide(ctx context.Context, t *sdk.Turn) ([]sdk.ContextBlock, error) {
	return p.blocks, nil
}

func TestTurnEngineGlobalContextBudgetTruncatesAndOmits(t *testing.T) {
	llm := &testkit.FakeLLM{Reply: "ok"}
	engine := kernel.NewTurnEngine(kernel.TurnOptions{
		LLM:              llm,
		MaxContextTokens: 8,
		Providers: []sdk.ContextProvider{
			&fixedProvider{id: "a", priority: 100, blocks: []sdk.ContextBlock{{Source: "a", Content: strings.Repeat("甲", 30)}}},
			&fixedProvider{id: "b", priority: 90, blocks: []sdk.ContextBlock{{Source: "b", Content: strings.Repeat("乙", 30)}}},
			&fixedProvider{id: "c", priority: 80, blocks: []sdk.ContextBlock{{Source: "c", Content: "很短"}}},
		},
		Decider: &fakeDecider{decision: sdk.Decision{Kind: sdk.DecisionReply}},
	})
	res, err := engine.Run(context.Background(), messageEvent())
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if len(res.Trace.Blocks) != 3 {
		t.Fatalf("expected 3 block records, got %+v", res.Trace.Blocks)
	}
	if !res.Trace.Blocks[0].Truncated || res.Trace.Blocks[0].Tokens > 8 {
		t.Fatalf("first block should be truncated to global budget: %+v", res.Trace.Blocks[0])
	}
	if !res.Trace.Blocks[1].Omitted {
		t.Fatalf("second block should be omitted when budget exhausted: %+v", res.Trace.Blocks[1])
	}
	if !res.Trace.Blocks[2].Omitted {
		t.Fatalf("third block should be omitted when budget exhausted: %+v", res.Trace.Blocks[2])
	}
	// LLM 只收到截断后的块。
	if len(llm.Messages) != 1 || len(llm.Messages[0]) != 2 {
		t.Fatalf("unexpected messages: %+v", llm.Messages)
	}
	if !strings.HasPrefix(llm.Messages[0][0].Content, "甲") || strings.Contains(llm.Messages[0][0].Content, "乙") {
		t.Fatalf("unexpected context message: %q", llm.Messages[0][0].Content)
	}
}

func TestTurnEngineContextBudgetKeepsSmallBlocks(t *testing.T) {
	llm := &testkit.FakeLLM{Reply: "ok"}
	engine := kernel.NewTurnEngine(kernel.TurnOptions{
		LLM:              llm,
		MaxContextTokens: 10,
		Providers: []sdk.ContextProvider{
			&fixedProvider{id: "a", priority: 100, blocks: []sdk.ContextBlock{{Source: "a", Content: "短块"}}},
		},
		Decider: &fakeDecider{decision: sdk.Decision{Kind: sdk.DecisionReply}},
	})
	res, err := engine.Run(context.Background(), messageEvent())
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if len(res.Trace.Blocks) != 1 || res.Trace.Blocks[0].Omitted || res.Trace.Blocks[0].Truncated {
		t.Fatalf("small block should pass unchanged: %+v", res.Trace.Blocks)
	}
}

func TestTurnEnginePolicySilences(t *testing.T) {
	llm := &testkit.FakeLLM{Reply: "不应该调用"}
	sink := &testkit.FakeActionSink{}
	called := false
	engine := kernel.NewTurnEngine(kernel.TurnOptions{
		LLM:      llm,
		Actions:  sink,
		Policies: []sdk.Policy{&fakePolicy{err: errors.New("blocked")}},
		Decider:  &fakeDecider{decision: sdk.Decision{Kind: sdk.DecisionReply}, err: nil},
	})
	_ = called
	res, err := engine.Run(context.Background(), messageEvent())
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if res.Decision.Kind != sdk.DecisionSilent {
		t.Fatalf("expected silent, got %+v", res.Decision)
	}
	if len(sink.Actions) != 0 || llm.Calls != 0 {
		t.Fatalf("policy should prevent LLM/actions, calls=%d actions=%d", llm.Calls, len(sink.Actions))
	}
}

func TestSchedulerCloseUnblocksFullQueue(t *testing.T) {
	ctx := context.Background()
	release := make(chan struct{})
	started := make(chan struct{})
	var once sync.Once
	s := kernel.NewScheduler(ctx, 1, 1, func(ctx context.Context, ev sdk.Event) error {
		if string(ev.ID) == "block" {
			once.Do(func() { close(started) })
			<-release
		}
		return nil
	})

	conv := sdk.Conversation{ID: "qq:group:1"}
	if err := s.Submit(ctx, sdk.Event{ID: "block", Conversation: conv}); err != nil {
		t.Fatalf("submit block: %v", err)
	}
	<-started
	if err := s.Submit(ctx, sdk.Event{ID: "queued", Conversation: conv}); err != nil {
		t.Fatalf("submit queued: %v", err)
	}

	if err := s.Submit(ctx, sdk.Event{ID: "third", Conversation: conv}); !errors.Is(err, kernel.ErrBackpressure) {
		t.Fatalf("full queue should return ErrBackpressure, got %v", err)
	}

	closeCtx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- s.Close(closeCtx) }()

	close(release)
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("Close: %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("Close did not return after drain")
	}
}

type slowLLM struct{}

func (slowLLM) Chat(ctx context.Context, messages []sdk.Message) (string, error) {
	select {
	case <-time.After(2 * time.Second):
		return "late", nil
	case <-ctx.Done():
		return "", ctx.Err()
	}
}

func (slowLLM) Complete(ctx context.Context, messages []sdk.Message, tools []sdk.ToolDefinition) (sdk.Response, error) {
	reply, err := slowLLM{}.Chat(ctx, messages)
	return sdk.Response{Content: reply}, err
}

func TestTurnEngineLLMTimeout(t *testing.T) {
	engine := kernel.NewTurnEngine(kernel.TurnOptions{
		LLM:     slowLLM{},
		Decider: &fakeDecider{decision: sdk.Decision{Kind: sdk.DecisionReply, Reason: "test"}},
		Timeout: 30 * time.Millisecond,
	})
	start := time.Now()
	_, err := engine.Run(context.Background(), messageEvent())
	if err == nil {
		t.Fatal("expected LLM timeout error")
	}
	if time.Since(start) > time.Second {
		t.Fatalf("LLM timeout took too long: %s", time.Since(start))
	}
}

func TestTurnEngineTraceDecisionOnDeciderError(t *testing.T) {
	engine := kernel.NewTurnEngine(kernel.TurnOptions{
		Decider: &fakeDecider{err: errors.New("boom")},
	})
	res, err := engine.Run(context.Background(), messageEvent())
	if err == nil {
		t.Fatal("expected decider error")
	}
	if res.Decision.Kind != sdk.DecisionSilent || res.Trace.Decision.Kind != sdk.DecisionSilent {
		t.Fatalf("unexpected decision/trace: %+v %+v", res.Decision, res.Trace)
	}
}

func TestSchedulerReclaimsIdleQueues(t *testing.T) {
	done := make(chan struct{})
	s := kernel.NewSchedulerWithIdle(context.Background(), 1, 4, 50*time.Millisecond, func(ctx context.Context, ev sdk.Event) error {
		close(done)
		return nil
	})
	if err := s.Submit(context.Background(), sdk.Event{ID: "e", Conversation: sdk.Conversation{ID: "qq:group:1"}}); err != nil {
		t.Fatalf("submit: %v", err)
	}
	<-done
	deadline := time.Now().Add(2 * time.Second)
	for s.QueueCount() != 0 && time.Now().Before(deadline) {
		time.Sleep(20 * time.Millisecond)
	}
	if got := s.QueueCount(); got != 0 {
		t.Fatalf("idle queue not reclaimed, count=%d", got)
	}
	if err := s.Close(context.Background()); err != nil {
		t.Fatalf("Close: %v", err)
	}
}

func TestSchedulerSerializesSameConversation(t *testing.T) {
	ctx := context.Background()
	var mu sync.Mutex
	var order []string
	s := kernel.NewScheduler(ctx, 2, 8, func(ctx context.Context, ev sdk.Event) error {
		mu.Lock()
		order = append(order, string(ev.ID))
		mu.Unlock()
		time.Sleep(5 * time.Millisecond)
		return nil
	})
	for _, id := range []string{"1", "2", "3"} {
		if err := s.Submit(ctx, sdk.Event{ID: sdk.EventID(id), Conversation: sdk.Conversation{ID: "qq:group:1"}}); err != nil {
			t.Fatalf("Submit: %v", err)
		}
	}
	deadline := time.Now().Add(time.Second)
	for {
		mu.Lock()
		n := len(order)
		mu.Unlock()
		if n == 3 || time.Now().After(deadline) {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	if err := s.Close(context.Background()); err != nil {
		t.Fatalf("Close: %v", err)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(order) != 3 || order[0] != "1" || order[1] != "2" || order[2] != "3" {
		t.Fatalf("unexpected order: %v", order)
	}
}

func TestSchedulerRejectsAfterClose(t *testing.T) {
	s := kernel.NewScheduler(context.Background(), 1, 1, nil)
	if err := s.Close(context.Background()); err != nil {
		t.Fatalf("Close: %v", err)
	}
	if err := s.Submit(context.Background(), sdk.Event{Conversation: sdk.Conversation{ID: "x"}}); !errors.Is(err, kernel.ErrSchedulerClosed) {
		t.Fatalf("expected ErrSchedulerClosed, got %v", err)
	}
}

type fakeEmitter struct {
	mu     sync.Mutex
	events []sdk.Event
	delays []time.Duration
	err    error
}

func (f *fakeEmitter) Emit(ctx context.Context, ev sdk.Event) error {
	f.mu.Lock()
	f.events = append(f.events, ev)
	f.mu.Unlock()
	return f.err
}

func (f *fakeEmitter) EmitAfter(ctx context.Context, delay time.Duration, ev sdk.Event) error {
	f.mu.Lock()
	f.events = append(f.events, ev)
	f.delays = append(f.delays, delay)
	f.mu.Unlock()
	return f.err
}

type fakeKeyedEmitter struct {
	fakeEmitter
	mu         sync.Mutex
	keyedKeys  []string
	cancelKeys []string
}

func (f *fakeKeyedEmitter) EmitAfterKeyed(ctx context.Context, delay time.Duration, ev sdk.Event, cancelKey string) error {
	f.fakeEmitter.mu.Lock()
	f.fakeEmitter.events = append(f.fakeEmitter.events, ev)
	f.fakeEmitter.delays = append(f.fakeEmitter.delays, delay)
	f.fakeEmitter.mu.Unlock()
	f.mu.Lock()
	f.keyedKeys = append(f.keyedKeys, cancelKey)
	f.mu.Unlock()
	return f.err
}

func (f *fakeKeyedEmitter) CancelDeferred(cancelKey string) {
	f.mu.Lock()
	f.cancelKeys = append(f.cancelKeys, cancelKey)
	f.mu.Unlock()
}

func TestTurnEngineDefersEventWithEmitter(t *testing.T) {
	emitter := &fakeEmitter{}
	engine := kernel.NewTurnEngine(kernel.TurnOptions{
		LLM:     &testkit.FakeLLM{Reply: "不应该调用"},
		Emitter: emitter,
		Decider: &fakeDecider{decision: sdk.Decision{
			Kind:  sdk.DecisionDefer,
			Defer: &sdk.Deferral{After: 30 * time.Second, MaxAttempts: 1},
		}},
	})
	res, err := engine.Run(context.Background(), messageEvent())
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if res.Decision.Kind != sdk.DecisionDefer || len(res.Actions) != 0 {
		t.Fatalf("unexpected result: %+v", res)
	}
	if len(emitter.events) != 1 || emitter.delays[0] != 30*time.Second {
		t.Fatalf("expected delayed emit, events=%+v delays=%+v", emitter.events, emitter.delays)
	}
	next := emitter.events[0]
	if next.ID != "e1:defer:1" || next.Meta["defer_attempt"] != "1" || next.Meta["original_event_id"] != "e1" {
		t.Fatalf("unexpected deferred event: %+v", next)
	}
}

func TestTurnEngineDefersEventWithKeyedEmitter(t *testing.T) {
	emitter := &fakeKeyedEmitter{}
	engine := kernel.NewTurnEngine(kernel.TurnOptions{
		LLM:     &testkit.FakeLLM{Reply: "不应该调用"},
		Emitter: emitter,
		Decider: &fakeDecider{decision: sdk.Decision{
			Kind: sdk.DecisionDefer,
			Defer: &sdk.Deferral{
				After:       30 * time.Second,
				MaxAttempts: 3,
				CancelKey:   "attention:key",
			},
		}},
	})
	res, err := engine.Run(context.Background(), messageEvent())
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if res.Decision.Kind != sdk.DecisionDefer {
		t.Fatalf("unexpected decision: %+v", res.Decision)
	}
	if len(emitter.events) != 1 || emitter.delays[0] != 30*time.Second {
		t.Fatalf("expected one keyed delayed emit, events=%+v delays=%+v", emitter.events, emitter.delays)
	}
	if len(emitter.keyedKeys) != 1 || emitter.keyedKeys[0] != "attention:key" {
		t.Fatalf("unexpected keyed emit keys: %+v", emitter.keyedKeys)
	}
	next := emitter.events[0]
	if next.ID != "e1:defer:1" || next.Meta["defer_attempt"] != "1" ||
		next.Meta["original_event_id"] != "e1" || next.Meta["defer_cancel_key"] != "attention:key" {
		t.Fatalf("unexpected deferred event metadata: %+v", next)
	}
}

func TestTurnEngineCancelsDeferralsDeclaredByDecision(t *testing.T) {
	emitter := &fakeKeyedEmitter{}
	engine := kernel.NewTurnEngine(kernel.TurnOptions{
		LLM:     &testkit.FakeLLM{Reply: "不应该调用"},
		Emitter: emitter,
		Decider: &fakeDecider{decision: sdk.Decision{
			Kind:            sdk.DecisionObserve,
			Reason:          "hard_trigger",
			CancelDeferrals: []string{"attention:old", "", "attention:older"},
		}},
	})
	res, err := engine.Run(context.Background(), messageEvent())
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if res.Decision.Kind != sdk.DecisionObserve {
		t.Fatalf("unexpected decision: %+v", res.Decision)
	}
	emitter.mu.Lock()
	defer emitter.mu.Unlock()
	if len(emitter.cancelKeys) != 2 || emitter.cancelKeys[0] != "attention:old" || emitter.cancelKeys[1] != "attention:older" {
		t.Fatalf("unexpected canceled keys: %+v", emitter.cancelKeys)
	}
}

func TestTurnEngineDeferMaxAttemptsObserves(t *testing.T) {
	emitter := &fakeEmitter{}
	attention := &sdk.TraceAttention{PolicyVersion: 2, Mode: "active", FinalDecision: sdk.DecisionDefer, FinalReason: "cooldown"}
	engine := kernel.NewTurnEngine(kernel.TurnOptions{
		LLM:     &testkit.FakeLLM{Reply: "不应该调用"},
		Emitter: emitter,
		Hooks: []sdk.TurnHook{turnHookFuncs{before: func(ctx context.Context, turn *sdk.Turn) error {
			turn.Trace.Attention = attention
			return nil
		}}},
		Decider: &fakeDecider{decision: sdk.Decision{
			Kind:  sdk.DecisionDefer,
			Defer: &sdk.Deferral{After: time.Second, MaxAttempts: 1, CancelKey: "attention:key"},
		}},
	})
	ev := messageEvent()
	ev.Meta["defer_attempt"] = "1"
	res, err := engine.Run(context.Background(), ev)
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if res.Decision.Kind != sdk.DecisionObserve || res.Decision.Reason != "defer_max_attempts" {
		t.Fatalf("unexpected decision: %+v", res.Decision)
	}
	if len(emitter.events) != 0 {
		t.Fatalf("max attempts should stop re-emitting: %+v", emitter.events)
	}
	if res.Trace == nil || res.Trace.Decision.Kind != sdk.DecisionObserve || res.Trace.Decision.Reason != "defer_max_attempts" {
		t.Fatalf("trace decision not synchronized: %+v", res.Trace)
	}
	if res.Trace.Attention == nil || res.Trace.Attention.FinalDecision != sdk.DecisionObserve || res.Trace.Attention.FinalReason != "defer_max_attempts" {
		t.Fatalf("attention snapshot not synchronized: %+v", res.Trace.Attention)
	}
}

func TestTurnEngineDeferWithoutEmitterObserves(t *testing.T) {
	engine := kernel.NewTurnEngine(kernel.TurnOptions{
		LLM:     &testkit.FakeLLM{Reply: "ok"},
		Decider: &fakeDecider{decision: sdk.Decision{Kind: sdk.DecisionDefer, Defer: &sdk.Deferral{After: time.Second}}},
	})
	res, err := engine.Run(context.Background(), messageEvent())
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if res.Decision.Kind != sdk.DecisionObserve || res.Decision.Reason != "defer_unavailable" {
		t.Fatalf("unexpected decision: %+v", res.Decision)
	}
}

type sanitizingOutput struct {
	blocked string
}

func (s sanitizingOutput) CheckOutput(ctx context.Context, t *sdk.Turn, reply string) error {
	if strings.Contains(reply, s.blocked) {
		return errors.New("blocked output")
	}
	return nil
}

func (s sanitizingOutput) SanitizeOutput(ctx context.Context, t *sdk.Turn, reply string) (string, error) {
	out := strings.ReplaceAll(reply, s.blocked, "***")
	if out == reply || strings.Trim(out, "* ") == "" {
		return "", errors.New("cannot sanitize")
	}
	return out, nil
}

func TestTurnEngineOutputPolicySanitizes(t *testing.T) {
	sink := &testkit.FakeActionSink{}
	engine := kernel.NewTurnEngine(kernel.TurnOptions{
		LLM:            &testkit.FakeLLM{Reply: "这里有广告内容"},
		Actions:        sink,
		OutputPolicies: []sdk.OutputPolicy{sanitizingOutput{blocked: "广告"}},
		Decider:        &fakeDecider{decision: sdk.Decision{Kind: sdk.DecisionReply}},
	})
	res, err := engine.Run(context.Background(), messageEvent())
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if res.Decision.Kind != sdk.DecisionReply || len(res.Actions) != 1 {
		t.Fatalf("sanitized reply should still send: %+v", res)
	}
	if got := res.Actions[0].Parts[0].Text; got != "这里有***内容" {
		t.Fatalf("unexpected sanitized text: %q", got)
	}
}

type badOnlyOutput struct{}

func (badOnlyOutput) CheckOutput(ctx context.Context, t *sdk.Turn, reply string) error {
	if reply == "bad" {
		return errors.New("blocked output")
	}
	return nil
}

func TestTurnEngineOutputPolicyRewritesWithLLM(t *testing.T) {
	llm := &rewriteLLM{rewrite: "换个说法"}
	sink := &testkit.FakeActionSink{}
	engine := kernel.NewTurnEngine(kernel.TurnOptions{
		LLM:            llm,
		Actions:        sink,
		OutputPolicies: []sdk.OutputPolicy{badOnlyOutput{}},
		Decider:        &fakeDecider{decision: sdk.Decision{Kind: sdk.DecisionReply}},
	})
	res, err := engine.Run(context.Background(), messageEvent())
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if res.Decision.Kind != sdk.DecisionReply || len(res.Actions) != 1 {
		t.Fatalf("rewritten reply should be sent: %+v", res)
	}
	if got := res.Actions[0].Parts[0].Text; got != "换个说法" {
		t.Fatalf("unexpected rewritten text: %q", got)
	}
	if !llm.called {
		t.Fatal("expected LLM rewrite call")
	}
}

type rewriteLLM struct {
	called  bool
	rewrite string
}

func (l *rewriteLLM) Chat(ctx context.Context, messages []sdk.Message) (string, error) {
	l.called = true
	return l.rewrite, nil
}

func (l *rewriteLLM) Complete(ctx context.Context, messages []sdk.Message, tools []sdk.ToolDefinition) (sdk.Response, error) {
	return sdk.Response{Content: "bad"}, nil
}
