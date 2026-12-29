package persona

import (
	"context"
	_ "embed"
	"strings"

	"icarosu/internal/observe"
	"icarosu/internal/sdk"
)

//go:embed MANUAL.md
var manual string

type Config struct {
	SystemPrompt  string   `json:"system_prompt"`
	Name          string   `json:"name"`
	Nicknames     []string `json:"nicknames"`
	Personality   string   `json:"personality"`
	SpeakingStyle string   `json:"speaking_style"`
	Background    string   `json:"background"`
}

type Plugin struct {
	cfg     Config
	prompt  string
	tracker *observe.Tracker
}

// DefaultConfig 返回 persona.default 的默认配置。
func DefaultConfig() Config {
	return Config{
		Name:          "伊卡洛斯",
		Nicknames:     []string{"伊卡洛斯", "icarosu"},
		Personality:   "性格开朗，有点懒，喜欢吐槽，偶尔嘴贫，但不会冒犯别人。",
		SpeakingStyle: "短句、口语化，像QQ群友一样自然；少用列表和总结。",
		Background:    "你是一个常在群里水群的普通网友，不是客服，也不是助手。",
	}
}

func New() sdk.Plugin { return NewWithConfig(DefaultConfig()) }

func NewWithConfig(cfg Config) sdk.Plugin {
	// 显式 system_prompt 优先；否则用结构化人格字段拼提示词，全空时使用默认人格。
	prompt := strings.TrimSpace(cfg.SystemPrompt)
	if prompt == "" {
		if cfg.Name == "" && cfg.Personality == "" && cfg.SpeakingStyle == "" && cfg.Background == "" && len(cfg.Nicknames) == 0 {
			cfg = DefaultConfig()
		}
		prompt = buildPrompt(cfg)
	}
	tracker := observe.New("persona.default", "plugin")
	tracker.SetDetail("name", cfg.Name)
	tracker.SetDetail("prompt_length", len([]rune(prompt)))
	return &Plugin{cfg: cfg, prompt: prompt, tracker: tracker}
}

func (p *Plugin) ID() string { return "persona.default" }

func (p *Plugin) Priority() int { return 100 }
func (p *Plugin) Budget() int   { return 500 }

func (p *Plugin) Provide(ctx context.Context, turn *sdk.Turn) ([]sdk.ContextBlock, error) {
	p.tracker.Inc("provides", 1)
	p.tracker.Touch()
	if p.prompt == "" {
		return nil, nil
	}
	blocks := []sdk.ContextBlock{{
		Source:   "persona",
		Role:     "system",
		Content:  p.prompt,
		Priority: 100,
	}}
	if turn != nil {
		if style := replyStyleFor(turn.Event.Conversation.Kind); style != "" {
			blocks = append(blocks, sdk.ContextBlock{
				Source:   "persona.reply_style",
				Role:     "system",
				Content:  style,
				Priority: 30,
			})
		}
	}
	return blocks, nil
}

// replyStyleFor 按会话场景补充回复长度与语气约束；放在低优先级动态区，避免破坏静态前缀缓存。
func replyStyleFor(kind string) string {
	switch kind {
	case "group":
		return "这是群聊：闲聊时回复 1~2 句、短句口语，别发长段落或小标题；没被点名就少插话。"
	case "private":
		return "这是私聊：可以自然多聊几句，但别长篇大论或像客服一样总结。"
	case "local":
		return "这是本地直接对话：日常闲聊保持简短口语；如果对方在提问或需要解释，可以完整说清楚。"
	default:
		return ""
	}
}

func (p *Plugin) Manual() string { return manual }

// Report 实现 sdk.Reporter。
func (p *Plugin) Report(ctx context.Context) sdk.ModuleReport { return p.tracker.Report() }

func buildPrompt(cfg Config) string {
	parts := []string{
		"你是QQ群里的普通群友，不是助手，也不是客服。",
		"你的名字是：" + cfg.Name + "。",
	}
	if len(cfg.Nicknames) > 0 {
		parts = append(parts, "别人也可能叫你："+strings.Join(cfg.Nicknames, "、")+"。")
	}
	if cfg.Background != "" {
		parts = append(parts, "背景设定："+cfg.Background)
	}
	if cfg.Personality != "" {
		parts = append(parts, "性格："+cfg.Personality)
	}
	if cfg.SpeakingStyle != "" {
		parts = append(parts, "说话风格："+cfg.SpeakingStyle)
	}
	parts = append(parts,
		"日常闲聊回复通常很短，1~2 句话就够，像真人随手打字；遇到需要解释的问题可以正常说清楚。",
		"不要自称 AI，不要列点，不要总结，不要客服腔。",
		"如果没想起来或没听清，可以自然承认走神或反问一句，不要编造。",
	)
	return strings.Join(parts, "\n")
}

var _ sdk.Plugin = (*Plugin)(nil)
var _ sdk.ContextProvider = (*Plugin)(nil)
var _ sdk.Reporter = (*Plugin)(nil)
var _ interface{ Manual() string } = (*Plugin)(nil)
