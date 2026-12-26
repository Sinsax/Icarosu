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

func TestAgentResultReinjected(t *testing.T) {
	llm := &testkit.FakeLLM{Reply: "深度答案"}
	k := kernel.New(kernel.Options{LLM: llm})
	if err := k.Start(context.Background()); err != nil {
		t.Fatalf("Start: %v", err)
	}
	defer func() { _ = k.Stop(context.Background()) }()

	done := make(chan sdk.AgentResult, 1)
	k.Agent().Go(context.Background(), sdk.AgentRequest{
		Name:         "deep_reply",
		Conversation: sdk.Conversation{ID: "qq:group:100", Kind: "group", AdapterID: "onebot"},
		Actor:        sdk.Actor{ID: "qq:user:200"},
		ParentTurn:   "t_parent",
		Messages:     []sdk.Message{{Role: "user", Content: "深度问题"}},
	}, func(res sdk.AgentResult) {
		done <- res
	})

	select {
	case res := <-done:
		if res.Err != nil || res.Text != "深度答案" {
			t.Fatalf("unexpected agent result: %+v", res)
		}
		if res.Trace.JobName != "deep_reply" || res.Trace.ParentTurnID != "t_parent" {
			t.Fatalf("agent trace missing linkage: %+v", res.Trace)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("agent task did not finish")
	}

	// 子 Agent 的 Trace 应进入 RecentTraces。
	found := false
	for _, tr := range k.RecentTraces(10) {
		if tr.JobName == "deep_reply" && tr.ParentTurnID == "t_parent" {
			found = true
		}
	}
	if !found {
		t.Fatalf("agent trace not recorded: %+v", k.RecentTraces(10))
	}
}

func TestAgentCancelKeyReplacesOldTask(t *testing.T) {
	release := make(chan struct{})
	firstDone := make(chan struct{})
	secondDone := make(chan struct{})

	slow := &blockingLLM{release: release}
	k := kernel.New(kernel.Options{LLM: slow})
	if err := k.Start(context.Background()); err != nil {
		t.Fatalf("Start: %v", err)
	}
	defer func() { _ = k.Stop(context.Background()) }()

	req := sdk.AgentRequest{
		Name:         "deep_reply",
		Conversation: sdk.Conversation{ID: "qq:group:1"},
		CancelKey:    "same",
		Messages:     []sdk.Message{{Role: "user", Content: "hi"}},
	}
	k.Agent().Go(context.Background(), req, func(res sdk.AgentResult) {
		select {
		case <-firstDone:
		default:
			close(firstDone)
		}
	})
	time.Sleep(10 * time.Millisecond)
	// 同 CancelKey 的新任务会取消旧任务。
	k.Agent().Go(context.Background(), req, func(res sdk.AgentResult) {
		close(secondDone)
	})
	close(release)

	select {
	case <-secondDone:
	case <-time.After(2 * time.Second):
		t.Fatal("second task did not complete")
	}
}

type blockingLLM struct {
	release chan struct{}
}

func (b *blockingLLM) Chat(ctx context.Context, messages []sdk.Message) (string, error) {
	select {
	case <-b.release:
		return "ok", nil
	case <-ctx.Done():
		return "", ctx.Err()
	}
}

func (b *blockingLLM) Complete(ctx context.Context, messages []sdk.Message, tools []sdk.ToolDefinition) (sdk.Response, error) {
	reply, err := b.Chat(ctx, messages)
	return sdk.Response{Content: reply}, err
}

type stallResponder struct{}

func (stallResponder) ID() string { return "drive.respond.test" }
func (stallResponder) Respond(ctx context.Context, turn *sdk.Turn) (string, error) {
	if turn.Event.Kind == "agent.result" {
		return eventTextOf(turn.Event), nil
	}
	return "等我想想", nil
}

func eventTextOf(ev sdk.Event) string {
	var b strings.Builder
	for _, p := range ev.Parts {
		if p.Type == sdk.PartText {
			b.WriteString(p.Text)
		}
	}
	return b.String()
}

func TestResponderUsedForReply(t *testing.T) {
	llm := &testkit.FakeLLM{Reply: "默认回复"}
	k := kernel.New(kernel.Options{LLM: llm})
	if err := k.Register(stallResponder{}); err != nil {
		t.Fatalf("Register: %v", err)
	}
	if err := k.Start(context.Background()); err != nil {
		t.Fatalf("Start: %v", err)
	}
	defer func() { _ = k.Stop(context.Background()) }()

	res, err := k.HandleEvent(context.Background(), sdk.Event{
		ID:           "e1",
		Kind:         "message.created",
		Conversation: sdk.Conversation{ID: "qq:group:100", AdapterID: "onebot", Kind: "group"},
		Actor:        sdk.Actor{ID: "qq:user:200"},
		Self:         "qq:user:1",
		Mentions:     []sdk.ActorID{"qq:user:1"},
		Parts:        []sdk.Part{{Type: sdk.PartText, Text: "在吗"}},
	})
	if err != nil {
		t.Fatalf("HandleEvent: %v", err)
	}
	if len(res.Actions) != 1 || res.Actions[0].Parts[0].Text != "等我想想" {
		t.Fatalf("responder reply not used: %+v", res.Actions)
	}
}

func TestAgentStopCancelsAndWaits(t *testing.T) {
	release := make(chan struct{})
	started := make(chan struct{})
	var once sync.Once
	slow := &blockingLLM{release: release}
	k := kernel.New(kernel.Options{LLM: slow})
	if err := k.Start(context.Background()); err != nil {
		t.Fatalf("Start: %v", err)
	}
	k.Agent().Go(context.Background(), sdk.AgentRequest{
		Name:         "slow",
		Conversation: sdk.Conversation{ID: "qq:group:1"},
		Messages:     []sdk.Message{{Role: "user", Content: "slow"}},
	}, func(res sdk.AgentResult) {
		once.Do(func() { close(started) })
	})
	time.Sleep(20 * time.Millisecond)

	stopCtx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- k.Stop(stopCtx) }()
	select {
	case err := <-done:
		if err != nil && !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("Stop: %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("Stop did not return")
	}
	close(release)
}

func TestGenericRunnerRunsJobAndCancelKeyReplaces(t *testing.T) {
	k := kernel.New(kernel.Options{})
	if err := k.Start(context.Background()); err != nil {
		t.Fatalf("Start: %v", err)
	}
	defer func() { _ = k.Stop(context.Background()) }()

	done := make(chan string, 1)
	k.Runner().Go(context.Background(), sdk.Job{Name: "ping", CancelKey: "k"}, func(ctx context.Context) error {
		done <- "ran"
		return nil
	})
	select {
	case got := <-done:
		if got != "ran" {
			t.Fatalf("unexpected job output: %q", got)
		}
	case <-time.After(time.Second):
		t.Fatal("generic runner job did not run")
	}

	// 同 CancelKey 的新任务取消旧任务。
	cancelled := make(chan struct{})
	started := make(chan struct{})
	release := make(chan struct{})
	k.Runner().Go(context.Background(), sdk.Job{Name: "old", CancelKey: "same"}, func(ctx context.Context) error {
		close(started)
		select {
		case <-ctx.Done():
			close(cancelled)
		case <-release:
		}
		return nil
	})
	<-started
	k.Runner().Go(context.Background(), sdk.Job{Name: "new", CancelKey: "same"}, func(ctx context.Context) error {
		return nil
	})
	select {
	case <-cancelled:
	case <-time.After(time.Second):
		t.Fatal("old job was not cancelled by same CancelKey")
	}
	close(release)
}

func TestGenericRunnerDeadlineAndStopWaits(t *testing.T) {
	k := kernel.New(kernel.Options{})
	if err := k.Start(context.Background()); err != nil {
		t.Fatalf("Start: %v", err)
	}

	timedOut := make(chan struct{})
	k.Runner().Go(context.Background(), sdk.Job{Name: "deadline", Deadline: 20 * time.Millisecond}, func(ctx context.Context) error {
		<-ctx.Done()
		close(timedOut)
		return ctx.Err()
	})
	select {
	case <-timedOut:
	case <-time.After(time.Second):
		t.Fatal("job deadline did not cancel job")
	}

	stopped := make(chan struct{})
	k.Runner().Go(context.Background(), sdk.Job{Name: "blocking"}, func(ctx context.Context) error {
		<-ctx.Done()
		close(stopped)
		return ctx.Err()
	})
	time.Sleep(10 * time.Millisecond)
	if err := k.Stop(context.Background()); err != nil {
		t.Fatalf("Stop: %v", err)
	}
	select {
	case <-stopped:
	default:
		t.Fatal("Stop should wait for cancelled jobs")
	}
}
