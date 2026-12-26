package respond_test

import (
	"context"
	"strings"
	"testing"
	"time"

	"icarosu/internal/plugins/drive/respond"
	"icarosu/internal/sdk"
)

type fakeEmitter struct {
	events chan sdk.Event
}

func (f *fakeEmitter) Emit(ctx context.Context, ev sdk.Event) error {
	f.events <- ev
	return nil
}
func (f *fakeEmitter) EmitAfter(ctx context.Context, delay time.Duration, ev sdk.Event) error {
	return nil
}

type fakeAgent struct {
	reqs chan sdk.AgentRequest
}

func (f *fakeAgent) Go(ctx context.Context, req sdk.AgentRequest, done func(sdk.AgentResult)) func() {
	f.reqs <- req
	go func() { done(sdk.AgentResult{Text: "深度答案"}) }()
	return func() {}
}

func TestStallThenAgentResult(t *testing.T) {
	agent := &fakeAgent{reqs: make(chan sdk.AgentRequest, 1)}
	emitter := &fakeEmitter{events: make(chan sdk.Event, 1)}
	p := respond.NewWithDeps(respond.Config{StallEnabled: true, MinRunes: 5, StallReply: "等我想想"}, agent, emitter, nil)

	turn := &sdk.Turn{
		ID: "t1",
		Event: sdk.Event{
			Kind:         "message.created",
			Conversation: sdk.Conversation{ID: "qq:group:1", Kind: "group"},
			Actor:        sdk.Actor{ID: "qq:user:200"},
			Self:         "qq:user:1",
			Parts:        []sdk.Part{{Type: sdk.PartText, Text: "这是一个很长很难的问题需要认真思考"}},
		},
	}
	reply, err := p.(sdk.Responder).Respond(context.Background(), turn)
	if err != nil {
		t.Fatalf("Respond: %v", err)
	}
	if reply != "等我想想" {
		t.Fatalf("expected stall reply, got %q", reply)
	}
	select {
	case req := <-agent.reqs:
		if req.Name != "deep_reply" || req.CancelKey != "qq:group:1" {
			t.Fatalf("unexpected request: %+v", req)
		}
	case <-time.After(time.Second):
		t.Fatal("deep task not started")
	}
	select {
	case ev := <-emitter.events:
		if ev.Kind != "agent.result" || !strings.Contains(ev.Parts[0].Text, "深度答案") {
			t.Fatalf("unexpected emitted event: %+v", ev)
		}
		if ev.Conversation.ID != "qq:group:1" || ev.Self != "qq:user:1" {
			t.Fatalf("event not self-contained: %+v", ev)
		}
		if ev.Meta["parent_turn"] != "t1" || ev.Meta["agent"] != "deep_reply" || ev.Meta["gen"] == "" {
			t.Fatalf("missing event meta: %+v", ev.Meta)
		}
	case <-time.After(time.Second):
		t.Fatal("agent.result not emitted")
	}
}

func TestAgentResultPassThrough(t *testing.T) {
	p := respond.NewWithDeps(respond.Config{}, nil, nil, nil)
	reply, err := p.(sdk.Responder).Respond(context.Background(), &sdk.Turn{
		Event: sdk.Event{Kind: "agent.result", Parts: []sdk.Part{{Type: sdk.PartText, Text: "后台结果"}}},
	})
	if err != nil || reply != "后台结果" {
		t.Fatalf("agent.result should pass through: %q %v", reply, err)
	}
}

func TestShortMessageFallsBack(t *testing.T) {
	agent := &fakeAgent{reqs: make(chan sdk.AgentRequest, 1)}
	emitter := &fakeEmitter{events: make(chan sdk.Event, 1)}
	p := respond.NewWithDeps(respond.Config{StallEnabled: true, MinRunes: 40}, agent, emitter, nil)
	_, err := p.(sdk.Responder).Respond(context.Background(), &sdk.Turn{
		Event: sdk.Event{Kind: "message.created", Parts: []sdk.Part{{Type: sdk.PartText, Text: "嗯"}}},
	})
	if err != sdk.ErrResponderFallback {
		t.Fatalf("expected fallback, got %v", err)
	}
}

type blockingAgent struct {
	reqs chan pendingReq
}

type pendingReq struct {
	req  sdk.AgentRequest
	done func(sdk.AgentResult)
}

func (b *blockingAgent) Go(ctx context.Context, req sdk.AgentRequest, done func(sdk.AgentResult)) func() {
	b.reqs <- pendingReq{req: req, done: done}
	return func() {}
}

func TestGenerationDropsStaleResult(t *testing.T) {
	agent := &blockingAgent{reqs: make(chan pendingReq, 2)}
	emitter := &fakeEmitter{events: make(chan sdk.Event, 2)}
	p := respond.NewWithDeps(respond.Config{StallEnabled: true, MinRunes: 1}, agent, emitter, nil)
	conv := sdk.Conversation{ID: "qq:group:1"}
	ev := sdk.Event{Kind: "message.created", Conversation: conv, Self: "qq:user:1",
		Parts: []sdk.Part{{Type: sdk.PartText, Text: "第一条长消息"}}}
	_, _ = p.(sdk.Responder).Respond(context.Background(), &sdk.Turn{ID: "t1", Event: ev})
	first := <-agent.reqs
	// 第二条消息使 generation 递增。
	_, _ = p.(sdk.Responder).Respond(context.Background(), &sdk.Turn{ID: "t2", Event: ev})
	second := <-agent.reqs
	// 第一条任务迟到完成，应被丢弃。
	first.done(sdk.AgentResult{Text: "旧结果"})
	select {
	case ev := <-emitter.events:
		t.Fatalf("stale result should be dropped, got %+v", ev)
	case <-time.After(100 * time.Millisecond):
	}
	// 第二条任务完成，应被投递。
	second.done(sdk.AgentResult{Text: "新结果"})
	select {
	case ev := <-emitter.events:
		if ev.Kind != "agent.result" || !strings.Contains(ev.Parts[0].Text, "新结果") {
			t.Fatalf("unexpected event: %+v", ev)
		}
	case <-time.After(time.Second):
		t.Fatal("current generation result not emitted")
	}
}
