// Command icarosu 是 Icarosu 微内核运行时入口。
// 默认优先使用本地直接循环（adapter.local，stdin/stdout）；
// 只有显式指定 -onebot 时才连接 OneBot v11 平台。
package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"os/signal"
	"syscall"
	"time"

	"icarosu/bundles/standard"
	"icarosu/internal/config"
	"icarosu/internal/kernel"
	"icarosu/internal/llm"
	"icarosu/internal/logger"
	"icarosu/internal/meme"
	"icarosu/internal/plugins/adapter/local"
	"icarosu/internal/plugins/adapter/onebot"
	attention "icarosu/internal/plugins/drive/attention"
	emotion "icarosu/internal/plugins/drive/emotion"
	respond "icarosu/internal/plugins/drive/respond"
	filter "icarosu/internal/plugins/governance/filter"
	safety "icarosu/internal/plugins/governance/safety"
	adminplugin "icarosu/internal/plugins/interface/admin"
	webuiplugin "icarosu/internal/plugins/interface/webui"
	tiered "icarosu/internal/plugins/memory/tiered"
	persona "icarosu/internal/plugins/persona/default"
	jargonlearn "icarosu/internal/plugins/reflection/jargonlearn"
	learning "icarosu/internal/plugins/reflection/learning"
	membersync "icarosu/internal/plugins/reflection/membersync"
	steal "icarosu/internal/plugins/reflection/steal"
	stylelearn "icarosu/internal/plugins/reflection/stylelearn"
	summarizer "icarosu/internal/plugins/reflection/summarizer"
	"icarosu/internal/sdk"
	"icarosu/internal/store"
	"icarosu/internal/vlm"
)

