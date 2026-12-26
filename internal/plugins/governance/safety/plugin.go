package safety

import (
	"context"
	"fmt"
	"log/slog"
	"strings"

	"icarosu/internal/observe"
	"icarosu/internal/sdk"
)

type Config struct {
	Forbidden []string `json:"forbidden"`
}

type Plugin struct {
	cfg     Config
	logger  *slog.Logger
	tracker *observe.Tracker
}

// DefaultConfig 返回 governance.safety 的默认配置。
func DefaultConfig() Config {
	return Config{Forbidden: []string{}}
}

func New() sdk.Plugin { return NewWithConfig(DefaultConfig()) }

func NewWithConfig(cfg Config, loggers ...*slog.Logger) sdk.Plugin {
	logger := slog.Default()
	if len(loggers) > 0 && loggers[0] != nil {
		logger = loggers[0]
	}
	logger = logger.With("module", "plugin", "plugin_id", "governance.safety")
	tracker := observe.New("governance.safety", "plugin")
	tracker.SetDetail("forbidden_count", len(cfg.Forbidden))
	return &Plugin{cfg: cfg, logger: logger, tracker: tracker}
}

func (p *Plugin) ID() string { return "governance.safety" }

func (p *Plugin) Check(ctx context.Context, turn *sdk.Turn) error {
	p.tracker.Inc("checked", 1)
	p.tracker.Inc("incoming_checked", 1)
	return p.checkText("incoming", eventText(turn.Event))
}

// CheckOutput 阻止模型把违禁词发出去。
func (p *Plugin) CheckOutput(ctx context.Context, turn *sdk.Turn, reply string) error {
	p.tracker.Inc("checked", 1)
	p.tracker.Inc("output_checked", 1)
	return p.checkText("output", reply)
}

func (p *Plugin) checkText(stage, text string) error {
	p.tracker.Touch()
	text = strings.ToLower(text)
	for _, word := range p.cfg.Forbidden {
		if word != "" && strings.Contains(text, strings.ToLower(word)) {
			p.tracker.Inc("blocked", 1)
			p.tracker.Inc(stage+"_blocked", 1)
			p.logger.Info("safety filter blocked", "stage", stage, "word", word)
			return fmt.Errorf("blocked by safety filter: %s", word)
		}
	}
	p.tracker.Inc("allowed", 1)
	return nil
}

// Report 实现 sdk.Reporter。
func (p *Plugin) Report(ctx context.Context) sdk.ModuleReport { return p.tracker.Report() }

func eventText(ev sdk.Event) string {
	var b strings.Builder
	for _, part := range ev.Parts {
		if part.Type == sdk.PartText {
			b.WriteString(part.Text)
		}
	}
	return b.String()
}

var _ sdk.Plugin = (*Plugin)(nil)
var _ sdk.Policy = (*Plugin)(nil)
var _ sdk.OutputPolicy = (*Plugin)(nil)
var _ sdk.Reporter = (*Plugin)(nil)
