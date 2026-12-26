package standard

import (
	"log/slog"

	attention "icarosu/internal/plugins/drive/attention"
	emotion "icarosu/internal/plugins/drive/emotion"
	respond "icarosu/internal/plugins/drive/respond"
	filter "icarosu/internal/plugins/governance/filter"
	safety "icarosu/internal/plugins/governance/safety"
	recent "icarosu/internal/plugins/memory/recent"
	tiered "icarosu/internal/plugins/memory/tiered"
	persona "icarosu/internal/plugins/persona/default"
	jargonlearn "icarosu/internal/plugins/reflection/jargonlearn"
	learning "icarosu/internal/plugins/reflection/learning"
	membersync "icarosu/internal/plugins/reflection/membersync"
	replylog "icarosu/internal/plugins/reflection/replylog"
	steal "icarosu/internal/plugins/reflection/steal"
	stylelearn "icarosu/internal/plugins/reflection/stylelearn"
	summarizer "icarosu/internal/plugins/reflection/summarizer"
	renderer "icarosu/internal/plugins/renderer/default"
	system "icarosu/internal/plugins/tool/system"
	timeplugin "icarosu/internal/plugins/tool/time"
	"icarosu/internal/sdk"
)

// Deps 是标准包插件所需的显式依赖。
type Deps struct {
	LLM     sdk.LLM
	Clock   sdk.Clock
	Logger  *slog.Logger
	Members sdk.MemberDirectory
	Vision  sdk.Vision
	Memes   sdk.MemeStore
	Runner  sdk.Runner
	Agent   sdk.Agent
	Emitter sdk.Emitter
	Store   tiered.Store
	Learn   learning.Store

	Persona     persona.Config
	Attention   attention.Config
	Filter      filter.Config
	Safety      safety.Config
	Summarizer  summarizer.Config
	Stylelearn  stylelearn.Config
	Jargonlearn jargonlearn.Config
	Membersync  membersync.Config
	Steal       steal.Config
	Tiered      tiered.Config
	Learning    learning.Config
	Emotion     emotion.Config
	Respond     respond.Config
}

// Build 返回第一方标准包（不含平台 adapter，adapter 由 main 按配置注入）。
func Build(deps Deps) []sdk.Plugin {
	plugins := []sdk.Plugin{
		filter.NewWithConfig(deps.Filter),
		safety.NewWithConfig(deps.Safety),
		persona.NewWithConfig(deps.Persona),
		renderer.New(),
		attention.NewWithConfig(deps.Attention),
		replylog.NewWithConfig(deps.Logger),
		summarizer.NewWithConfig(deps.Summarizer, deps.LLM, deps.Logger),
		stylelearn.NewWithConfig(deps.Stylelearn, deps.LLM, deps.Logger),
		jargonlearn.NewWithConfig(deps.Jargonlearn, deps.LLM, deps.Logger),
		membersync.NewWithMembers(deps.Members, deps.Membersync, deps.Logger),
		steal.NewWithDeps(deps.Vision, deps.Memes, deps.Steal, deps.Logger),
		system.New(),
		timeplugin.NewWithClock(deps.Clock),
	}
	if deps.Store != nil {
		// tiered 已包含最近窗口与摘要；同时注册 recent 会产生重复上下文块。
		plugins = append(plugins, tiered.NewWithStore(deps.Store, deps.Tiered, deps.LLM, deps.Logger))
	} else {
		plugins = append(plugins, recent.New())
	}
	if deps.Learn != nil {
		plugins = append(plugins, learning.NewWithStore(deps.Learn, deps.Learning, deps.LLM, deps.Logger))
	}
	if deps.Runner != nil && deps.Emitter != nil {
		plugins = append(plugins, emotion.NewWithDeps(deps.Emotion, deps.LLM, deps.Runner, deps.Emitter, deps.Logger))
	}
	if deps.Agent != nil && deps.Emitter != nil {
		plugins = append(plugins, respond.NewWithDeps(deps.Respond, deps.Agent, deps.Emitter, deps.Logger))
	}
	return plugins
}

// Plugins 返回使用默认配置的标准包，便于测试与快速装配。
func Plugins() []sdk.Plugin { return Build(Deps{}) }
