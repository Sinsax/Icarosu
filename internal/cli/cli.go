// Package cli 实现 icarosu 命令行子命令。
package cli

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"gopkg.in/yaml.v3"
	"icarosu/configs"
	"icarosu/internal/config"
	"icarosu/internal/logger"
	webuiplugin "icarosu/internal/plugins/interface/webui"
	"icarosu/internal/runtime"
)

// Version 是 CLI 版本号。
const Version = "0.1.0"

const defaultConfigPath = "configs/core.yaml"

const usageText = `Icarosu - 微内核 AI 聊天机器人 CLI

用法:
  icarosu [--config configs/core.yaml] <command> [flags]

命令:
  chat                     本地直接对话（stdin/stdout，支持 /help /clear /exit）
  ask [text...]            单次提问并输出回复；无 text 时从 stdin 读取
  serve                    常驻运行并启动 WebUI（适配器在 WebUI 中管理）
  config init              初始化配置模板
  config validate          校验配置
  config show              显示生效配置（敏感字段脱敏）
  version                  显示版本
  help                     显示帮助

常用参数:
  --config <path>          核心配置文件（默认 configs/core.yaml）

chat:
  icarosu chat [--config <path>]

ask:
  icarosu ask [--config <path>] [--json] [text...]

serve:
  icarosu serve [--config <path>]

config:
  icarosu config init [--dir configs] [--force]
  icarosu config validate [--config <path>]
  icarosu config show [--config <path>] [--json]
`

// Run 执行 CLI 命令并返回进程退出码。
func Run(ctx context.Context, args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	if stdin == nil {
		stdin = strings.NewReader("")
	}
	if stdout == nil {
		stdout = io.Discard
	}
	if stderr == nil {
		stderr = io.Discard
	}
	globalConfig := defaultConfigPath
	rest := args
	for len(rest) > 0 {
		arg := rest[0]
		if arg == "--" {
			rest = rest[1:]
			break
		}
		if !strings.HasPrefix(arg, "-") || arg == "-" {
			break
		}
		switch {
		case arg == "-h" || arg == "--help":
			fmt.Fprint(stdout, usageText)
			return 0
		case arg == "--config" || arg == "-config":
			if len(rest) < 2 {
				fmt.Fprintln(stderr, "error: --config requires a path")
				return 2
			}
			globalConfig = rest[1]
			rest = rest[2:]
		case strings.HasPrefix(arg, "--config="):
			globalConfig = strings.TrimPrefix(arg, "--config=")
			rest = rest[1:]
		default:
			fmt.Fprintf(stderr, "error: unknown global flag %q\n", arg)
			fmt.Fprint(stderr, usageText)
			return 2
		}
	}
	if len(rest) == 0 {
		fmt.Fprint(stdout, usageText)
		return 0
	}
	cmd := rest[0]
	cmdArgs := rest[1:]
	switch cmd {
	case "help", "-h", "--help":
		fmt.Fprint(stdout, usageText)
		return 0
	case "version", "--version", "-v":
		fmt.Fprintf(stdout, "icarosu %s\n", Version)
		return 0
	case "chat":
		return runChat(ctx, globalConfig, cmdArgs, stdin, stdout, stderr)
	case "ask":
		return runAsk(ctx, globalConfig, cmdArgs, stdin, stdout, stderr)
	case "serve":
		return runServe(ctx, globalConfig, cmdArgs, stdout, stderr)
	case "config":
		return runConfig(ctx, globalConfig, cmdArgs, stdout, stderr)
	default:
		fmt.Fprintf(stderr, "error: unknown command %q\n", cmd)
		fmt.Fprint(stderr, usageText)
		return 2
	}
}

func runChat(ctx context.Context, defaultCfg string, args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	fs := newFlagSet("chat", stderr)
	cfgPath := fs.String("config", defaultCfg, "path to core config file")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if fs.NArg() > 0 {
		fmt.Fprintf(stderr, "error: chat takes no positional arguments, got %q\n", fs.Args())
		return 2
	}
	cfg, err := config.Load(*cfgPath)
	if err != nil {
		fmt.Fprintf(stderr, "error: load config: %v\n", err)
		return 1
	}
	log, _ := logger.NewRuntime(cfg.Log.Level, stderr, 2000)
	rt, err := runtime.New(cfg, runtime.Options{
		Adapter: runtime.AdapterLocal,
		In:      stdin,
		Out:     stdout,
		Logger:  log,
	})
	if err != nil {
		fmt.Fprintf(stderr, "error: init runtime: %v\n", err)
		return 1
	}
	if err := rt.Start(ctx); err != nil {
		stopRuntime(rt, log)
		fmt.Fprintf(stderr, "error: start runtime: %v\n", err)
		return 1
	}
	log.Info("runtime started", "mode", "local", "model", cfg.LLM.Model)
	done := rt.LocalAdapter().Done()
	select {
	case <-ctx.Done():
	case <-done:
	}
	log.Info("shutting down runtime")
	stopRuntime(rt, log)
	return 0
}

