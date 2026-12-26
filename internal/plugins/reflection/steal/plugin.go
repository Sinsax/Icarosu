package steal

import (
	"context"
	"log/slog"
	"math/rand"
	"sync"
	"time"

	"icarosu/internal/observe"
	"icarosu/internal/plugins/reflection/internal/async"
	"icarosu/internal/sdk"
)

type Config struct {
	Probability float64 `json:"probability"`
	Directory   string  `json:"directory"`
}

// DefaultConfig 返回 reflection.steal 的默认配置。
func DefaultConfig() Config {
	return Config{Probability: 0.8, Directory: "data/memes"}
}

type Plugin struct {
	mu      sync.Mutex
	vision  sdk.Vision
	memes   sdk.MemeStore
	logger  *slog.Logger
	tracker *observe.Tracker
	cfg     Config
	ctx     context.Context
	cancel  context.CancelFunc
	wg      async.Group
}

func New() sdk.Plugin { return NewWithDeps(nil, nil, DefaultConfig(), nil) }

// NewWithConfig 便于测试/显式配置。
func NewWithConfig(cfg Config) sdk.Plugin { return NewWithDeps(nil, nil, cfg, nil) }

func NewWithDeps(vision sdk.Vision, memes sdk.MemeStore, cfg Config, logger *slog.Logger) sdk.Plugin {
	if logger == nil {
		logger = slog.Default()
	}
	logger = logger.With("module", "plugin", "plugin_id", "reflection.steal")
	if cfg.Directory == "" {
		cfg.Directory = DefaultConfig().Directory
	}
	if cfg.Probability < 0 {
		cfg.Probability = 0
	}
	if cfg.Probability > 1 {
		cfg.Probability = 1
	}
	tracker := observe.New("reflection.steal", "plugin")
	tracker.SetDetails(map[string]any{"probability": cfg.Probability, "directory": cfg.Directory})
	p := &Plugin{vision: vision, memes: memes, logger: logger, tracker: tracker, cfg: cfg}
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
	p.tracker.Inc("images_observed", 1)
	p.tracker.Touch()
	p.wg.Go(func() { p.check(imageURL) })
}

func (p *Plugin) check(url string) {
	ctx, cancel := context.WithTimeout(p.ctx, 20*time.Second)
	defer cancel()
	result, err := p.vision.AnalyzeImage(ctx, url, "")
	if err != nil {
		p.tracker.Inc("analyze_errors", 1)
		p.tracker.SetError(err)
		p.logger.Debug("steal analyze failed", "error", err)
		return
	}
	if !result.IsMeme || !result.FitsPersona {
		p.tracker.Inc("rejected", 1)
		return
	}
	if rand.Float64() > p.cfg.Probability {
		p.tracker.Inc("skipped", 1)
		return
	}
	if _, err := p.memes.SaveFromURL(ctx, url); err != nil {
		p.tracker.Inc("save_errors", 1)
		p.tracker.SetError(err)
		p.logger.Warn("save meme failed", "error", err)
		return
	}
	p.tracker.Inc("saved", 1)
	p.tracker.Touch()
}

// Report 实现 sdk.Reporter。
func (p *Plugin) Report(ctx context.Context) sdk.ModuleReport { return p.tracker.Report() }

var _ sdk.Plugin = (*Plugin)(nil)
var _ sdk.Reporter = (*Plugin)(nil)
var _ sdk.Observer = (*Plugin)(nil)
var _ sdk.Stopper = (*Plugin)(nil)
