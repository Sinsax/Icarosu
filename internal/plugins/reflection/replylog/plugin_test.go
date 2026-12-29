package replylog_test

import (
	"context"
	"strings"
	"testing"

	"icarosu/internal/plugins/reflection/replylog"
	"icarosu/internal/sdk"
)

func TestObserve(t *testing.T) {
	p := replylog.New()
	p.(sdk.Observer).Observe(context.Background(), sdk.Event{Kind: "message.created", Conversation: sdk.Conversation{ID: "qq:group:1"}})
}

func afterTurn(t *testing.T, p sdk.Plugin, conv sdk.Conversation, text string) {
	t.Helper()
	if err := p.(sdk.TurnHook).AfterTurn(context.Background(), &sdk.Turn{
		Event:   sdk.Event{ID: "e", Conversation: conv},
		Actions: []sdk.Action{{Parts: []sdk.Part{{Type: sdk.PartText, Text: text}}}},
	}, sdk.TurnResult{}); err != nil {
		t.Fatalf("AfterTurn: %v", err)
	}
}

func TestRepeatedSuffixProducesStyleHint(t *testing.T) {
	p := replylog.NewWithConfigAndOptions(replylog.Config{MaxReplies: 5, RepeatThreshold: 3}, nil)
	conv := sdk.Conversation{ID: "qq:group:1", Kind: "group"}
	afterTurn(t, p, conv, "好的呢~")
	afterTurn(t, p, conv, "知道啦呢~")
	afterTurn(t, p, conv, "马上来呢~")

	blocks, err := p.(sdk.ContextProvider).Provide(context.Background(), &sdk.Turn{Event: sdk.Event{Conversation: conv}})
	if err != nil {
		t.Fatalf("Provide: %v", err)
	}
	if len(blocks) != 1 || blocks[0].Source != "replylog.style_hint" || !strings.Contains(blocks[0].Content, "呢") {
		t.Fatalf("expected repetition hint, got %+v", blocks)
	}
	if blocks[0].Priority != 35 {
		t.Fatalf("unexpected hint priority: %d", blocks[0].Priority)
	}
}

func TestNoHintWhenRepliesDiffer(t *testing.T) {
	p := replylog.NewWithConfigAndOptions(replylog.Config{MaxReplies: 5, RepeatThreshold: 3}, nil)
	conv := sdk.Conversation{ID: "qq:group:1", Kind: "group"}
	afterTurn(t, p, conv, "在的")
	afterTurn(t, p, conv, "马上来")
	afterTurn(t, p, conv, "看番去了")
	blocks, _ := p.(sdk.ContextProvider).Provide(context.Background(), &sdk.Turn{Event: sdk.Event{Conversation: conv}})
	if len(blocks) != 0 {
		t.Fatalf("unexpected hint for varied replies: %+v", blocks)
	}
}

func TestHintClearsAfterVariedReply(t *testing.T) {
	p := replylog.NewWithConfigAndOptions(replylog.Config{MaxReplies: 5, RepeatThreshold: 3}, nil)
	conv := sdk.Conversation{ID: "qq:group:1", Kind: "group"}
	afterTurn(t, p, conv, "好的呢~")
	afterTurn(t, p, conv, "知道啦呢~")
	afterTurn(t, p, conv, "马上来呢~")
	afterTurn(t, p, conv, "完全不同的一句")
	afterTurn(t, p, conv, "换了个说法")
	blocks, _ := p.(sdk.ContextProvider).Provide(context.Background(), &sdk.Turn{Event: sdk.Event{Conversation: conv}})
	if len(blocks) != 0 {
		t.Fatalf("hint should clear once replies vary: %+v", blocks)
	}
}
