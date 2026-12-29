package summarizer_test

import (
	"context"
	"strings"
	"testing"
	"time"

	"icarosu/internal/plugins/reflection/summarizer"
	"icarosu/internal/sdk"
	"icarosu/internal/sdk/testkit"
)

func TestSummarizeAfterThreshold(t *testing.T) {
	llm := &testkit.FakeLLM{Reply: "大家在聊看番"}
	p := summarizer.NewWithConfig(summarizer.Config{Threshold: 50, MaxHistory: 100}, llm, nil)
	defer func() { _ = p.(sdk.Stopper).Stop(context.Background()) }()

	for i := 0; i < 50; i++ {
		p.(sdk.Observer).Observe(context.Background(), sdk.Event{
			Kind:         "message.created",
			Conversation: sdk.Conversation{ID: "qq:group:1", Kind: "group"},
			Parts:        []sdk.Part{{Type: sdk.PartText, Text: "看番"}},
		})
	}
	deadline := time.Now().Add(time.Second)
	for {
		blocks, _ := p.(sdk.ContextProvider).Provide(context.Background(), &sdk.Turn{Event: sdk.Event{Conversation: sdk.Conversation{ID: "qq:group:1", Kind: "group"}}})
		if len(blocks) > 0 && strings.Contains(blocks[0].Content, "群聊总结：") && strings.Contains(blocks[0].Content, "看番") {
			return
		}
		if time.Now().After(deadline) {
			t.Fatal("summarizer did not produce context")
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func TestPrivateSummaryUsesGenericPrompt(t *testing.T) {
	llm := &testkit.FakeLLM{Reply: "聊了工作"}
	p := summarizer.NewWithConfig(summarizer.Config{Threshold: 2, MaxHistory: 10}, llm, nil)
	defer func() { _ = p.(sdk.Stopper).Stop(context.Background()) }()
	conv := sdk.Conversation{ID: "qq:user:200", Kind: "private"}
	for i := 0; i < 2; i++ {
		p.(sdk.Observer).Observe(context.Background(), sdk.Event{
			Kind:         "message.created",
			Conversation: conv,
			Parts:        []sdk.Part{{Type: sdk.PartText, Text: "工作好累"}},
		})
	}
	deadline := time.Now().Add(time.Second)
	for {
		blocks, _ := p.(sdk.ContextProvider).Provide(context.Background(), &sdk.Turn{Event: sdk.Event{Conversation: conv}})
		if len(blocks) > 0 {
			if strings.Contains(blocks[0].Content, "群聊总结") || !strings.Contains(blocks[0].Content, "对话总结：") {
				t.Fatalf("private summary should use generic label: %q", blocks[0].Content)
			}
			if len(llm.Messages) == 0 || strings.Contains(llm.Messages[0][0].Content, "群聊") {
				t.Fatalf("private summary prompt should not be group-specific: %+v", llm.Messages)
			}
			return
		}
		if time.Now().After(deadline) {
			t.Fatal("summarizer did not produce context")
		}
		time.Sleep(10 * time.Millisecond)
	}
}
