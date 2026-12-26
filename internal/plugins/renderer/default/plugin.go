package renderer

import (
	"context"
	"strings"

	"icarosu/internal/observe"
	"icarosu/internal/sdk"
)

type Plugin struct {
	tracker *observe.Tracker
}

func New() sdk.Plugin { return &Plugin{tracker: observe.New("renderer.default", "plugin")} }

func (p *Plugin) ID() string { return "renderer.default" }

func (p *Plugin) Render(ctx context.Context, turn *sdk.Turn, reply string) ([]sdk.Action, error) {
	reply = strings.TrimSpace(reply)
	if reply == "" {
		p.tracker.Inc("empty", 1)
		return nil, nil
	}
	p.tracker.Inc("rendered", 1)
	p.tracker.Touch()
	return []sdk.Action{{
		Conversation: turn.Event.Conversation,
		Actor:        turn.Event.Self,
		Parts:        []sdk.Part{{Type: sdk.PartText, Text: reply}},
		ReplyTo:      turn.Event.Meta["native_message_id"],
	}}, nil
}

// Report 实现 sdk.Reporter。
func (p *Plugin) Report(ctx context.Context) sdk.ModuleReport { return p.tracker.Report() }

var _ sdk.Plugin = (*Plugin)(nil)
var _ sdk.Reporter = (*Plugin)(nil)
var _ sdk.Renderer = (*Plugin)(nil)
