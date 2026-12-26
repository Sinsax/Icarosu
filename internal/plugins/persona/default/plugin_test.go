package persona_test

import (
	"context"
	"strings"
	"testing"

	"icarosu/internal/plugins/persona/default"
	"icarosu/internal/sdk"
)

func TestPersonaBuildsPrompt(t *testing.T) {
	p := persona.New().(*persona.Plugin)
	blocks, err := p.Provide(context.Background(), &sdk.Turn{})
	if err != nil {
		t.Fatalf("Provide: %v", err)
	}
	if len(blocks) != 1 || blocks[0].Source != "persona" || !strings.Contains(blocks[0].Content, "普通群友") {
		t.Fatalf("unexpected blocks: %+v", blocks)
	}
	if !strings.Contains(blocks[0].Content, "伊卡洛斯") {
		t.Fatalf("default name missing: %q", blocks[0].Content)
	}
}

func TestSystemPromptOverridesStructuredFields(t *testing.T) {
	p := persona.NewWithConfig(persona.Config{
		SystemPrompt: "你是测试助手",
		Name:         "伊卡洛斯",
		Personality:  "开朗",
	}).(*persona.Plugin)
	blocks, err := p.Provide(context.Background(), &sdk.Turn{})
	if err != nil {
		t.Fatalf("Provide: %v", err)
	}
	if len(blocks) != 1 || blocks[0].Content != "你是测试助手" {
		t.Fatalf("explicit system_prompt should win, got %+v", blocks)
	}
}

func TestEmptyConfigFallsBackToDefault(t *testing.T) {
	p := persona.NewWithConfig(persona.Config{}).(*persona.Plugin)
	blocks, err := p.Provide(context.Background(), &sdk.Turn{})
	if err != nil {
		t.Fatalf("Provide: %v", err)
	}
	if len(blocks) != 1 || !strings.Contains(blocks[0].Content, "伊卡洛斯") {
		t.Fatalf("empty config should use default persona, got %+v", blocks)
	}
}