func main() {
	var configPath string
	var onebotMode bool
	var localMode bool
	flag.StringVar(&configPath, "config", "configs/config.yaml", "path to config file")
	flag.BoolVar(&onebotMode, "onebot", false, "connect OneBot v11 adapter instead of the local loop")
	flag.BoolVar(&localMode, "local", false, "use local direct loop adapter (default)")
	flag.Parse()
	if onebotMode && localMode {
		fmt.Fprintln(os.Stderr, "-onebot and -local cannot be used together")
		os.Exit(1)
	}
	useOneBot := onebotMode

	cfg, err := config.Load(configPath)
	if err != nil {
		fmt.Fprintf(os.Stderr, "load config: %v\n", err)
		os.Exit(1)
	}
	if cfg.DryRun {
		fmt.Fprintln(os.Stderr, "dry_run is not supported by the runtime; refusing to start to avoid sending real messages")
		os.Exit(1)
	}
	// 日志写 stderr，保证本地直接循环的 stdout 只有回复文本。
	log := logger.NewWithWriter(cfg.Log.Level, os.Stderr)

	llmClient := llm.NewClient(llm.Config{
		BaseURL:        cfg.LLM.BaseURL,
		APIKey:         cfg.LLM.APIKey,
		Model:          cfg.LLM.Model,
		Temperature:    cfg.LLM.Temperature,
		MaxTokens:      cfg.LLM.MaxTokens,
		Timeout:        time.Duration(cfg.LLM.TimeoutSeconds) * time.Second,
		CachePrefix:    cfg.LLM.CachePrefix,
		CacheMaxTokens: cfg.LLM.CacheMaxTokens,
		LogCache:       cfg.LLM.LogCache,
	}, log)

	var vision sdk.Vision
	var memes sdk.MemeStore
	if cfg.VLM.BaseURL != "" && cfg.VLM.Model != "" {
		vlmClient := vlm.NewClient(vlm.Config{
			BaseURL: cfg.VLM.BaseURL,
			APIKey:  cfg.VLM.APIKey,
			Model:   cfg.VLM.Model,
			Prompt:  cfg.VLM.Prompt,
			Timeout: time.Duration(cfg.VLM.TimeoutSeconds) * time.Second,
		}, log)
		vision = vlm.NewSDKVision(vlmClient)
		if memeStore, err := meme.Open(cfg.Meme.Directory); err != nil {
			log.Warn("open meme store failed, steal disabled", "error", err)
		} else {
			memes = memeStore
		}
	}

	var adapterPlugin sdk.Plugin
	var members sdk.MemberDirectory
	var localAdapter *local.Plugin
	if useOneBot {
		onebotClient := onebot.NewClient(cfg.QQ.OneBot.WSURL, cfg.QQ.OneBot.AccessToken, log)
		onebotPlugin := onebot.NewPluginWithAdmins(onebotClient, cfg.Bot.AdminIDs, log)
		adapterPlugin = onebotPlugin
		if ap, ok := onebotPlugin.(sdk.AdapterProvider); ok {
			if d, ok := ap.Adapter().(sdk.MemberDirectory); ok {
				members = d
			}
		}
	} else {
		localAdapter = local.New(log)
		adapterPlugin = localAdapter
	}

	var deps standard.Deps
	deps.LLM = llm.NewSDKClient(llmClient)
	deps.Logger = log
	deps.Members = members
	deps.Vision = vision
	deps.Memes = memes

	var st *store.Store
	if cfg.Store.DSN != "" {
		opened, err := store.Open(cfg.Store)
		if err != nil {
			log.Warn("open store failed; tiered memory/learning disabled", "error", err)
		} else {
			st = opened
			defer func() { _ = st.Close() }()
			deps.Store = st
			deps.Learn = st
		}
	}

	var personaCfg persona.Config
	if err := loadPluginConfig(cfg, "persona.default", &personaCfg); err != nil {
		log.Warn("load persona config", "error", err)
	}
	var attentionCfg attention.Config
	if err := loadPluginConfig(cfg, "drive.attention", &attentionCfg); err != nil {
		log.Warn("load attention config", "error", err)
	}
	var filterCfg filter.Config
	if err := loadPluginConfig(cfg, "governance.filter", &filterCfg); err != nil {
		log.Warn("load filter config", "error", err)
	}
	var safetyCfg safety.Config
	if err := loadPluginConfig(cfg, "governance.safety", &safetyCfg); err != nil {
		log.Warn("load safety config", "error", err)
	}
	var summarizerCfg summarizer.Config
	if err := loadPluginConfig(cfg, "reflection.summarizer", &summarizerCfg); err != nil {
		log.Warn("load summarizer config", "error", err)
	}
	var stylelearnCfg stylelearn.Config
	if err := loadPluginConfig(cfg, "reflection.stylelearn", &stylelearnCfg); err != nil {
		log.Warn("load stylelearn config", "error", err)
	}
	var jargonlearnCfg jargonlearn.Config
	if err := loadPluginConfig(cfg, "reflection.jargonlearn", &jargonlearnCfg); err != nil {
		log.Warn("load jargonlearn config", "error", err)
	}
	var membersyncCfg membersync.Config
	if err := loadPluginConfig(cfg, "reflection.membersync", &membersyncCfg); err != nil {
		log.Warn("load membersync config", "error", err)
	}
	var stealCfg steal.Config
	if err := loadPluginConfig(cfg, "reflection.steal", &stealCfg); err != nil {
		log.Warn("load steal config", "error", err)
	}
	var webuiCfg webuiplugin.Config
	if err := loadPluginConfig(cfg, "interface.webui", &webuiCfg); err != nil {
		log.Warn("load webui config", "error", err)
	}
	deps.Persona = personaCfg
	deps.Attention = attentionCfg
	deps.Filter = filterCfg
	deps.Safety = safetyCfg
	deps.Summarizer = summarizerCfg
	deps.Stylelearn = stylelearnCfg
	deps.Jargonlearn = jargonlearnCfg
	deps.Membersync = membersyncCfg
	deps.Steal = stealCfg

	k := kernel.New(kernel.Options{
		Logger:           log,
		LLM:              deps.LLM,
		Timeout:          20 * time.Second,
		SchedulerWorkers: cfg.Queue.Workers,
		SchedulerBuffer:  cfg.Queue.Buffer,
	})
	deps.Runner = k.Runner()
	deps.Agent = k.Agent()
	deps.Emitter = k.Emitter()

	var tieredCfg tiered.Config
	if err := loadPluginConfig(cfg, "memory.tiered", &tieredCfg); err != nil {
		log.Warn("load tiered config", "error", err)
	}
	var learningCfg learning.Config
	if err := loadPluginConfig(cfg, "reflection.learning", &learningCfg); err != nil {
		log.Warn("load learning config", "error", err)
	}
	var emotionCfg emotion.Config
	if err := loadPluginConfig(cfg, "drive.emotion", &emotionCfg); err != nil {
		log.Warn("load emotion config", "error", err)
	}
	var respondCfg respond.Config
	if err := loadPluginConfig(cfg, "drive.respond", &respondCfg); err != nil {
		log.Warn("load respond config", "error", err)
	}
	deps.Tiered = tieredCfg
	deps.Learning = learningCfg
	deps.Emotion = emotionCfg
	deps.Respond = respondCfg

	plugins := standard.Build(deps)
	plugins = append(plugins,
		adapterPlugin,
		webuiplugin.NewWithConfig(k, webuiCfg, log),
		adminplugin.New(k, log),
	)
	if err := k.Register(plugins...); err != nil {
		fmt.Fprintf(os.Stderr, "register plugins: %v\n", err)
		os.Exit(1)
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	if err := k.Start(ctx); err != nil {
		fmt.Fprintf(os.Stderr, "start kernel: %v\n", err)
		stopCtx, stopCancel := context.WithTimeout(context.Background(), 30*time.Second)
		_ = k.Stop(stopCtx)
		stopCancel()
		os.Exit(1)
	}
	mode := "local"
	if useOneBot {
		mode = "onebot"
	}
	log.Info("runtime started", "mode", mode, "model", cfg.LLM.Model)

	if localAdapter != nil {
		select {
		case <-ctx.Done():
		case <-localAdapter.Done():
		}
	} else {
		<-ctx.Done()
	}
	log.Info("shutting down runtime")
	stopCtx, stopCancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer stopCancel()
	if err := k.Stop(stopCtx); err != nil {
		log.Warn("stop kernel", "error", err)
	}
}

// loadPluginConfig 优先读取顶层 plugins:<id> 配置；缺失时回退到旧 config.yaml 字段。
func loadPluginConfig(cfg *config.Config, id string, dst any) error {
	if cfg != nil && cfg.Plugins != nil {
		if node, ok := cfg.Plugins[id]; ok {
			var raw any
			if err := node.Decode(&raw); err != nil {
				return err
			}
			return decodeMap(raw, dst)
		}
	}
	if cfg == nil {
		return nil
	}
	switch id {
	case "persona.default":
		return decodeMap(map[string]any{
			"system_prompt":  cfg.Bot.SystemPrompt,
			"name":           cfg.Bot.Name,
			"nicknames":      cfg.Bot.Nicknames,
			"personality":    cfg.Bot.Personality,
			"speaking_style": cfg.Bot.SpeakingStyle,
			"background":     cfg.Bot.Background,
		}, dst)
	case "drive.attention":
		return decodeMap(map[string]any{
			"keywords":           cfg.Bot.Keywords,
			"random_probability": cfg.Bot.RandomProbability,
		}, dst)
	case "governance.filter":
		return decodeMap(map[string]any{
			"enabled":   cfg.Filter.Enabled,
			"mode":      cfg.Filter.Mode,
			"group_ids": cfg.Filter.GroupIDs,
			"user_ids":  cfg.Filter.UserIDs,
		}, dst)
	case "governance.safety":
		return decodeMap(map[string]any{"forbidden": cfg.Bot.Forbidden}, dst)
	case "interface.webui":
		return decodeMap(map[string]any{
			"enabled": cfg.WebUI.Enabled,
			"addr":    cfg.WebUI.Addr,
			"token":   cfg.WebUI.Token,
		}, dst)
	case "reflection.steal":
		return decodeMap(map[string]any{"probability": cfg.Meme.StealProbability}, dst)
	case "reflection.summarizer":
		return decodeMap(map[string]any{
			"threshold":   cfg.Memory.SummaryThreshold,
			"max_history": cfg.Memory.SummaryThreshold * 2,
		}, dst)
	}
	return nil
}

func decodeMap(value any, dst any) error {
	data, err := json.Marshal(value)
	if err != nil {
		return err
	}
	return json.Unmarshal(data, dst)
}
