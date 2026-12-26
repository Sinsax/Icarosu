package emotion_test

import (
	"context"
	"strings"
	"testing"

	"icarosu/internal/plugins/drive/emotion"
	"icarosu/internal/sdk"
)

func TestFastTrackEmotionAffectsStyleAndToolOrder(t *testing.T) {
	p := emotion.NewWithDeps(emotion.Config{
		FastTrack:    true,
		ToolAffinity: map[string]string{"happy_tool": "positive", "sad_tool": "negative"},
	}, nil, nil, nil, nil)

	p.(sdk.Observer).Observe(context.Background(), sdk.Event{
		Kind:         "message.created",
		Conversation: sdk.Conversation{ID: "qq:group:1"},
		Parts:        []sdk.Part{{Type: sdk.PartText, Text: "哈哈谢谢你好棒"}},
	})

	blocks, err := p.(sdk.ContextProvider).Provide(context.Background(), &sdk.Turn{
		Event: sdk.Event{Conversation: sdk.Conversation{ID: "qq:group:1"}},
	})
	if err != nil {
		t.Fatalf("Provide: %v", err)
	}
	if len(blocks) != 1 || !strings.Contains(blocks[0].Content, "当前情绪") {
		t.Fatalf("emotion style block missing: %+v", blocks)
	}

	all := []sdk.ToolSpec{{Name: "sad_tool"}, {Name: "happy_tool"}, {Name: "other"}}
	ranked, err := p.(sdk.ToolSelector).SelectTools(context.Background(), &sdk.Turn{
		Event: sdk.Event{Conversation: sdk.Conversation{ID: "qq:group:1"}},
	}, all)
	if err != nil {
		t.Fatalf("SelectTools: %v", err)
	}
	if ranked[0].Name != "happy_tool" {
		t.Fatalf("expected positive tool first, got %+v", ranked)
	}
}

func TestEmotionAppraisedEventUpdatesState(t *testing.T) {
	p := emotion.NewWithDeps(emotion.Config{FastTrack: false}, nil, nil, nil, nil)
	p.(sdk.Observer).Observe(context.Background(), sdk.Event{
		Kind:         "emotion.appraised",
		Conversation: sdk.Conversation{ID: "qq:group:1"},
		Meta: map[string]string{
			"label": "开心", "valence": "0.8", "arousal": "0.6", "dominance": "0.2",
		},
	})
	blocks, _ := p.(sdk.ContextProvider).Provide(context.Background(), &sdk.Turn{
		Event: sdk.Event{Conversation: sdk.Conversation{ID: "qq:group:1"}},
	})
	if len(blocks) != 1 || !strings.Contains(blocks[0].Content, "开心") {
		t.Fatalf("appraisal not applied: %+v", blocks)
	}
}

func TestEmotionSetToolIsAdminOnly(t *testing.T) {
	p := emotion.NewWithDeps(emotion.Config{FastTrack: false}, nil, nil, nil, nil)
	tools := p.(sdk.ToolProvider).Tools()
	if len(tools) != 1 || tools[0].Name != "emotion_set" || !tools[0].AdminOnly {
		t.Fatalf("unexpected tools: %+v", tools)
	}
	_, err := tools[0].Execute(context.Background(), sdk.ToolCall{
		Conversation: sdk.Conversation{ID: "qq:group:1"},
		Arguments:    []byte(`{"valence":-0.8,"label":"低落"}`),
	})
	if err != nil {
		t.Fatalf("emotion_set: %v", err)
	}
	blocks, _ := p.(sdk.ContextProvider).Provide(context.Background(), &sdk.Turn{
		Event: sdk.Event{Conversation: sdk.Conversation{ID: "qq:group:1"}},
	})
	if len(blocks) != 1 || !strings.Contains(blocks[0].Content, "低落") {
		t.Fatalf("emotion_set did not update state: %+v", blocks)
	}
}
