package replylog

import (
	"context"
	"log/slog"

	"icarosu/internal/observe"
	"icarosu/internal/sdk"
)

type Plugin struct {
	logger  *slog.Logger
	tracker *observe.Tracker
}

func New() sdk.Plugin { return NewWithConfig(nil) }

func NewWithConfig(logger *slog.Logger) sdk.Plugin {
	if logger == nil {
		logger = slog.Default()
	}
	return &Plugin{logger: logger.With("module", "plugin", "plugin_id", "reflection.replylog"), tracker: observe.New("reflection.replylog", "plugin")}
}

func (p *Plugin) ID() string { return "reflection.replylog" }

func (p *Plugin) Observe(ctx context.Context, ev sdk.Event) {
	p.tracker.Inc("observed", 1)
	p.tracker.Touch()
	p.logger.Debug("observed event", "kind", ev.Kind, "conversation_id", string(ev.Conversation.ID), "actor_id", string(ev.Actor.ID))
}

// Report 实现 sdk.Reporter。
func (p *Plugin) Report(ctx context.Context) sdk.ModuleReport { return p.tracker.Report() }

var _ sdk.Plugin = (*Plugin)(nil)
var _ sdk.Observer = (*Plugin)(nil)
var _ sdk.Reporter = (*Plugin)(nil)
