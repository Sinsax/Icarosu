package membersync

import (
	"context"
	"log/slog"
	"strings"
	"sync"
	"time"

	"icarosu/internal/observe"
	"icarosu/internal/plugins/reflection/internal/async"
	"icarosu/internal/sdk"
)

type Config struct {
	IntervalMinutes int `json:"interval_minutes"`
}

type Plugin struct {
	mu          sync.Mutex
	members_    sdk.MemberDirectory
	logger      *slog.Logger
	tracker     *observe.Tracker
	cfg         Config
	members     map[sdk.ConversationID][]sdk.Member
	lastSync    map[sdk.ConversationID]time.Time
	lastAttempt map[sdk.ConversationID]time.Time
	ctx         context.Context
	cancel      context.CancelFunc
	wg          async.Group
}

// DefaultConfig 返回 reflection.membersync 的默认配置。
func DefaultConfig() Config {
	return Config{IntervalMinutes: 60}
}

func New() sdk.Plugin { return NewWithMembers(nil, DefaultConfig(), nil) }

func NewWithMembers(members sdk.MemberDirectory, cfg Config, logger *slog.Logger) sdk.Plugin {
	if logger == nil {
		logger = slog.Default()
	}
	logger = logger.With("module", "plugin", "plugin_id", "reflection.membersync")
	if cfg.IntervalMinutes <= 0 {
		cfg.IntervalMinutes = 60
	}
	p := &Plugin{
		members_:    members,
		logger:      logger,
		tracker:     observe.New("reflection.membersync", "plugin"),
		cfg:         cfg,
		members:     make(map[sdk.ConversationID][]sdk.Member),
		lastSync:    make(map[sdk.ConversationID]time.Time),
		lastAttempt: make(map[sdk.ConversationID]time.Time),
	}
	p.ctx, p.cancel = context.WithCancel(context.Background())
	return p
}

func (p *Plugin) ID() string { return "reflection.membersync" }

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
	now := time.Now()
	p.mu.Lock()
	last := p.lastSync[ev.Conversation.ID]
	if !last.IsZero() && now.Sub(last) < time.Duration(p.cfg.IntervalMinutes)*time.Minute {
		p.mu.Unlock()
		return
	}
	attempt := p.lastAttempt[ev.Conversation.ID]
	if !attempt.IsZero() && now.Sub(attempt) < time.Minute {
		p.mu.Unlock()
		return
	}
	p.lastAttempt[ev.Conversation.ID] = now
	p.mu.Unlock()
	p.tracker.Inc("sync_started", 1)
	p.tracker.Touch()
	p.wg.Go(func() { p.sync(ev.Conversation) })
}

func (p *Plugin) sync(conv sdk.Conversation) {
	if p.members_ == nil {
		return
	}
	ctx, cancel := context.WithTimeout(p.ctx, 10*time.Second)
	defer cancel()
	members, err := p.members_.ListMembers(ctx, conv)
	if err != nil {
		p.tracker.Inc("sync_errors", 1)
		p.tracker.SetError(err)
		p.logger.Debug("member sync failed", "conversation_id", string(conv.ID), "error", err)
		return
	}
	p.mu.Lock()
	p.members[conv.ID] = members
	p.lastSync[conv.ID] = time.Now()
	p.mu.Unlock()
	p.tracker.Inc("synced", 1)
	p.tracker.Touch()
}

func (p *Plugin) Provide(ctx context.Context, turn *sdk.Turn) ([]sdk.ContextBlock, error) {
	p.tracker.Inc("provides", 1)
	p.tracker.Touch()
	p.mu.Lock()
	members := append([]sdk.Member(nil), p.members[turn.Event.Conversation.ID]...)
	p.mu.Unlock()
	if len(members) == 0 {
		return nil, nil
	}
	const max = 30
	var lines []string
	for i, m := range members {
		if i >= max {
			lines = append(lines, "...")
			break
		}
		name := m.Name
		if name == "" {
			name = string(m.ID)
		}
		lines = append(lines, name+"（"+string(m.ID)+"）")
	}
	return []sdk.ContextBlock{{
		Source:   "members.synced",
		Role:     "system",
		Content:  "群成员：\n- " + strings.Join(lines, "\n- "),
		Priority: 30,
	}}, nil
}

func (p *Plugin) Priority() int { return 65 }
func (p *Plugin) Budget() int   { return 400 }

// Report 实现 sdk.Reporter。
func (p *Plugin) Report(ctx context.Context) sdk.ModuleReport {
	report := p.tracker.Report()
	p.mu.Lock()
	conversations := len(p.members)
	members := 0
	for _, list := range p.members {
		members += len(list)
	}
	p.mu.Unlock()
	report.Details = map[string]any{
		"conversations":    conversations,
		"members":          members,
		"interval_minutes": p.cfg.IntervalMinutes,
	}
	return report
}

var _ sdk.Plugin = (*Plugin)(nil)
var _ sdk.Reporter = (*Plugin)(nil)
var _ sdk.Observer = (*Plugin)(nil)
var _ sdk.ContextProvider = (*Plugin)(nil)
var _ sdk.Stopper = (*Plugin)(nil)