func runAsk(ctx context.Context, defaultCfg string, args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	fs := newFlagSet("ask", stderr)
	cfgPath := fs.String("config", defaultCfg, "path to core config file")
	asJSON := fs.Bool("json", false, "output structured JSON result")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	text := strings.Join(fs.Args(), " ")
	if strings.TrimSpace(text) == "" {
		data, err := io.ReadAll(stdin)
		if err != nil {
			fmt.Fprintf(stderr, "error: read stdin: %v\n", err)
			return 1
		}
		text = string(data)
	}
	if strings.TrimSpace(text) == "" {
		fmt.Fprintln(stderr, "error: ask requires text argument or stdin input")
		return 2
	}
	cfg, err := config.Load(*cfgPath)
	if err != nil {
		fmt.Fprintf(stderr, "error: load config: %v\n", err)
		return 1
	}
	log, _ := logger.NewRuntime(cfg.Log.Level, stderr, 2000)
	rt, err := runtime.New(cfg, runtime.Options{
		Adapter: runtime.AdapterLocal,
		In:      strings.NewReader(""),
		Out:     io.Discard,
		Logger:  log,
	})
	if err != nil {
		fmt.Fprintf(stderr, "error: init runtime: %v\n", err)
		return 1
	}
	if err := rt.Start(ctx); err != nil {
		stopRuntime(rt, log)
		fmt.Fprintf(stderr, "error: start runtime: %v\n", err)
		return 1
	}
	defer stopRuntime(rt, log)

	res, err := rt.Ask(ctx, text)
	if err != nil {
		fmt.Fprintf(stderr, "error: ask: %v\n", err)
		return 1
	}
	if *asJSON {
		data, err := json.Marshal(res)
		if err != nil {
			fmt.Fprintf(stderr, "error: encode result: %v\n", err)
			return 1
		}
		fmt.Fprintln(stdout, string(data))
		return 0
	}
	if res.Text != "" {
		fmt.Fprintln(stdout, res.Text)
	}
	return 0
}

func runServe(ctx context.Context, defaultCfg string, args []string, stdout, stderr io.Writer) int {
	fs := newFlagSet("serve", stderr)
	cfgPath := fs.String("config", defaultCfg, "path to core config file")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if fs.NArg() > 0 {
		fmt.Fprintf(stderr, "error: serve takes no positional arguments, got %q\n", fs.Args())
		return 2
	}
	cfg, err := config.Load(*cfgPath)
	if err != nil {
		fmt.Fprintf(stderr, "error: load config: %v\n", err)
		return 1
	}
	rt, err := runtime.New(cfg, runtime.Options{
		Adapter:    runtime.AdapterNone,
		WebUI:      true,
		LogWriter:  stderr,
		ConfigPath: *cfgPath,
	})
	if err != nil {
		fmt.Fprintf(stderr, "error: init runtime: %v\n", err)
		return 1
	}
	log := rt.Logger()
	if err := rt.Start(ctx); err != nil {
		stopRuntime(rt, log)
		fmt.Fprintf(stderr, "error: start runtime: %v\n", err)
		return 1
	}
	webuiCfg := webuiplugin.DefaultConfig()
	if _, err := cfg.Plugin("interface.webui", &webuiCfg); err != nil {
		log.Warn("decode webui config failed", "error", err)
	}
	tokenState := "not set"
	if webuiCfg.Token != "" {
		tokenState = "set"
	}
	adapterSummary := "none"
	if statuses := rt.AdapterStatuses(); len(statuses) > 0 {
		parts := make([]string, 0, len(statuses))
		for _, st := range statuses {
			parts = append(parts, st.ID+"="+st.State)
		}
		adapterSummary = strings.Join(parts, ", ")
	}
	fmt.Fprintf(stdout, "Icarosu server started\n")
	fmt.Fprintf(stdout, "  config:   %s\n", *cfgPath)
	fmt.Fprintf(stdout, "  webui:    http://%s (token: %s)\n", rt.WebUIAddr(), tokenState)
	fmt.Fprintf(stdout, "  adapters: %s\n", adapterSummary)
	fmt.Fprintf(stdout, "  log:      %s (stderr)\n", cfg.Log.Level)
	if f, ok := stdout.(interface{ Sync() error }); ok {
		_ = f.Sync()
	}
	log.Info("runtime started", "mode", "serve", "model", cfg.LLM.Model, "webui_addr", rt.WebUIAddr())
	<-ctx.Done()
	log.Info("shutting down runtime")
	stopRuntime(rt, log)
	return 0
}

