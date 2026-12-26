package recent

import (
	"context"
	"strings"
	"sync"

	"icarosu/internal/observe"
	"icarosu/internal/sdk"
)

const (
	defaultLimit  = 20
	assistantName = "助手"
)

type entry struct {
	eventID sdk.EventID
	actor   string
	text    string
}

type Plugin struct {
	mu      sync.Mutex
	byConv  map[sdk.ConversationID][]entry
	limit   int
	tracker *observe.Tracker
}

func New() sdk.Plugin {
	return &Plugin{byConv: make(map[sdk.ConversationID][]entry), limit: defaultLimit, tracker: observe.New("memory.recent", "plugin")}
}

func (p *Plugin) ID() string { return "memory.recent" }

func (p *Plugin) Observe(ctx context.Context, ev sdk.Event) {
	if ev.Kind != "message.created" {
		return
	}
	text := eventText(ev)
	if text == "" {
		return
	}
	p.appendEntry(ev.Conversation.ID, entry{eventID: ev.ID, actor: ev.Actor.Name, text: text})
	p.tracker.Inc("observed", 1)
	p.tracker.Touch()
}

// BeforeTurn 实现 sdk.TurnHook；当前消息由 Observe 写入。
func (p *Plugin) BeforeTurn(ctx context.Context, turn *sdk.Turn) error { return nil }

// AfterTurn 把本回合成功发出的回复也写入最近窗口，形成完整对话上下文。
func (p *Plugin) AfterTurn(ctx context.Context, turn *sdk.Turn, res sdk.TurnResult) error {
	if res.Err != nil || turn == nil || len(turn.Actions) == 0 {
		return nil
	}
	for _, action := range turn.Actions {
		if action.Silent {
			continue
		}
		var b strings.Builder
		for _, part := range action.Parts {
			if part.Type == sdk.PartText {
				b.WriteString(part.Text)
			}
		}
		text := strings.TrimSpace(b.String())
		if text == "" {
			continue
		}
		p.appendEntry(turn.Event.Conversation.ID, entry{actor: assistantName, text: text})
		p.tracker.Inc("assistant_recorded", 1)
		p.tracker.Touch()
	}
	return nil
}

func (p *Plugin) appendEntry(conv sdk.ConversationID, e entry) {
	p.mu.Lock()
	defer p.mu.Unlock()
	list := p.byConv[conv]
	list = append(list, e)
	if len(list) > p.limit {
		list = list[len(list)-p.limit:]
	}
	p.byConv[conv] = list
}

func (p *Plugin) Provide(ctx context.Context, turn *sdk.Turn) ([]sdk.ContextBlock, error) {
	p.mu.Lock()
	list := append([]entry(nil), p.byConv[turn.Event.Conversation.ID]...)
	p.mu.Unlock()
	p.tracker.Inc("provides", 1)
	p.tracker.Touch()
	if len(list) == 0 {
		return nil, nil
	}
	var lines []string
	currentEvent := turn.Event.ID
	for _, e := range list {
		if e.eventID != "" && e.eventID == currentEvent {
			// 当前用户消息会由内核作为 user message 追加，上下文块中不重复。
			continue
		}
		name := e.actor
		if name == "" {
			name = "群友"
		}
		lines = append(lines, name+": "+e.text)
	}
	if len(lines) == 0 {
		return nil, nil
	}
	return []sdk.ContextBlock{{
		Source:   "memory.recent",
		Role:     "system",
		Content:  "最近对话：\n" + strings.Join(lines, "\n"),
		Priority: 50,
	}}, nil
}

func (p *Plugin) Priority() int { return 50 }
func (p *Plugin) Budget() int   { return 500 }

func eventText(ev sdk.Event) string {
	var b strings.Builder
	for _, part := range ev.Parts {
		if part.Type == sdk.PartText {
			b.WriteString(part.Text)
		}
	}
	return strings.TrimSpace(b.String())
}

// Report 实现 sdk.Reporter。
func (p *Plugin) Report(ctx context.Context) sdk.ModuleReport {
	report := p.tracker.Report()
	p.mu.Lock()
	conversations := len(p.byConv)
	entries := 0
	for _, list := range p.byConv {
		entries += len(list)
	}
	p.mu.Unlock()
	report.Details = map[string]any{
		"conversations": conversations,
		"entries":       entries,
		"limit":         p.limit,
	}
	return report
}

var _ sdk.Plugin = (*Plugin)(nil)
var _ sdk.Reporter = (*Plugin)(nil)
var _ sdk.Observer = (*Plugin)(nil)
var _ sdk.ContextProvider = (*Plugin)(nil)
var _ sdk.TurnHook = (*Plugin)(nil)
