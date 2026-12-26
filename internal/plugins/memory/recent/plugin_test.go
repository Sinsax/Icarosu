package recent_test

import (
	"context"
	"strings"
	"testing"

	"icarosu/internal/plugins/memory/recent"
	"icarosu/internal/sdk"
)

func TestRecentMemory(t *testing.T) {
	p := recent.New().(*recent.Plugin)
	p.Observe(context.Background(), sdk.Event{
		ID:           "e1",
		Kind:         "message.created",
		Conversation: sdk.Conversation{ID: "qq:group:1"},
		Actor:        sdk.Actor{Name: "小明"},
		Parts:        []sdk.Part{{Type: sdk.PartText, Text: "早上好"}},
	})
	blocks, err := p.Provide(context.Background(), &sdk.Turn{Event: sdk.Event{Conversation: sdk.Conversation{ID: "qq:group:1"}}})
	if err != nil {
		t.Fatalf("Provide: %v", err)
	}
	if len(blocks) != 1 || !strings.Contains(blocks[0].Content, "小明: 早上好") {
		t.Fatalf("unexpected blocks: %+v", blocks)
	}
}

func TestRecentMemorySkipsCurrentMessageAndRecordsAssistant(t *testing.T) {
	p := recent.New().(*recent.Plugin)
	conv := sdk.Conversation{ID: "local:main", Kind: "local"}
	p.Observe(context.Background(), sdk.Event{
		ID:           "e1",
		Kind:         "message.created",
		Conversation: conv,
		Actor:        sdk.Actor{Name: "本地用户"},
		Parts:        []sdk.Part{{Type: sdk.PartText, Text: "第一句"}},
	})
	if err := p.AfterTurn(context.Background(), &sdk.Turn{
		Event:   sdk.Event{ID: "e1", Conversation: conv},
		Actions: []sdk.Action{{Parts: []sdk.Part{{Type: sdk.PartText, Text: "第一句回复"}}}},
	}, sdk.TurnResult{}); err != nil {
		t.Fatalf("AfterTurn: %v", err)
	}
	p.Observe(context.Background(), sdk.Event{
		ID:           "e2",
		Kind:         "message.created",
		Conversation: conv,
		Actor:        sdk.Actor{Name: "本地用户"},
		Parts:        []sdk.Part{{Type: sdk.PartText, Text: "第二句"}},
	})
	blocks, err := p.Provide(context.Background(), &sdk.Turn{
		Event: sdk.Event{ID: "e2", Conversation: conv},
	})
	if err != nil {
		t.Fatalf("Provide: %v", err)
	}
	if len(blocks) != 1 {
		t.Fatalf("expected one block, got %+v", blocks)
	}
	content := blocks[0].Content
	if strings.Contains(content, "第二句") {
		t.Fatalf("current message should not be duplicated: %q", content)
	}
	if !strings.Contains(content, "本地用户: 第一句") || !strings.Contains(content, "助手: 第一句回复") {
		t.Fatalf("expected previous user and assistant messages, got %q", content)
	}
}