func runConfig(ctx context.Context, defaultCfg string, args []string, stdout, stderr io.Writer) int {
	if len(args) == 0 {
		fmt.Fprintln(stderr, "error: config requires a subcommand: init | validate | show")
		return 2
	}
	sub := args[0]
	subArgs := args[1:]
	switch sub {
	case "init":
		return runConfigInit(subArgs, stdout, stderr)
	case "validate":
		return runConfigValidate(ctx, defaultCfg, subArgs, stdout, stderr)
	case "show":
		return runConfigShow(ctx, defaultCfg, subArgs, stdout, stderr)
	default:
		fmt.Fprintf(stderr, "error: unknown config subcommand %q\n", sub)
		return 2
	}
}

func runConfigInit(args []string, stdout, stderr io.Writer) int {
	fs := newFlagSet("config init", stderr)
	dir := fs.String("dir", "configs", "target config directory")
	force := fs.Bool("force", false, "overwrite existing files")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if fs.NArg() > 0 {
		fmt.Fprintf(stderr, "error: config init takes no positional arguments, got %q\n", fs.Args())
		return 2
	}
	files := []struct {
		path string
		data []byte
	}{
		{filepath.Join(*dir, "core.yaml"), configs.CoreExample},
		{filepath.Join(*dir, "providers.yaml"), configs.ProvidersExample},
		{filepath.Join(*dir, "plugins", "README.md"), configs.PluginsREADME},
	}
	if err := os.MkdirAll(filepath.Join(*dir, "plugins"), 0o755); err != nil {
		fmt.Fprintf(stderr, "error: create config dir: %v\n", err)
		return 1
	}
	for _, f := range files {
		if _, err := os.Stat(f.path); err == nil && !*force {
			fmt.Fprintf(stdout, "skip %s (exists; use --force to overwrite)\n", f.path)
			continue
		} else if err != nil && !errors.Is(err, os.ErrNotExist) {
			fmt.Fprintf(stderr, "error: stat %s: %v\n", f.path, err)
			return 1
		}
		if err := os.WriteFile(f.path, f.data, 0o644); err != nil {
			fmt.Fprintf(stderr, "error: write %s: %v\n", f.path, err)
			return 1
		}
		fmt.Fprintf(stdout, "wrote %s\n", f.path)
	}
	return 0
}

func runConfigValidate(ctx context.Context, defaultCfg string, args []string, stdout, stderr io.Writer) int {
	fs := newFlagSet("config validate", stderr)
	cfgPath := fs.String("config", defaultCfg, "path to core config file")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	cfg, err := config.Load(*cfgPath)
	if err != nil {
		fmt.Fprintf(stderr, "error: %v\n", err)
		return 1
	}
	if err := cfg.Validate(); err != nil {
		fmt.Fprintf(stderr, "error: validate config: %v\n", err)
		return 1
	}
	fmt.Fprintf(stdout, "config valid: %s\n", *cfgPath)
	return 0
}

func runConfigShow(ctx context.Context, defaultCfg string, args []string, stdout, stderr io.Writer) int {
	fs := newFlagSet("config show", stderr)
	cfgPath := fs.String("config", defaultCfg, "path to core config file")
	asJSON := fs.Bool("json", false, "output JSON")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	cfg, err := config.Load(*cfgPath)
	if err != nil {
		fmt.Fprintf(stderr, "error: %v\n", err)
		return 1
	}
	redacted := cfg.Redacted()
	if *asJSON {
		data, err := json.MarshalIndent(configView(redacted), "", "  ")
		if err != nil {
			fmt.Fprintf(stderr, "error: encode config: %v\n", err)
			return 1
		}
		fmt.Fprintln(stdout, string(data))
		return 0
	}
	data, err := yaml.Marshal(redacted)
	if err != nil {
		fmt.Fprintf(stderr, "error: encode config: %v\n", err)
		return 1
	}
	_, _ = stdout.Write(data)
	return 0
}

func configView(c *config.Config) map[string]any {
	out := map[string]any{
		"version":        c.Version,
		"providers_file": c.ProvidersFile,
		"plugins_dir":    c.PluginsDir,
		"log":            c.Log,
		"store":          c.Store,
		"queue":          c.Queue,
		"context":        c.Context,
		"providers":      c.Providers,
		"llm":            c.LLM,
		"vlm":            c.VLM,
	}
	plugins := make(map[string]any, len(c.Plugins))
	for id, node := range c.Plugins {
		var v any
		if err := node.Decode(&v); err == nil {
			plugins[id] = v
		}
	}
	out["plugins"] = plugins
	external := make(map[string]any, len(c.External))
	for id, node := range c.External {
		var v any
		if err := node.Decode(&v); err == nil {
			external[id] = v
		}
	}
	out["external_plugins"] = external
	return out
}

func newFlagSet(name string, stderr io.Writer) *flag.FlagSet {
	fs := flag.NewFlagSet(name, flag.ContinueOnError)
	fs.SetOutput(stderr)
	return fs
}

func stopRuntime(rt *runtime.Runtime, log interface {
	Warn(msg string, args ...any)
}) {
	stopCtx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	if err := rt.Stop(stopCtx); err != nil {
		log.Warn("stop runtime", "error", err)
	}
}
