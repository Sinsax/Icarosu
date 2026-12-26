package kernel_test

import (
	"context"
	"errors"
	"testing"

	"icarosu/internal/kernel"
	"icarosu/internal/sdk"
)

type fakePlugin struct {
	id       string
	order    *[]string
	name     string
	startErr error
}

func (p *fakePlugin) ID() string { return p.id }

func (p *fakePlugin) Start(ctx context.Context) error {
	*p.order = append(*p.order, "start:"+p.name)
	return p.startErr
}

func (p *fakePlugin) Stop(ctx context.Context) error {
	*p.order = append(*p.order, "stop:"+p.name)
	return nil
}

func TestKernelLifecycleOrder(t *testing.T) {
	var order []string
	k := kernel.New(kernel.Options{})
	err := k.Register(
		&fakePlugin{id: "tool.a", order: &order, name: "a"},
		&fakePlugin{id: "tool.b", order: &order, name: "b"},
	)
	if err != nil {
		t.Fatalf("Register: %v", err)
	}
	if err := k.Start(context.Background()); err != nil {
		t.Fatalf("Start: %v", err)
	}
	if err := k.Stop(context.Background()); err != nil {
		t.Fatalf("Stop: %v", err)
	}

	want := []string{"start:a", "start:b", "stop:b", "stop:a"}
	if len(order) != len(want) {
		t.Fatalf("unexpected order: %v", order)
	}
	for i := range want {
		if order[i] != want[i] {
			t.Fatalf("order[%d] = %q, want %q (all: %v)", i, order[i], want[i], order)
		}
	}
}

func TestKernelDuplicateID(t *testing.T) {
	k := kernel.New(kernel.Options{})
	_ = k.Register(&fakePlugin{id: "tool.a", order: new([]string), name: "a"})
	if err := k.Register(&fakePlugin{id: "tool.a", order: new([]string), name: "b"}); err == nil {
		t.Fatal("expected duplicate plugin id error")
	}
}

func TestKernelStartFailureRollsBack(t *testing.T) {
	var order []string
	k := kernel.New(kernel.Options{})
	_ = k.Register(
		&fakePlugin{id: "tool.a", order: &order, name: "a"},
		&fakePlugin{id: "tool.b", order: &order, name: "b", startErr: errors.New("boom")},
	)
	if err := k.Start(context.Background()); err == nil {
		t.Fatal("expected start failure")
	}
	foundStop := false
	for _, o := range order {
		if o == "stop:a" {
			foundStop = true
		}
	}
	if !foundStop {
		t.Fatalf("started plugin should be stopped on failure: %v", order)
	}
}

type duplicateDecider struct{}

func (duplicateDecider) ID() string { return "decider.x" }
func (duplicateDecider) Decide(ctx context.Context, t *sdk.Turn) (sdk.Decision, error) {
	return sdk.Decision{Kind: sdk.DecisionObserve}, nil
}

type duplicateDecider2 struct{ duplicateDecider }

func (duplicateDecider2) ID() string { return "decider.y" }

func TestKernelDuplicateSingletonRejected(t *testing.T) {
	k := kernel.New(kernel.Options{})
	if err := k.Register(duplicateDecider{}, duplicateDecider2{}); err == nil {
		t.Fatal("expected duplicate decider error")
	}
}
