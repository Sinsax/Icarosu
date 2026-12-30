package attention

import (
	"context"
	"fmt"
	"testing"

	"icarosu/internal/sdk"
)

func benchmarkDecide(b *testing.B, mode string) {
	cfg := DefaultConfig()
	cfg.Mode = mode
	cfg.RandomProbability = 1
	cfg.RandomCooldownSeconds = 0
	cfg.MaxConsecutiveProactiveReplies = 0
	cfg.ProactiveWindowSeconds = 0
	cfg.ProactiveWindowBudget = 0
	cfg.RandomSeed = 1
	p := NewWithOptions(cfg, Options{}).(*Plugin)
	ev := sdk.Event{
		ID: "bench-attention", Kind: "message.created",
		Conversation: sdk.Conversation{ID: "qq:group:bench-attention", Kind: "group"},
		Actor:        sdk.Actor{ID: "qq:user:bench"},
		Parts:        []sdk.Part{{Type: sdk.PartText, Text: "bench soft decision"}},
	}
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		ev.ID = sdk.EventID(fmt.Sprintf("bench-attention-%d", i))
		p.states = make(map[sdk.ConversationID]*conversationState)
		turn := &sdk.Turn{ID: sdk.TurnID(fmt.Sprintf("bench-turn-%d", i)), Event: ev, Trace: &sdk.Trace{}}
		if _, err := p.Decide(context.Background(), turn); err != nil {
			b.Fatalf("Decide: %v", err)
		}
	}
}

func BenchmarkPhase11AttentionShadowDecision(b *testing.B) { benchmarkDecide(b, ModeShadow) }
func BenchmarkPhase11AttentionActiveDecision(b *testing.B) { benchmarkDecide(b, ModeActive) }
