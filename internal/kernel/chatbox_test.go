package kernel_test

import (
	"context"
	"testing"

	"icarosu/internal/kernel"
	"icarosu/internal/sdk"
	"icarosu/internal/sdk/testkit"
)

type plainAdapter struct {
	sent []sdk.Action
}

func (a *plainAdapter) ID() string { return "plain" }
func (a *plainAdapter) Start(ctx context.Context, emit sdk.EmitFunc) error {
	return nil
}
func (a *plainAdapter) Send(ctx context.Context, action sdk.Action) error {
	a.sent = append(a.sent, action)
	return nil
}
func (a *plainAdapter) Close() error           { return nil }
func (a *plainAdapter) Capabilities() []string { return []string{"text"} }

type plainAdapterPlugin struct{ adapter *plainAdapter }

func (p *plainAdapterPlugin) ID() string           { return "adapter.plain" }
func (p *plainAdapterPlugin) Adapter() sdk.Adapter { return p.adapter }

func TestEmptyKernelChatboxBaseline(t *testing.T) {
	adapter := &plainAdapter{}
	k := kernel.New(kernel.Options{LLM: &testkit.FakeLLM{Reply: "在的"}})
	if err := k.Register(&plainAdapterPlugin{adapter: adapter}); err != nil {
		t.Fatalf("Register: %v", err)
	}
	if err := k.Start(context.Background()); err != nil {
		t.Fatalf("Start: %v", err)
	}
	defer func() { _ = k.Stop(context.Background()) }()

	// 私聊：无 persona/decider/renderer，仍应回复。
	res, err := k.HandleEvent(context.Background(), sdk.Event{
		ID:           "e1",
		Kind:         "message.created",
		Conversation: sdk.Conversation{ID: "qq:private:200", AdapterID: "plain", Kind: "private"},
		Actor:        sdk.Actor{ID: "qq:user:200"},
		Self:         "qq:user:1",
		Parts:        []sdk.Part{{Type: sdk.PartText, Text: "在吗"}},
	})
	if err != nil {
		t.Fatalf("HandleEvent: %v", err)
	}
	if res.Decision.Kind != sdk.DecisionReply || len(res.Actions) != 1 {
		t.Fatalf("expected chatbox reply, got %+v", res)
	}

	// 群聊未 @：默认 observe，不回复。
	res, err = k.HandleEvent(context.Background(), sdk.Event{
		ID:           "e2",
		Kind:         "message.created",
		Conversation: sdk.Conversation{ID: "qq:group:100", AdapterID: "plain", Kind: "group"},
		Actor:        sdk.Actor{ID: "qq:user:200"},
		Self:         "qq:user:1",
		Parts:        []sdk.Part{{Type: sdk.PartText, Text: "路过"}},
	})
	if err != nil {
		t.Fatalf("HandleEvent: %v", err)
	}
	if res.Decision.Kind != sdk.DecisionObserve || len(res.Actions) != 0 {
		t.Fatalf("group message without mention should be observed, got %+v", res)
	}
}

func TestLocalConversationRepliesByDefault(t *testing.T) {
	llm := &testkit.FakeLLM{Reply: "本地在的"}
	k := kernel.New(kernel.Options{LLM: llm})
	if err := k.Start(context.Background()); err != nil {
		t.Fatalf("Start: %v", err)
	}
	defer func() { _ = k.Stop(context.Background()) }()
	res, err := k.HandleEvent(context.Background(), sdk.Event{
		ID:           "e1",
		Kind:         "message.created",
		Conversation: sdk.Conversation{ID: "local:main", AdapterID: "local", Kind: "local"},
		Actor:        sdk.Actor{ID: "local:user"},
		Self:         "local:self",
		Parts:        []sdk.Part{{Type: sdk.PartText, Text: "hi"}},
	})
	if err != nil {
		t.Fatalf("HandleEvent: %v", err)
	}
	if res.Decision.Kind != sdk.DecisionReply || res.Decision.Reason != "local" {
		t.Fatalf("local conversation should reply by default, got %+v", res.Decision)
	}
	if len(res.Actions) != 1 || res.Actions[0].Parts[0].Text != "本地在的" {
		t.Fatalf("unexpected actions: %+v", res.Actions)
	}
}

func TestNoPersonaStillRepliesWithoutSystemMessage(t *testing.T) {
	llm := &testkit.FakeLLM{Reply: "嗯"}
	k := kernel.New(kernel.Options{LLM: llm})
	if err := k.Start(context.Background()); err != nil {
		t.Fatalf("Start: %v", err)
	}
	defer func() { _ = k.Stop(context.Background()) }()
	res, err := k.HandleEvent(context.Background(), sdk.Event{
		ID:           "e1",
		Kind:         "message.created",
		Conversation: sdk.Conversation{ID: "qq:private:1", Kind: "private"},
		Actor:        sdk.Actor{ID: "qq:user:1"},
		Self:         "qq:user:2",
		Parts:        []sdk.Part{{Type: sdk.PartText, Text: "hi"}},
	})
	if err != nil {
		t.Fatalf("HandleEvent: %v", err)
	}
	if res.Decision.Kind != sdk.DecisionReply {
		t.Fatalf("expected reply without persona, got %+v", res)
	}
	if len(llm.Messages) == 0 || len(llm.Messages[0]) != 1 || llm.Messages[0][0].Role != "user" {
		t.Fatalf("expected only user message without persona, got %+v", llm.Messages)
	}
}
