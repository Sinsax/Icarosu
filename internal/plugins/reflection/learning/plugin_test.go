package learning_test

import (
	"context"
	"path/filepath"
	"strings"
	"testing"

	"icarosu/internal/config"
	"icarosu/internal/plugins/reflection/learning"
	"icarosu/internal/sdk"
	"icarosu/internal/store"
)

func TestLearningTeachAndReview(t *testing.T) {
	st, err := store.Open(config.StoreConfig{Driver: "sqlite", DSN: filepath.Join(t.TempDir(), "bot.db")})
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	defer func() { _ = st.Close() }()

	p := learning.NewWithStore(st, learning.Config{}, nil, nil)
	tools := p.(sdk.ToolProvider).Tools()
	if len(tools) != 2 {
		t.Fatalf("expected 2 tools, got %d", len(tools))
	}
	for _, tool := range tools {
		if !tool.AdminOnly {
			t.Fatalf("tool %q must be AdminOnly", tool.Name)
		}
	}
	conv := sdk.Conversation{ID: "qq:group:100"}
	if _, err := tools[0].Execute(context.Background(), sdk.ToolCall{
		Conversation: conv,
		Arguments:    []byte(`{"kind":"expression","content":"笑死","confidence":0.9}`),
	}); err != nil {
		t.Fatalf("learning_teach: %v", err)
	}
	blocks, err := p.(sdk.ContextProvider).Provide(context.Background(), &sdk.Turn{
		Event: sdk.Event{Conversation: conv},
	})
	if err != nil {
		t.Fatalf("Provide: %v", err)
	}
	if len(blocks) != 1 || !strings.Contains(blocks[0].Content, "笑死") {
		t.Fatalf("learning context missing: %+v", blocks)
	}
	res, err := tools[1].Execute(context.Background(), sdk.ToolCall{
		Conversation: conv,
		Arguments:    []byte(`{"action":"list"}`),
	})
	if err != nil || !strings.Contains(res.Text, "笑死") {
		t.Fatalf("learning_review list: %v %q", err, res.Text)
	}
}
