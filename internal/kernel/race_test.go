package kernel_test

import (
	"context"
	"sync/atomic"
	"testing"

	"icarosu/internal/kernel"
	"icarosu/internal/sdk"
)

type racePlugin struct {
	id    string
	state atomic.Int32
}

func (p *racePlugin) ID() string                            { return p.id }
func (p *racePlugin) Start(ctx context.Context) error       { p.state.Add(1); return nil }
func (p *racePlugin) Stop(ctx context.Context) error        { p.state.Add(1); return nil }
func (p *racePlugin) Health(ctx context.Context) sdk.Health { return sdk.Healthy() }

func TestKernelAdminViewConcurrentReads(t *testing.T) {
	k := kernel.New(kernel.Options{})
	if err := k.Register(&racePlugin{id: "tool.race"}); err != nil {
		t.Fatalf("Register: %v", err)
	}
	if err := k.Start(context.Background()); err != nil {
		t.Fatalf("Start: %v", err)
	}
	defer func() { _ = k.Stop(context.Background()) }()

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan struct{})
	go func() {
		defer close(done)
		for i := 0; i < 50; i++ {
			_ = k.Health(ctx)
			_ = k.PluginStatuses()
			_ = k.Plugins()
			_ = k.RecentTraces(10)
			_ = k.Metrics()
		}
	}()
	<-done
}
