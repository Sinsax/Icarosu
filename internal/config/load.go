package config

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"gopkg.in/yaml.v3"
)

var (
	coreTopLevelKeys      = map[string]bool{"version": true, "providers_file": true, "plugins_dir": true, "log": true, "store": true, "queue": true, "context": true, "plugins": true}
	providersTopLevelKeys = map[string]bool{"providers": true, "llm": true, "vlm": true}
)

// Load 读取 core.yaml（version 1），并解析 providers 文件与外部插件配置。
// Load 只读，不会改写任何配置文件。
func Load(path string) (*Config, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, fmt.Errorf("config file %q not found: %w", path, err)
		}
		return nil, err
	}
	root, err := parseRoot(data, path)
	if err != nil {
		return nil, err
	}
	version, err := readVersion(root)
	if err != nil {
		return nil, err
	}
	if version != CurrentVersion {
		if version == 12 {
			return nil, fmt.Errorf("unsupported config version 12: old v12 config is no longer supported; create a new config from configs/core.example.yaml (version %d)", CurrentVersion)
		}
		return nil, fmt.Errorf("unsupported config version %d: expected version %d", version, CurrentVersion)
	}
	if err := checkTopLevelKeys(root, coreTopLevelKeys, path); err != nil {
		return nil, err
	}

	def := Default()
	raw := coreFile{
		Version:       def.Version,
		ProvidersFile: def.ProvidersFile,
		PluginsDir:    def.PluginsDir,
		Log:           def.Log,
		Store:         def.Store,
		Queue:         def.Queue,
		Context:       def.Context,
	}
	if err := decodeStrict(data, &raw, path); err != nil {
		return nil, err
	}
	cfg := &Config{
		Version:       raw.Version,
		ProvidersFile: raw.ProvidersFile,
		PluginsDir:    raw.PluginsDir,
		Log:           raw.Log,
		Store:         raw.Store,
		Queue:         raw.Queue,
		Context:       raw.Context,
		Plugins:       raw.Plugins,
		External:      map[string]yaml.Node{},
	}
	if cfg.Plugins == nil {
		cfg.Plugins = map[string]yaml.Node{}
	}

	baseDir := filepath.Dir(path)
	if cfg.ProvidersFile != "" {
		providersPath := resolvePath(baseDir, cfg.ProvidersFile)
		if err := loadProvidersFile(cfg, providersPath); err != nil {
			return nil, err
		}
	} else {
		cfg.Providers = map[string]ProviderConfig{}
	}
	if cfg.PluginsDir != "" {
		if err := loadExternalPlugins(cfg, resolvePath(baseDir, cfg.PluginsDir)); err != nil {
			return nil, err
		}
	}
	if err := cfg.Validate(); err != nil {
		return nil, fmt.Errorf("validate config %q: %w", path, err)
	}
	return cfg, nil
}

type coreFile struct {
	Version       int                  `yaml:"version"`
	ProvidersFile string               `yaml:"providers_file"`
	PluginsDir    string               `yaml:"plugins_dir"`
	Log           LogConfig            `yaml:"log"`
	Store         StoreConfig          `yaml:"store"`
	Queue         QueueConfig          `yaml:"queue"`
	Context       ContextConfig        `yaml:"context"`
	Plugins       map[string]yaml.Node `yaml:"plugins"`
}

type fileLLMConfig struct {
	Provider       string  `yaml:"provider"`
	Model          string  `yaml:"model"`
	Temperature    float64 `yaml:"temperature"`
	MaxTokens      int     `yaml:"max_tokens"`
	TimeoutSeconds int     `yaml:"timeout_seconds"`
	LogCache       bool    `yaml:"log_cache"`
}

type fileVLMConfig struct {
	Provider       string `yaml:"provider"`
	Model          string `yaml:"model"`
	TimeoutSeconds int    `yaml:"timeout_seconds"`
	Prompt         string `yaml:"prompt"`
}

type providersFile struct {
	Providers map[string]ProviderConfig `yaml:"providers"`
	LLM       fileLLMConfig             `yaml:"llm"`
	VLM       fileVLMConfig             `yaml:"vlm"`
}

func loadProvidersFile(cfg *Config, path string) error {
	data, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return fmt.Errorf("providers file %q not found: %w", path, err)
		}
		return fmt.Errorf("load providers file %q: %w", path, err)
	}
	root, err := parseRoot(data, path)
	if err != nil {
		return err
	}
	if err := checkTopLevelKeys(root, providersTopLevelKeys, path); err != nil {
		return err
	}
	def := Default()
	raw := providersFile{
		Providers: map[string]ProviderConfig{},
		LLM: fileLLMConfig{
			Provider:       def.LLM.Provider,
			Model:          def.LLM.Model,
			Temperature:    def.LLM.Temperature,
			MaxTokens:      def.LLM.MaxTokens,
			TimeoutSeconds: def.LLM.TimeoutSeconds,
			LogCache:       def.LLM.LogCache,
		},
		VLM: fileVLMConfig{
			Provider:       def.VLM.Provider,
			Model:          def.VLM.Model,
			TimeoutSeconds: def.VLM.TimeoutSeconds,
			Prompt:         def.VLM.Prompt,
		},
	}
	if err := decodeStrict(data, &raw, path); err != nil {
		return err
	}
	if raw.Providers == nil {
		raw.Providers = map[string]ProviderConfig{}
	}
	cfg.Providers = raw.Providers
	cfg.LLM = LLMConfig{
		Provider:       raw.LLM.Provider,
		Model:          raw.LLM.Model,
		Temperature:    raw.LLM.Temperature,
		MaxTokens:      raw.LLM.MaxTokens,
		TimeoutSeconds: raw.LLM.TimeoutSeconds,
		LogCache:       raw.LLM.LogCache,
	}
	vlmNode := findMappingValue(root, "vlm")
	if vlmNode == nil || vlmNode.Kind != yaml.MappingNode {
		cfg.VLM = VLMConfig{}
	} else {
		cfg.VLM = VLMConfig{
			Provider:       raw.VLM.Provider,
			Model:          raw.VLM.Model,
			TimeoutSeconds: raw.VLM.TimeoutSeconds,
			Prompt:         raw.VLM.Prompt,
		}
	}
	if err := resolveConfigProviders(cfg); err != nil {
		return err
	}
	return nil
}

