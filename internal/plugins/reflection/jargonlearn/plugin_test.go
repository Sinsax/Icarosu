package jargonlearn_test

import (
	"context"
	"strings"
	"testing"
	"time"

	"icarosu/internal/plugins/reflection/jargonlearn"
	"icarosu/internal/sdk"
	"icarosu/internal/sdk/testkit"
)

func TestLearnJargonAndProvide(t *testing.T) {
	llm := &testkit.FakeLLM{Reply: `{"term":"摸鱼","meaning":"偷懒"}`}
	p := jargonlearn.NewWithConfig(jargonlearn.Config{SampleEvery: 20, MaxTerms: 50}, llm, nil)
	defer func() { _ = p.(sdk.Stopper).Stop(context.Background()) }()

	for i := 0; i < 20; i++ {
		p.(sdk.Observer).Observe(context.Background(), sdk.Event{
			Kind:         "message.created",
			Conversation: sdk.Conversation{ID: "qq:group:1"},
			Parts:        []sdk.Part{{Type: sdk.PartText, Text: "摸鱼"}},
		})
	}
	deadline := time.Now().Add(time.Second)
	for {
		blocks, _ := p.(sdk.ContextProvider).Provide(context.Background(), &sdk.Turn{Event: sdk.Event{Conversation: sdk.Conversation{ID: "qq:group:1"}}})
		if len(blocks) > 0 && strings.Contains(blocks[0].Content, "摸鱼") {
			return
		}
		if time.Now().After(deadline) {
			t.Fatal("jargonlearn did not produce context")
		}
		time.Sleep(10 * time.Millisecond)
	}
}
