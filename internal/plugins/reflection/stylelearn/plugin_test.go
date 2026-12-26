package stylelearn_test

import (
	"context"
	"strings"
	"testing"
	"time"

	"icarosu/internal/plugins/reflection/stylelearn"
	"icarosu/internal/sdk"
	"icarosu/internal/sdk/testkit"
)

func TestLearnAndProvide(t *testing.T) {
	llm := &testkit.FakeLLM{Reply: `{"collect":true,"expression":"笑死","tags":["funny"]}`}
	p := stylelearn.NewWithConfig(stylelearn.Config{SampleEvery: 20, MaxSamples: 10}, llm, nil)
	defer func() { _ = p.(sdk.Stopper).Stop(context.Background()) }()

	for i := 0; i < 20; i++ {
		p.(sdk.Observer).Observe(context.Background(), sdk.Event{
			Kind:         "message.created",
			Conversation: sdk.Conversation{ID: "qq:group:1"},
			Parts:        []sdk.Part{{Type: sdk.PartText, Text: "笑死"}},
		})
	}
	deadline := time.Now().Add(time.Second)
	for {
		blocks, _ := p.(sdk.ContextProvider).Provide(context.Background(), &sdk.Turn{Event: sdk.Event{Conversation: sdk.Conversation{ID: "qq:group:1"}}})
		if len(blocks) > 0 && strings.Contains(blocks[0].Content, "笑死") {
			return
		}
		if time.Now().After(deadline) {
			t.Fatal("stylelearn did not produce context")
		}
		time.Sleep(10 * time.Millisecond)
	}
}
