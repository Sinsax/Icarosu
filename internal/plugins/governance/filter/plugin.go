package filter

import (
	"context"
	"fmt"
	"log/slog"
	"strconv"
	"strings"

	"icarosu/internal/observe"
	"icarosu/internal/sdk"
)

type Config struct {
	Enabled  bool    `json:"enabled"`
	Mode     string  `json:"mode"`
	GroupIDs []int64 `json:"group_ids"`
	UserIDs  []int64 `json:"user_ids"`
}

type Plugin struct {
	cfg     Config
	logger  *slog.Logger
	tracker *observe.Tracker
}

// DefaultConfig 返回 governance.filter 的默认配置。
func DefaultConfig() Config {
	return Config{Enabled: false, Mode: "allow", GroupIDs: []int64{}, UserIDs: []int64{}}
}

func New() sdk.Plugin { return NewWithConfig(DefaultConfig()) }

func NewWithConfig(cfg Config, loggers ...*slog.Logger) sdk.Plugin {
	logger := slog.Default()
	if len(loggers) > 0 && loggers[0] != nil {
		logger = loggers[0]
	}
	logger = logger.With("module", "plugin", "plugin_id", "governance.filter")
	tracker := observe.New("governance.filter", "plugin")
	tracker.SetDetails(map[string]any{"enabled": cfg.Enabled, "mode": cfg.Mode})
	return &Plugin{cfg: cfg, logger: logger, tracker: tracker}
}

func (p *Plugin) ID() string { return "governance.filter" }

func (p *Plugin) Check(ctx context.Context, turn *sdk.Turn) error {
	p.tracker.Inc("checked", 1)
	p.tracker.Touch()
	if !p.cfg.Enabled {
		p.tracker.Inc("allowed", 1)
		return nil
	}
	ev := turn.Event
	id := nativeID(ev.Conversation)
	var allowed bool
	switch ev.Conversation.Kind {
	case "group":
		allowed = p.allowed(id, p.cfg.GroupIDs)
	case "private":
		allowed = p.allowed(id, p.cfg.UserIDs)
	default:
		return nil
	}
	if !allowed {
		p.tracker.Inc("blocked", 1)
		p.logger.Info("filter blocked event", "conversation_id", string(ev.Conversation.ID), "mode", p.cfg.Mode)
		return fmt.Errorf("filtered by %s mode", p.cfg.Mode)
	}
	p.tracker.Inc("allowed", 1)
	return nil
}

// Report 实现 sdk.Reporter。
func (p *Plugin) Report(ctx context.Context) sdk.ModuleReport { return p.tracker.Report() }

func (p *Plugin) allowed(id int64, ids []int64) bool {
	contains := false
	for _, v := range ids {
		if v == id {
			contains = true
			break
		}
	}
	if p.cfg.Mode == "deny" {
		return !contains
	}
	return contains
}

func nativeID(c sdk.Conversation) int64 {
	if v := c.Metadata["native_id"]; v != "" {
		n, _ := strconv.ParseInt(v, 10, 64)
		return n
	}
	parts := strings.Split(string(c.ID), ":")
	if len(parts) == 0 {
		return 0
	}
	n, _ := strconv.ParseInt(parts[len(parts)-1], 10, 64)
	return n
}

var _ sdk.Plugin = (*Plugin)(nil)
var _ sdk.Policy = (*Plugin)(nil)
var _ sdk.Reporter = (*Plugin)(nil)
