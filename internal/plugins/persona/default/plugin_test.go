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

func TestReplyStyleBlockByConversationKind(t *testing.T) {
	p := persona.New().(*persona.Plugin)
	cases := []struct {
		kind string
		want string
	}{
		{"group", "群聊"},
		{"private", "私聊"},
		{"local", "本地直接对话"},
	}
	for _, tc := range cases {
		blocks, err := p.Provide(context.Background(), &sdk.Turn{Event: sdk.Event{Conversation: sdk.Conversation{Kind: tc.kind}}})
		if err != nil {
			t.Fatalf("Provide(%s): %v", tc.kind, err)
		}
		if len(blocks) != 2 || blocks[1].Source != "persona.reply_style" || blocks[1].Priority != 30 || !strings.Contains(blocks[1].Content, tc.want) {
			t.Fatalf("kind %s: unexpected blocks: %+v", tc.kind, blocks)
		}
	}
	// 未知会话类型不追加场景块。
	blocks, _ := p.Provide(context.Background(), &sdk.Turn{Event: sdk.Event{Conversation: sdk.Conversation{Kind: "channel"}}})
	if len(blocks) != 1 {
		t.Fatalf("unknown kind should only return persona: %+v", blocks)
	}
}
