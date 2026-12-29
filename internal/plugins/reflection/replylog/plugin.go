package replylog

import (
	"context"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"unicode"

	"icarosu/internal/observe"
	"icarosu/internal/sdk"
)

// Config 控制最近回复窗口与复读检测阈值。
type Config struct {
	MaxReplies      int `json:"max_replies"`
	RepeatThreshold int `json:"repeat_threshold"`
}

// DefaultConfig 返回 reflection.replylog 的默认配置。
func DefaultConfig() Config {
	return Config{MaxReplies: 10, RepeatThreshold: 3}
}

type Plugin struct {
	logger  *slog.Logger
	tracker *observe.Tracker
	cfg     Config

	mu       sync.Mutex
	replies  map[sdk.ConversationID][]string
	lastHint map[sdk.ConversationID]string
}

func New() sdk.Plugin { return NewWithConfig(nil) }

func NewWithConfig(logger *slog.Logger) sdk.Plugin {
	return NewWithConfigAndOptions(DefaultConfig(), logger)
}

// NewWithConfigAndOptions 允许显式配置窗口与阈值。
func NewWithConfigAndOptions(cfg Config, logger *slog.Logger) sdk.Plugin {
	if logger == nil {
		logger = slog.Default()
	}
	if cfg.MaxReplies <= 0 {
		cfg.MaxReplies = 10
	}
	if cfg.RepeatThreshold <= 0 {
		cfg.RepeatThreshold = 3
	}
	logger = logger.With("module", "plugin", "plugin_id", "reflection.replylog")
	tracker := observe.New("reflection.replylog", "plugin")
	tracker.SetDetails(map[string]any{"max_replies": cfg.MaxReplies, "repeat_threshold": cfg.RepeatThreshold})
	return &Plugin{
		logger:   logger,
		tracker:  tracker,
		cfg:      cfg,
		replies:  make(map[sdk.ConversationID][]string),
		lastHint: make(map[sdk.ConversationID]string),
	}
}

func (p *Plugin) ID() string { return "reflection.replylog" }

func (p *Plugin) Priority() int { return 35 }
func (p *Plugin) Budget() int   { return 120 }

func (p *Plugin) Observe(ctx context.Context, ev sdk.Event) {
	p.tracker.Inc("observed", 1)
	p.tracker.Touch()
	p.logger.Debug("observed event", "kind", ev.Kind, "conversation_id", string(ev.Conversation.ID), "actor_id", string(ev.Actor.ID))
}

// BeforeTurn 实现 sdk.TurnHook；回复记录发生在 AfterTurn。
func (p *Plugin) BeforeTurn(ctx context.Context, turn *sdk.Turn) error { return nil }

// AfterTurn 记录本回合实际发出的助手回复，并检测连续复读句式。
func (p *Plugin) AfterTurn(ctx context.Context, turn *sdk.Turn, res sdk.TurnResult) error {
	if turn == nil || res.Err != nil {
		return nil
	}
	conv := turn.Event.Conversation.ID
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
		p.recordReply(conv, text)
	}
	return nil
}

func (p *Plugin) recordReply(conv sdk.ConversationID, text string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	list := append(p.replies[conv], text)
	if len(list) > p.cfg.MaxReplies {
		list = list[len(list)-p.cfg.MaxReplies:]
	}
	p.replies[conv] = list
	p.tracker.Inc("replies_recorded", 1)
	p.tracker.Touch()

	phrase, count := repeatedPhrase(list, p.cfg.RepeatThreshold)
	if phrase == "" {
		delete(p.lastHint, conv)
		return
	}
	hint := fmt.Sprintf("最近几轮回复反复使用“%s”（已出现 %d 次），这次换个说法，别一直用同一个口癖或句式。", phrase, count)
	p.lastHint[conv] = hint
	p.tracker.Inc("repeat_detected", 1)
	p.tracker.SetDetail("last_repeat", phrase)
	p.logger.Debug("reply repetition detected", "conversation_id", string(conv), "phrase", phrase, "count", count)
}

// repeatedPhrase 找出在最近回复中反复出现的句尾口癖（2~4 个字符，去标点）。
// 例如连续 3 条都以“呢~”“呀”“哈哈”结尾，会返回该片段。
func repeatedPhrase(replies []string, threshold int) (string, int) {
	if threshold <= 0 || len(replies) < threshold {
		return "", 0
	}
	tail := replies[len(replies)-threshold:]
	counts := make(map[string]int)
	order := make([]string, 0)
	for _, r := range tail {
		for _, phrase := range replySuffixes(r) {
			if counts[phrase] == 0 {
				order = append(order, phrase)
			}
			counts[phrase]++
		}
	}
	best := ""
	bestCount := 0
	for _, phrase := range order {
		if counts[phrase] >= threshold && len([]rune(phrase)) > len([]rune(best)) {
			best, bestCount = phrase, counts[phrase]
		}
	}
	return best, bestCount
}

// replySuffixes 提取一条回复的末尾 2~4 个有效字符（去空白/标点/波浪号）。
func replySuffixes(reply string) []string {
	var runes []rune
	for _, r := range []rune(reply) {
		if unicode.IsSpace(r) || unicode.IsPunct(r) || unicode.IsSymbol(r) {
			continue
		}
		runes = append(runes, r)
	}
	if len(runes) == 0 {
		return nil
	}
	var out []string
	maxLen := 4
	if len(runes) < maxLen {
		maxLen = len(runes)
	}
	for n := 1; n <= maxLen; n++ {
		out = append(out, string(runes[len(runes)-n:]))
	}
	return out
}

// Provide 在检测到复读时注入一条风格提醒；否则不产生上下文块。
func (p *Plugin) Provide(ctx context.Context, turn *sdk.Turn) ([]sdk.ContextBlock, error) {
	p.tracker.Inc("provides", 1)
	p.tracker.Touch()
	conv := turn.Event.Conversation.ID
	p.mu.Lock()
	hint := p.lastHint[conv]
	p.mu.Unlock()
	if hint == "" {
		return nil, nil
	}
	return []sdk.ContextBlock{{
		Source:   "replylog.style_hint",
		Role:     "system",
		Content:  hint,
		Priority: 35,
	}}, nil
}

// Report 实现 sdk.Reporter。
func (p *Plugin) Report(ctx context.Context) sdk.ModuleReport {
	report := p.tracker.Report()
	p.mu.Lock()
	conversations := len(p.replies)
	hints := len(p.lastHint)
	p.mu.Unlock()
	report.Details = map[string]any{
		"conversations": conversations,
		"hints":         hints,
		"max_replies":   p.cfg.MaxReplies,
		"threshold":     p.cfg.RepeatThreshold,
	}
	return report
}

var _ sdk.Plugin = (*Plugin)(nil)
var _ sdk.Observer = (*Plugin)(nil)
var _ sdk.TurnHook = (*Plugin)(nil)
var _ sdk.ContextProvider = (*Plugin)(nil)
var _ sdk.Reporter = (*Plugin)(nil)
