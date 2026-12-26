package replylog

import (
	"context"
	"log/slog"

	"icarosu/internal/sdk"
)

type Plugin struct {
	logger *slog.Logger
}

func New() sdk.Plugin { return NewWithConfig(nil) }

func NewWithConfig(logger *slog.Logger) sdk.Plugin {
	if logger == nil {
		logger = slog.Default()
	}
	return &Plugin{logger: logger}
}

func (p *Plugin) ID() string { return "reflection.replylog" }

func (p *Plugin) Observe(ctx context.Context, ev sdk.Event) {
	p.logger.Debug("observed event", "kind", ev.Kind, "conversation", ev.Conversation.ID, "actor", ev.Actor.ID)
}

var _ sdk.Plugin = (*Plugin)(nil)
var _ sdk.Observer = (*Plugin)(nil)
