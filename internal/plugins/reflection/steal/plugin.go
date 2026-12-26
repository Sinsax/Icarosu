package steal

import (
	"context"
	"log/slog"
	"math/rand"
	"sync"
	"time"

	"icarosu/internal/plugins/reflection/internal/async"
	"icarosu/internal/sdk"
)

type Config struct {
	Probability float64 `json:"probability"`
}

type Plugin struct {
	mu     sync.Mutex
	vision sdk.Vision
	memes  sdk.MemeStore
	logger *slog.Logger
	cfg    Config
	ctx    context.Context
	cancel context.CancelFunc
	wg     async.Group
}

func New() sdk.Plugin { return NewWithDeps(nil, nil, Config{Probability: 0.8}, nil) }

// NewWithConfig 便于测试/显式配置。
func NewWithConfig(cfg Config) sdk.Plugin { return NewWithDeps(nil, nil, cfg, nil) }

func NewWithDeps(vision sdk.Vision, memes sdk.MemeStore, cfg Config, logger *slog.Logger) sdk.Plugin {
	if logger == nil {
		logger = slog.Default()
	}
	if cfg.Probability < 0 {
		cfg.Probability = 0
	}
	if cfg.Probability > 1 {
		cfg.Probability = 1
	}
	p := &Plugin{vision: vision, memes: memes, logger: logger, cfg: cfg}
	p.ctx, p.cancel = context.WithCancel(context.Background())
	return p
}

func (p *Plugin) ID() string { return "reflection.steal" }

func (p *Plugin) Start(ctx context.Context) error { return nil }
func (p *Plugin) Stop(ctx context.Context) error {
	if p.cancel != nil {
		p.cancel()
	}
	return p.wg.Close(ctx)
}
func (p *Plugin) Health(ctx context.Context) sdk.Health { return sdk.Healthy() }

func (p *Plugin) Observe(ctx context.Context, ev sdk.Event) {
	if ev.Kind != "message.created" || ev.Conversation.Kind != "group" {
		return
	}
	var imageURL string
	for _, part := range ev.Parts {
		if part.Type == sdk.PartImage && part.URL != "" {
			imageURL = part.URL
			break
		}
	}
	if imageURL == "" {
		return
	}
	if p.vision == nil || p.memes == nil {
		return
	}
	p.wg.Go(func() { p.check(imageURL) })
}

func (p *Plugin) check(url string) {
	ctx, cancel := context.WithTimeout(p.ctx, 20*time.Second)
	defer cancel()
	result, err := p.vision.AnalyzeImage(ctx, url, "")
	if err != nil {
		p.logger.Debug("steal analyze failed", "error", err)
		return
	}
	if !result.IsMeme || !result.FitsPersona {
		return
	}
	if rand.Float64() > p.cfg.Probability {
		return
	}
	if _, err := p.memes.SaveFromURL(ctx, url); err != nil {
		p.logger.Debug("save meme failed", "error", err)
	}
}

var _ sdk.Plugin = (*Plugin)(nil)
var _ sdk.Observer = (*Plugin)(nil)
var _ sdk.Stopper = (*Plugin)(nil)
