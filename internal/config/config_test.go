package config_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"icarosu/internal/config"
)

func writeFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatalf("write %s: %v", path, err)
	}
}

func newConfigDir(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	writeFile(t, filepath.Join(dir, "core.yaml"), `version: 1
providers_file: "providers.yaml"
plugins_dir: "plugins"
log:
  level: "debug"
store:
  driver: "sqlite"
  dsn: "data/test.db"
queue:
  workers: 2
  buffer: 16
context:
  max_tokens: 2048
plugins:
  persona.default:
    name: "测试人格"
    speaking_style: "短句"
`)
	writeFile(t, filepath.Join(dir, "providers.yaml"), `providers:
  test:
    base_url: "https://api.example.com/v1"
    api_key: "provider-key"
    models:
      - name: "chat-model"
        kind: "llm"
      - name: "vision-model"
        kind: "vlm"
llm:
  provider: "test"
  model: "chat-model"
  temperature: 0.5
  max_tokens: 200
  timeout_seconds: 10
  log_cache: true
vlm:
  provider: "test"
  model: "vision-model"
  timeout_seconds: 20
  prompt: "describe"
`)
	writeFile(t, filepath.Join(dir, "plugins", "example.echo.yaml"), "prefix: \"echo: \"\ncount: 3\n")
	return dir
}

func TestLoadNewConfigAndDefaults(t *testing.T) {
	dir := newConfigDir(t)
	path := filepath.Join(dir, "core.yaml")
	cfg, err := config.Load(path)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if cfg.Version != 1 || cfg.Log.Level != "debug" || cfg.Queue.Workers != 2 || cfg.Queue.Buffer != 16 {
		t.Fatalf("unexpected core config: %+v", cfg)
	}
	if cfg.Context.MaxTokens != 2048 {
		t.Fatalf("unexpected context config: %+v", cfg.Context)
	}
	if cfg.LLM.Provider != "test" || cfg.LLM.BaseURL != "https://api.example.com/v1" || cfg.LLM.APIKey != "provider-key" || cfg.LLM.Model != "chat-model" {
		t.Fatalf("unexpected llm: %+v", cfg.LLM)
	}
	if cfg.VLM.Provider != "test" || cfg.VLM.BaseURL != "https://api.example.com/v1" || cfg.VLM.APIKey != "provider-key" || cfg.VLM.Model != "vision-model" {
		t.Fatalf("unexpected vlm: %+v", cfg.VLM)
	}

	var persona struct {
		Name          string `json:"name"`
		SpeakingStyle string `json:"speaking_style"`
		Personality   string `json:"personality"`
	}
	found, err := cfg.Plugin("persona.default", &persona)
	if err != nil || !found {
		t.Fatalf("Plugin persona.default: found=%v err=%v", found, err)
	}
	if persona.Name != "测试人格" || persona.SpeakingStyle != "短句" {
		t.Fatalf("unexpected persona: %+v", persona)
	}

	var echo struct {
		Prefix string `json:"prefix"`
		Count  int    `json:"count"`
	}
	found, err = cfg.Plugin("example.echo", &echo)
	if err != nil || !found {
		t.Fatalf("Plugin example.echo: found=%v err=%v", found, err)
	}
	if echo.Prefix != "echo: " || echo.Count != 3 {
		t.Fatalf("unexpected external plugin config: %+v", echo)
	}

	var missing struct{}
	found, err = cfg.Plugin("unknown.plugin", &missing)
	if err != nil || found {
		t.Fatalf("unknown plugin should not be found: found=%v err=%v", found, err)
	}
}

func TestLoadDoesNotWriteFiles(t *testing.T) {
	dir := newConfigDir(t)
	corePath := filepath.Join(dir, "core.yaml")
	providersPath := filepath.Join(dir, "providers.yaml")
	beforeCore, _ := os.ReadFile(corePath)
	beforeProviders, _ := os.ReadFile(providersPath)

	if _, err := config.Load(corePath); err != nil {
		t.Fatalf("Load: %v", err)
	}
	afterCore, _ := os.ReadFile(corePath)
	afterProviders, _ := os.ReadFile(providersPath)
	if string(beforeCore) != string(afterCore) || string(beforeProviders) != string(afterProviders) {
		t.Fatal("Load must not rewrite config files")
	}
	if _, err := os.Stat(corePath + ".bak"); !os.IsNotExist(err) {
		t.Fatalf("Load must not create .bak: %v", err)
	}
}

func TestLoadRejectsOldV12Config(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "config.yaml")
	writeFile(t, path, `version: 12
llm_config_file: "llm.local.yaml"
bot:
  name: "旧配置"
`)
	_, err := config.Load(path)
	if err == nil {
		t.Fatal("expected old v12 config to be rejected")
	}
	if !strings.Contains(err.Error(), "version 12") {
		t.Fatalf("expected version 12 error, got %v", err)
	}
}

func TestLoadRejectsUnknownTopLevelField(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "core.yaml")
	writeFile(t, path, `version: 1
bot:
  name: "旧字段"
`)
	_, err := config.Load(path)
	if err == nil || !strings.Contains(err.Error(), "unknown top-level field") {
		t.Fatalf("expected unknown field error, got %v", err)
	}
}

