package tiered_test

import (
	"context"
	"fmt"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"icarosu/internal/config"
	"icarosu/internal/plugins/memory/tiered"
	"icarosu/internal/sdk"
	"icarosu/internal/sdk/testkit"
	"icarosu/internal/store"
)

func openTestStore(t *testing.T) *store.Store {
	t.Helper()
	st, err := store.Open(config.StoreConfig{Driver: "sqlite", DSN: filepath.Join(t.TempDir(), "bot.db")})
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })
	return st
}

func TestMemorySaveAndRecall(t *testing.T) {
	st := openTestStore(t)
	p := tiered.NewWithStore(st, tiered.Config{}, nil, nil)
	tools := p.(sdk.ToolProvider).Tools()
	if len(tools) != 2 {
		t.Fatalf("expected 2 tools, got %d", len(tools))
	}
	conv := sdk.Conversation{ID: "qq:group:100", Kind: "group"}

	save := tools[1]
	res, err := save.Execute(context.Background(), sdk.ToolCall{
		Conversation: conv,
		Arguments:    []byte(`{"content":"小明喜欢喝奶茶","kind":"preference","tags":["小明"]}`),
	})
	if err != nil {
		t.Fatalf("memory_save: %v", err)
	}
	if !strings.Contains(res.Text, "已保存记忆") {
		t.Fatalf("unexpected save result: %q", res.Text)
	}

	recall := tools[0]
	res, err = recall.Execute(context.Background(), sdk.ToolCall{
		Conversation: conv,
		Arguments:    []byte(`{"query":"奶茶"}`),
	})
	if err != nil {
		t.Fatalf("memory_recall: %v", err)
	}
	if !strings.Contains(res.Text, "小明喜欢喝奶茶") {
		t.Fatalf("recall did not find saved memory: %q", res.Text)
	}
}

func TestMemoryRecallScopeIsolation(t *testing.T) {
	st := openTestStore(t)
	p := tiered.NewWithStore(st, tiered.Config{}, nil, nil)
	tools := p.(sdk.ToolProvider).Tools()
	convA := sdk.Conversation{ID: "qq:group:100"}
	convB := sdk.Conversation{ID: "qq:group:200"}

	if _, err := tools[1].Execute(context.Background(), sdk.ToolCall{
		Conversation: convA, Arguments: []byte(`{"content":"只在A群说的秘密"}`),
	}); err != nil {
		t.Fatalf("save: %v", err)
	}
	res, err := tools[0].Execute(context.Background(), sdk.ToolCall{
		Conversation: convB, Arguments: []byte(`{"query":"秘密"}`),
	})
	if err != nil {
		t.Fatalf("recall: %v", err)
	}
	if strings.Contains(res.Text, "秘密") {
		t.Fatalf("scope leaked across conversations: %q", res.Text)
	}
	res, err = tools[0].Execute(context.Background(), sdk.ToolCall{
		Conversation: convB, Arguments: []byte(`{"query":"秘密","scope":"qq:group:100"}`),
	})
	if err != nil {
		t.Fatalf("recall global scope: %v", err)
	}
	if !strings.Contains(res.Text, "秘密") {
		t.Fatalf("explicit scope recall failed: %q", res.Text)
	}
}

func TestObserveAndProvideRecent(t *testing.T) {
	p := tiered.NewWithStore(nil, tiered.Config{RecentMax: 3, ArchiveEnabled: false}, nil, nil)
	for i := 0; i < 5; i++ {
		p.(sdk.Observer).Observe(context.Background(), sdk.Event{
			ID:           sdk.EventID(fmt.Sprintf("e%d", i)),
			Kind:         "message.created",
			Conversation: sdk.Conversation{ID: "qq:group:1"},
			Actor:        sdk.Actor{Name: "小明"},
			Parts:        []sdk.Part{{Type: sdk.PartText, Text: "消息"}},
		})
	}
	blocks, err := p.(sdk.ContextProvider).Provide(context.Background(), &sdk.Turn{
		Event: sdk.Event{ID: "e4", Conversation: sdk.Conversation{ID: "qq:group:1"}},
	})
	if err != nil {
		t.Fatalf("Provide: %v", err)
	}
	if len(blocks) != 1 || strings.Count(blocks[0].Content, "小明: 消息") != 2 {
		t.Fatalf("expected 2 previous recent entries (current skipped), got %+v", blocks)
	}
}

func TestAfterTurnRecordsAssistantReply(t *testing.T) {
	p := tiered.NewWithStore(nil, tiered.Config{RecentMax: 5, ArchiveEnabled: false}, nil, nil)
	conv := sdk.Conversation{ID: "local:main", Kind: "local"}
	p.(sdk.Observer).Observe(context.Background(), sdk.Event{
		ID:           "e1",
		Kind:         "message.created",
		Conversation: conv,
		Actor:        sdk.Actor{Name: "本地用户"},
		Parts:        []sdk.Part{{Type: sdk.PartText, Text: "你好"}},
	})
	if err := p.(sdk.TurnHook).AfterTurn(context.Background(), &sdk.Turn{
		Event:   sdk.Event{ID: "e1", Conversation: conv},
		Actions: []sdk.Action{{Parts: []sdk.Part{{Type: sdk.PartText, Text: "你好呀"}}}},
	}, sdk.TurnResult{}); err != nil {
		t.Fatalf("AfterTurn: %v", err)
	}
	blocks, err := p.(sdk.ContextProvider).Provide(context.Background(), &sdk.Turn{
		Event: sdk.Event{ID: "e2", Conversation: conv},
	})
	if err != nil {
		t.Fatalf("Provide: %v", err)
	}
	if len(blocks) != 1 || !strings.Contains(blocks[0].Content, "本地用户: 你好") || !strings.Contains(blocks[0].Content, "助手: 你好呀") {
		t.Fatalf("expected user and assistant history, got %+v", blocks)
	}
}

func TestSummarizeOnCompressWatermark(t *testing.T) {
	llm := &testkit.FakeLLM{Reply: "大家在聊看番"}
	p := tiered.NewWithStore(nil, tiered.Config{RecentMax: 3, CompressAfter: 2, ArchiveEnabled: false}, llm, nil)
	conv := sdk.Conversation{ID: "qq:group:1"}
	for i := 0; i < 6; i++ {
		p.(sdk.Observer).Observe(context.Background(), sdk.Event{
			Kind:         "message.created",
			Conversation: conv,
			Actor:        sdk.Actor{Name: "小明"},
			Parts:        []sdk.Part{{Type: sdk.PartText, Text: "看番"}},
		})
	}
	deadline := time.Now().Add(time.Second)
	for {
		blocks, _ := p.(sdk.ContextProvider).Provide(context.Background(), &sdk.Turn{Event: sdk.Event{Conversation: conv}})
		for _, b := range blocks {
			if strings.Contains(b.Content, "看番") && strings.Contains(b.Content, "群聊总结") {
				return
			}
		}
		if time.Now().After(deadline) {
			t.Fatal("summary was not produced")
		}
		time.Sleep(10 * time.Millisecond)
	}
}
