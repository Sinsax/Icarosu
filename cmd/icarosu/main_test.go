package main

import (
	"testing"

	"gopkg.in/yaml.v3"

	"icarosu/internal/config"
)

func TestLoadPluginConfigFromPluginsSection(t *testing.T) {
	cfg := &config.Config{}
	var node yaml.Node
	if err := yaml.Unmarshal([]byte("name: 测试\nspeaking_style: 短句\n"), &node); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	cfg.Plugins = map[string]yaml.Node{"persona.default": *node.Content[0]}
	var out struct {
		Name          string `json:"name"`
		SpeakingStyle string `json:"speaking_style"`
	}
	if err := loadPluginConfig(cfg, "persona.default", &out); err != nil {
		t.Fatalf("loadPluginConfig: %v", err)
	}
	if out.Name != "测试" || out.SpeakingStyle != "短句" {
		t.Fatalf("unexpected config: %+v", out)
	}
}

func TestLoadPluginConfigFallsBackToMainConfig(t *testing.T) {
	cfg := &config.Config{}
	cfg.Bot.Name = "小智"
	var out struct {
		Name string `json:"name"`
	}
	if err := loadPluginConfig(cfg, "persona.default", &out); err != nil {
		t.Fatalf("loadPluginConfig: %v", err)
	}
	if out.Name != "小智" {
		t.Fatalf("expected fallback name, got %q", out.Name)
	}
}

func TestLoadPluginConfigPersonaSystemPromptFallback(t *testing.T) {
	cfg := &config.Config{}
	cfg.Bot.SystemPrompt = "你是自定义提示词"
	var out struct {
		SystemPrompt string `json:"system_prompt"`
	}
	if err := loadPluginConfig(cfg, "persona.default", &out); err != nil {
		t.Fatalf("loadPluginConfig: %v", err)
	}
	if out.SystemPrompt != "你是自定义提示词" {
		t.Fatalf("system_prompt fallback missing: %+v", out)
	}
}
