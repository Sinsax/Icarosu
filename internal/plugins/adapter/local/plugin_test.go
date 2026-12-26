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
