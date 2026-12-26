package safety

import (
	"context"
	"fmt"
	"strings"

	"icarosu/internal/sdk"
)

type Config struct {
	Forbidden []string `json:"forbidden"`
}

type Plugin struct {
	cfg Config
}

func New() sdk.Plugin                     { return &Plugin{} }
func NewWithConfig(cfg Config) sdk.Plugin { return &Plugin{cfg: cfg} }

func (p *Plugin) ID() string { return "governance.safety" }

func (p *Plugin) Check(ctx context.Context, turn *sdk.Turn) error {
	return p.checkText(eventText(turn.Event))
}

// CheckOutput 阻止模型把违禁词发出去。
func (p *Plugin) CheckOutput(ctx context.Context, turn *sdk.Turn, reply string) error {
	return p.checkText(reply)
}

func (p *Plugin) checkText(text string) error {
	text = strings.ToLower(text)
	for _, word := range p.cfg.Forbidden {
		if word != "" && strings.Contains(text, strings.ToLower(word)) {
			return fmt.Errorf("blocked by safety filter: %s", word)
		}
	}
	return nil
}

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
