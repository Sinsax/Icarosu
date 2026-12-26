package timeplugin_test

import (
	"context"
	"strings"
	"testing"
	"time"

	"icarosu/internal/kernel"
	timeplugin "icarosu/internal/plugins/tool/time"
	"icarosu/internal/sdk"
	"icarosu/internal/sdk/testkit"
)

func TestTimeTool(t *testing.T) {
	p := timeplugin.NewWithClock(testkit.NewFakeClock(time.Date(2026, 10, 25, 22, 30, 0, 0, time.UTC)))
	if p.ID() != "tool.time" {
		t.Fatalf("unexpected id: %q", p.ID())
	}
	tools := p.(sdk.ToolProvider).Tools()
	if len(tools) != 1 {
		t.Fatalf("expected 1 tool, got %d", len(tools))
	}
	res, err := tools[0].Execute(context.Background(), sdk.ToolCall{Name: "time_now"})
	if err != nil {
		t.Fatalf("Execute: %v", err)
	}
	if !strings.Contains(res.Text, "2026-10-25") {
		t.Fatalf("unexpected result: %q", res.Text)
	}
}

func TestKernelBootsTimePlugin(t *testing.T) {
	k := kernel.New(kernel.Options{})
	if err := k.Register(timeplugin.New()); err != nil {
		t.Fatalf("Register: %v", err)
	}
	if err := k.Start(context.Background()); err != nil {
		t.Fatalf("Start: %v", err)
	}
	if err := k.Stop(context.Background()); err != nil {
		t.Fatalf("Stop: %v", err)
	}
}
