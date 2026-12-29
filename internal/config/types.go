package config

import "gopkg.in/yaml.v3"

// CurrentVersion 是新版配置的唯一支持版本。
const CurrentVersion = 1

// Config 是 core.yaml 加上解析后的 providers 与外部插件配置。
type Config struct {
	Version       int                       `yaml:"version" json:"version"`
	ProvidersFile string                    `yaml:"providers_file,omitempty" json:"providers_file,omitempty"`
	PluginsDir    string                    `yaml:"plugins_dir,omitempty" json:"plugins_dir,omitempty"`
	Log           LogConfig                 `yaml:"log" json:"log"`
	Store         StoreConfig               `yaml:"store" json:"store"`
	Queue         QueueConfig               `yaml:"queue" json:"queue"`
	Context       ContextConfig             `yaml:"context" json:"context"`
	Providers     map[string]ProviderConfig `yaml:"providers,omitempty" json:"providers,omitempty"`
	LLM           LLMConfig                 `yaml:"llm" json:"llm"`
	VLM           VLMConfig                 `yaml:"vlm" json:"vlm"`
	Plugins       map[string]yaml.Node      `yaml:"plugins,omitempty" json:"-"`
	External      map[string]yaml.Node      `yaml:"external_plugins,omitempty" json:"-"`
}

// LogConfig 控制日志级别。
type LogConfig struct {
	Level string `yaml:"level" json:"level"`
}

// StoreConfig 是长期存储配置。
type StoreConfig struct {
	Driver string `yaml:"driver" json:"driver"`
	DSN    string `yaml:"dsn" json:"dsn"`
}

// QueueConfig 控制调度器并发与队列缓冲。
type QueueConfig struct {
	Workers int `yaml:"workers" json:"workers"`
	Buffer  int `yaml:"buffer" json:"buffer"`
}

// ContextConfig 控制回合上下文预算。
type ContextConfig struct {
	MaxTokens int `yaml:"max_tokens" json:"max_tokens"`
}

// ProviderModel 是 Provider 声明的可用模型。
type ProviderModel struct {
	Name string `yaml:"name" json:"name"`
	Kind string `yaml:"kind" json:"kind"`
}

// ProviderConfig 是一个 OpenAI 兼容 Provider。
type ProviderConfig struct {
	BaseURL string          `yaml:"base_url" json:"base_url"`
	APIKey  string          `yaml:"api_key" json:"api_key"`
	Models  []ProviderModel `yaml:"models,omitempty" json:"models,omitempty"`
}

// LLMConfig 是对话模型的有效配置；BaseURL/APIKey 由 provider 解析得到。
type LLMConfig struct {
	Provider       string  `yaml:"provider" json:"provider"`
	BaseURL        string  `yaml:"base_url" json:"base_url"`
	APIKey         string  `yaml:"api_key" json:"api_key"`
	Model          string  `yaml:"model" json:"model"`
	Temperature    float64 `yaml:"temperature" json:"temperature"`
	MaxTokens      int     `yaml:"max_tokens" json:"max_tokens"`
	TimeoutSeconds int     `yaml:"timeout_seconds" json:"timeout_seconds"`
	LogCache       bool    `yaml:"log_cache" json:"log_cache"`
}

// VLMConfig 是视觉模型的有效配置；为空时关闭图片理解。
type VLMConfig struct {
	Provider       string `yaml:"provider" json:"provider"`
	BaseURL        string `yaml:"base_url" json:"base_url"`
	APIKey         string `yaml:"api_key" json:"api_key"`
	Model          string `yaml:"model" json:"model"`
	TimeoutSeconds int    `yaml:"timeout_seconds" json:"timeout_seconds"`
	Prompt         string `yaml:"prompt" json:"prompt"`
}
