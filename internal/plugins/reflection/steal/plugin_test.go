package steal_test

import (
	"context"
	"testing"
	"time"

	"icarosu/internal/plugins/reflection/steal"
	"icarosu/internal/sdk"
	"icarosu/internal/sdk/testkit"
)

func TestStealSavesMeme(t *testing.T) {
	vision := &testkit.FakeVision{Analysis: sdk.ImageAnalysis{IsMeme: true, FitsPersona: true}}
	memes := &testkit.FakeMemeStore{}
	p := steal.NewWithDeps(vision, memes, steal.Config{Probability: 1}, nil)
	defer func() { _ = p.(sdk.Stopper).Stop(context.Background()) }()

	p.(sdk.Observer).Observe(context.Background(), sdk.Event{
		Kind:         "message.created",
		Conversation: sdk.Conversation{ID: "qq:group:1", Kind: "group"},
		Parts:        []sdk.Part{{Type: sdk.PartImage, URL: "https://img.example/a.png"}},
	})
	deadline := time.Now().Add(time.Second)
	for {
		if len(memes.SavedURLs()) > 0 {
			return
		}
		if time.Now().After(deadline) {
			t.Fatal("meme was not saved")
		}
		time.Sleep(10 * time.Millisecond)
	}
}