func resolveConfigProviders(cfg *Config) error {
	baseURL, apiKey, err := resolveProvider("llm", cfg.LLM.Provider, cfg.LLM.Model, cfg.Providers)
	if err != nil {
		return err
	}
	cfg.LLM.BaseURL = baseURL
	cfg.LLM.APIKey = apiKey
	if cfg.VLM.Provider == "" && cfg.VLM.Model == "" {
		return nil
	}
	baseURL, apiKey, err = resolveProvider("vlm", cfg.VLM.Provider, cfg.VLM.Model, cfg.Providers)
	if err != nil {
		return err
	}
	cfg.VLM.BaseURL = baseURL
	cfg.VLM.APIKey = apiKey
	return nil
}

// Validate 检查配置是否满足启动条件。
func (c *Config) Validate() error {
	if c == nil {
		return errors.New("config is nil")
	}
	if c.Version != CurrentVersion {
		return fmt.Errorf("unsupported config version %d: expected version %d", c.Version, CurrentVersion)
	}
	switch strings.ToLower(c.Log.Level) {
	case "debug", "info", "warn", "error":
	default:
		return fmt.Errorf("log.level must be one of debug/info/warn/error, got %q", c.Log.Level)
	}
	if c.Queue.Workers <= 0 {
		return fmt.Errorf("queue.workers must be > 0")
	}
	if c.Queue.Buffer <= 0 {
		return fmt.Errorf("queue.buffer must be > 0")
	}
	if c.Context.MaxTokens <= 0 {
		return fmt.Errorf("context.max_tokens must be > 0")
	}
	if c.Store.DSN != "" {
		if c.Store.Driver == "" {
			return fmt.Errorf("store.driver must not be empty when store.dsn is set")
		}
		if c.Store.Driver != "sqlite" {
			return fmt.Errorf("unsupported store.driver %q", c.Store.Driver)
		}
	}
	for id, node := range c.Plugins {
		if err := validatePluginNode(id, node); err != nil {
			return err
		}
	}
	for id, node := range c.External {
		if err := validatePluginNode(id, node); err != nil {
			return err
		}
	}
	for name, p := range c.Providers {
		if strings.TrimSpace(name) == "" {
			return fmt.Errorf("provider name must not be empty")
		}
		if strings.TrimSpace(p.BaseURL) == "" {
			return fmt.Errorf("provider %q base_url must not be empty", name)
		}
		for _, m := range p.Models {
			if m.Name == "" {
				return fmt.Errorf("provider %q has a model with empty name", name)
			}
			if m.Kind != "llm" && m.Kind != "vlm" {
				return fmt.Errorf("provider %q model %q kind must be llm or vlm", name, m.Name)
			}
		}
	}
	if err := validateLLM(c.LLM, c.Providers); err != nil {
		return err
	}
	if err := validateVLM(c.VLM, c.Providers); err != nil {
		return err
	}
	return nil
}

func parseRoot(data []byte, path string) (*yaml.Node, error) {
	var doc yaml.Node
	if err := yaml.Unmarshal(data, &doc); err != nil {
		return nil, fmt.Errorf("parse config %q: %w", path, err)
	}
	if len(doc.Content) == 0 {
		return nil, fmt.Errorf("config file %q is empty", path)
	}
	root := doc.Content[0]
	if root.Kind != yaml.MappingNode {
		return nil, fmt.Errorf("config file %q root must be a mapping", path)
	}
	return root, nil
}

func readVersion(root *yaml.Node) (int, error) {
	node := findMappingValue(root, "version")
	if node == nil {
		return 0, fmt.Errorf("config version is missing; expected version %d", CurrentVersion)
	}
	var version int
	if err := node.Decode(&version); err != nil {
		return 0, fmt.Errorf("invalid config version: %w", err)
	}
	return version, nil
}

func checkTopLevelKeys(root *yaml.Node, allowed map[string]bool, path string) error {
	for i := 0; i+1 < len(root.Content); i += 2 {
		key := root.Content[i].Value
		if !allowed[key] {
			if path != "" {
				return fmt.Errorf("config %q has unknown top-level field %q", path, key)
			}
			return fmt.Errorf("unknown top-level field %q", key)
		}
	}
	return nil
}

func decodeStrict(data []byte, dst any, path string) error {
	dec := yaml.NewDecoder(bytes.NewReader(data))
	dec.KnownFields(true)
	if err := dec.Decode(dst); err != nil {
		return fmt.Errorf("parse config %q: %w", path, err)
	}
	if err := dec.Decode(&struct{}{}); err != nil && !errors.Is(err, io.EOF) {
		return fmt.Errorf("parse config %q: %w", path, err)
	}
	return nil
}

func findMappingValue(node *yaml.Node, key string) *yaml.Node {
	if node == nil || node.Kind != yaml.MappingNode {
		return nil
	}
	for i := 0; i+1 < len(node.Content); i += 2 {
		if node.Content[i].Value == key {
			return resolveAlias(node.Content[i+1])
		}
	}
	return nil
}

func resolvePath(baseDir, path string) string {
	if filepath.IsAbs(path) {
		return path
	}
	return filepath.Join(baseDir, path)
}