func TestLoadRejectsUnknownProviderAndModelMismatch(t *testing.T) {
	dir := newConfigDir(t)
	providersPath := filepath.Join(dir, "providers.yaml")
	writeFile(t, providersPath, `providers:
  test:
    base_url: "https://api.example.com/v1"
    models:
      - name: "chat-model"
        kind: "llm"
llm:
  provider: "missing"
  model: "chat-model"
`)
	if _, err := config.Load(filepath.Join(dir, "core.yaml")); err == nil || !strings.Contains(err.Error(), "not defined in providers") {
		t.Fatalf("expected unknown provider error, got %v", err)
	}

	writeFile(t, providersPath, `providers:
  test:
    base_url: "https://api.example.com/v1"
    models:
      - name: "chat-model"
        kind: "llm"
llm:
  provider: "test"
  model: "other-model"
`)
	if _, err := config.Load(filepath.Join(dir, "core.yaml")); err == nil || !strings.Contains(err.Error(), "does not list llm model") {
		t.Fatalf("expected model mismatch error, got %v", err)
	}

	writeFile(t, providersPath, `providers:
  test:
    base_url: "https://api.example.com/v1"
    models:
      - name: "vision-model"
        kind: "vlm"
llm:
  provider: "test"
  model: "vision-model"
`)
	if _, err := config.Load(filepath.Join(dir, "core.yaml")); err == nil || !strings.Contains(err.Error(), "does not list llm model") {
		t.Fatalf("expected kind mismatch error, got %v", err)
	}
}

func TestLoadRejectsNonMappingPluginConfig(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "core.yaml")
	writeFile(t, path, `version: 1
providers_file: ""
plugins_dir: ""
plugins:
  persona.default: "not-a-mapping"
`)
	if _, err := config.Load(path); err == nil || !strings.Contains(err.Error(), "must be a mapping") {
		t.Fatalf("expected mapping error, got %v", err)
	}

	path2 := filepath.Join(dir, "core2.yaml")
	writeFile(t, path2, `version: 1
providers_file: ""
plugins_dir: "plugins"
`)
	writeFile(t, filepath.Join(dir, "plugins", "bad.yaml"), "- a\n- b\n")
	if _, err := config.Load(path2); err == nil || !strings.Contains(err.Error(), "must be a mapping") {
		t.Fatalf("expected external mapping error, got %v", err)
	}
}

func TestLoadAllowsDisabledVLM(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "core.yaml")
	writeFile(t, path, `version: 1
providers_file: "providers.yaml"
`)
	writeFile(t, filepath.Join(dir, "providers.yaml"), `providers:
  deepseek:
    base_url: "https://api.deepseek.com/v1"
    api_key: ""
    models:
      - name: "deepseek-chat"
        kind: "llm"
llm:
  provider: "deepseek"
  model: "deepseek-chat"
`)
	cfg, err := config.Load(path)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if cfg.VLM.Provider != "" || cfg.VLM.Model != "" || cfg.VLM.BaseURL != "" {
		t.Fatalf("vlm should be disabled when omitted, got %+v", cfg.VLM)
	}
}

func TestDefaultConfigIsValid(t *testing.T) {
	cfg := config.Default()
	if err := cfg.Validate(); err != nil {
		t.Fatalf("Default should validate: %v", err)
	}
	if cfg.Context.MaxTokens != 3000 {
		t.Fatalf("unexpected default context max tokens: %d", cfg.Context.MaxTokens)
	}
	if cfg.LLM.Provider != "deepseek" || cfg.LLM.BaseURL != "https://api.deepseek.com/v1" || cfg.LLM.Model != "deepseek-chat" {
		t.Fatalf("unexpected default llm: %+v", cfg.LLM)
	}
}

func TestRedactedHidesSecrets(t *testing.T) {
	dir := newConfigDir(t)
	writeFile(t, filepath.Join(dir, "plugins", "example.secret.yaml"), `api_key: "plugin-key"
access_token: "plugin-token"
nested:
  token: "nested-token"
  keep: "visible"
`)
	cfg, err := config.Load(filepath.Join(dir, "core.yaml"))
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	redacted := cfg.Redacted()
	if redacted.LLM.APIKey != "***" || redacted.VLM.APIKey != "***" {
		t.Fatalf("llm/vlm keys not redacted: %+v %+v", redacted.LLM, redacted.VLM)
	}
	if redacted.Providers["test"].APIKey != "***" {
		t.Fatalf("provider key not redacted: %+v", redacted.Providers["test"])
	}
	if cfg.LLM.APIKey != "provider-key" || cfg.Providers["test"].APIKey != "provider-key" {
		t.Fatal("Redacted must not mutate original config")
	}
	var secret struct {
		APIKey      string `json:"api_key"`
		AccessToken string `json:"access_token"`
		Nested      struct {
			Token string `json:"token"`
			Keep  string `json:"keep"`
		} `json:"nested"`
	}
	if found, err := redacted.Plugin("example.secret", &secret); err != nil || !found {
		t.Fatalf("Plugin secret: found=%v err=%v", found, err)
	}
	if secret.APIKey != "***" || secret.AccessToken != "***" || secret.Nested.Token != "***" || secret.Nested.Keep != "visible" {
		t.Fatalf("plugin secret not redacted: %+v", secret)
	}
}

func TestLoadRejectsInvalidContextMaxTokens(t *testing.T) {
	dir := newConfigDir(t)
	path := filepath.Join(dir, "core.yaml")
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read core: %v", err)
	}
	writeFile(t, path, strings.Replace(string(raw), "max_tokens: 2048", "max_tokens: 0", 1))
	if _, err := config.Load(path); err == nil || !strings.Contains(err.Error(), "context.max_tokens") {
		t.Fatalf("expected context.max_tokens validation error, got %v", err)
	}
}

func TestLoadDefaultsContextMaxTokensWhenOmitted(t *testing.T) {
	dir := newConfigDir(t)
	path := filepath.Join(dir, "core.yaml")
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read core: %v", err)
	}
	text := strings.Replace(string(raw), "context:\n  max_tokens: 2048\n", "", 1)
	writeFile(t, path, text)
	cfg, err := config.Load(path)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if cfg.Context.MaxTokens != 3000 {
		t.Fatalf("expected default 3000, got %d", cfg.Context.MaxTokens)
	}
}
