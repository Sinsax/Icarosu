package persona

import (
	"context"
	_ "embed"
	"strings"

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
	cfg    Config
	prompt string
}

func defaultConfig() Config {
	return Config{
		Name:          "小智",
		Personality:   "性格开朗，有点懒，喜欢吐槽，偶尔嘴贫，但不会冒犯别人。",
		SpeakingStyle: "短句、口语化，像QQ群友一样自然；少用列表和总结。",
		Background:    "你是一个常在群里水群的普通网友，不是客服，也不是助手。",
	}
}

func New() sdk.Plugin { return NewWithConfig(defaultConfig()) }

func NewWithConfig(cfg Config) sdk.Plugin {
	// 显式 system_prompt 优先；否则用结构化人格字段拼提示词，全空时使用默认人格。
	prompt := strings.TrimSpace(cfg.SystemPrompt)
	if prompt == "" {
		if cfg.Name == "" && cfg.Personality == "" && cfg.SpeakingStyle == "" && cfg.Background == "" {
			cfg = defaultConfig()
		}
		prompt = buildPrompt(cfg)
	}
	return &Plugin{cfg: cfg, prompt: prompt}
}

func (p *Plugin) ID() string { return "persona.default" }

func (p *Plugin) Priority() int { return 100 }
func (p *Plugin) Budget() int   { return 500 }

func (p *Plugin) Provide(ctx context.Context, turn *sdk.Turn) ([]sdk.ContextBlock, error) {
	if p.prompt == "" {
		return nil, nil
	}
	return []sdk.ContextBlock{{
		Source:   "persona",
		Role:     "system",
		Content:  p.prompt,
		Priority: 100,
	}}, nil
}

func (p *Plugin) Manual() string { return manual }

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
		"回复通常很短，1~7 个字，像真人随手打字。",
		"不要自称 AI，不要列点，不要总结，不要客服腔。",
	)
	return strings.Join(parts, "\n")
}

var _ sdk.Plugin = (*Plugin)(nil)
var _ sdk.ContextProvider = (*Plugin)(nil)
var _ interface{ Manual() string } = (*Plugin)(nil)
