package local_test

import (
	"bytes"
	"context"
	"io"
	"strings"
	"testing"
	"time"

	"icarosu/bundles/standard"
	"icarosu/internal/kernel"
	"icarosu/internal/plugins/adapter/local"
	"icarosu/internal/sdk"
	"icarosu/internal/sdk/testkit"
)

func TestLocalDirectLoopReplies(t *testing.T) {
	in, writer := io.Pipe()
	var out bytes.Buffer
	p := local.NewWithIO(in, &out, nil)

	k := kernel.New(kernel.Options{LLM: &testkit.FakeLLM{Reply: "本地回复"}})
	plugins := append(standard.Plugins(), p)
	if err := k.Register(plugins...); err != nil {
		t.Fatalf("Register: %v", err)
	}
	if err := k.Start(context.Background()); err != nil {
		t.Fatalf("Start: %v", err)
	}
	defer func() { _ = k.Stop(context.Background()) }()

	if _, err := io.WriteString(writer, "你好\n"); err != nil {
		t.Fatalf("write: %v", err)
	}
	_ = writer.Close()

	select {
	case <-p.Done():
	case <-time.After(2 * time.Second):
		t.Fatal("local loop did not observe EOF")
	}
	// 等待调度器排空并发送回复。
	if err := k.Stop(context.Background()); err != nil {
		t.Fatalf("Stop: %v", err)
	}
	if got := strings.TrimSpace(out.String()); got != "本地回复" {
		t.Fatalf("unexpected local output: %q", got)
	}
}

func TestLocalEventIsAddressed(t *testing.T) {
	p := local.NewWithIO(strings.NewReader(""), io.Discard, nil)
	if p.ID() != "adapter.local" {
		t.Fatalf("unexpected id: %q", p.ID())
	}
	ev := p.Event("hi")
	if ev.Conversation.AdapterID != "local" || ev.Self != "local:self" {
		t.Fatalf("unexpected event: %+v", ev)
	}
	if len(ev.Mentions) != 0 {
		t.Fatalf("local event should not fake an @ mention: %+v", ev.Mentions)
	}
	if ev.Conversation.Kind != "local" {
		t.Fatalf("unexpected conversation kind: %q", ev.Conversation.Kind)
	}
	if p.Adapter().ID() != "local" {
		t.Fatalf("adapter id should be local, got %q", p.Adapter().ID())
	}
}

func TestLocalMultiTurnKeepsHistory(t *testing.T) {
	llm := &testkit.FakeLLM{Reply: "本地回复"}
	var out bytes.Buffer
	p := local.NewWithIO(strings.NewReader("第一句\n第二句\n"), &out, nil)
	k := kernel.New(kernel.Options{LLM: llm})
	if err := k.Register(append(standard.Plugins(), p)...); err != nil {
		t.Fatalf("Register: %v", err)
	}
	if err := k.Start(context.Background()); err != nil {
		t.Fatalf("Start: %v", err)
	}
	select {
	case <-p.Done():
	case <-time.After(2 * time.Second):
		t.Fatal("local loop did not finish input")
	}
	if err := k.Stop(context.Background()); err != nil {
		t.Fatalf("Stop: %v", err)
	}
	if llm.Calls != 2 {
		t.Fatalf("expected 2 LLM calls, got %d", llm.Calls)
	}
	if len(llm.Messages) != 2 {
		t.Fatalf("expected 2 message snapshots, got %d", len(llm.Messages))
	}
	second := llm.Messages[1]
	var history string
	for _, msg := range second {
		if msg.Role == "system" {
			history += msg.Content + "\n"
		}
	}
	if !strings.Contains(history, "本地用户: 第一句") || !strings.Contains(history, "助手: 本地回复") {
		t.Fatalf("second turn should see previous user and assistant messages, got %q", history)
	}
	last := second[len(second)-1]
	if last.Role != "user" || last.Content != "第二句" {
		t.Fatalf("unexpected final user message: %+v", last)
	}
}

func TestLocalCommandsAndClear(t *testing.T) {
	var out bytes.Buffer
	p := local.NewWithIO(strings.NewReader("/help\n/clear\n/exit\n"), &out, nil)
	if err := p.Adapter().Start(context.Background(), func(ctx context.Context, ev sdk.Event) {}); err != nil {
		t.Fatalf("Start: %v", err)
	}
	select {
	case <-p.Done():
	case <-time.After(2 * time.Second):
		t.Fatal("local loop did not exit on /exit")
	}
	got := out.String()
	if !strings.Contains(got, "本地命令") {
		t.Fatalf("missing help output: %q", got)
	}
	if !strings.Contains(got, "已清空当前会话上下文") {
		t.Fatalf("missing clear output: %q", got)
	}
	if id := p.Event("hi").Conversation.ID; id == local.ConvID {
		t.Fatalf("clear should switch to a new conversation id, got %q", id)
	}
}
