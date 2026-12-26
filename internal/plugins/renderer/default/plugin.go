package renderer

import (
	"context"
	"strings"

	"icarosu/internal/sdk"
)

type Plugin struct{}

func New() sdk.Plugin { return &Plugin{} }

func (p *Plugin) ID() string { return "renderer.default" }

func (p *Plugin) Render(ctx context.Context, turn *sdk.Turn, reply string) ([]sdk.Action, error) {
	reply = strings.TrimSpace(reply)
	if reply == "" {
		return nil, nil
	}
	return []sdk.Action{{
		Conversation: turn.Event.Conversation,
		Actor:        turn.Event.Self,
		Parts:        []sdk.Part{{Type: sdk.PartText, Text: reply}},
		ReplyTo:      turn.Event.Meta["native_message_id"],
	}}, nil
}

var _ sdk.Plugin = (*Plugin)(nil)
var _ sdk.Renderer = (*Plugin)(nil)
