package attention_test

import (
	"context"
	"testing"
	"time"

	"icarosu/internal/plugins/drive/attention"
	"icarosu/internal/sdk"
	"icarosu/internal/sdk/testkit"
)

func TestDecideAtBotAndPrivate(t *testing.T) {
	p := attention.NewWithConfig(attention.Config{}).(*attention.Plugin)

	at, _ := p.Decide(context.Background(), &sdk.Turn{Event: sdk.Event{
		Kind:         "message.created",
		Conversation: sdk.Conversation{Kind: "group"},
		Self:         "qq:user:1",
		Mentions:     []sdk.ActorID{"qq:user:1"},
	}})
	if at.Kind != sdk.DecisionReply {
		t.Fatalf("expected at_bot reply, got %+v", at)
	}

	private, _ := p.Decide(context.Background(), &sdk.Turn{Event: sdk.Event{
		Kind:         "message.created",
		Conversation: sdk.Conversation{Kind: "private"},
	}})
	if private.Kind != sdk.DecisionReply {
		t.Fatalf("expected private reply, got %+v", private)
	}

	observe, _ := p.Decide(context.Background(), &sdk.Turn{Event: sdk.Event{
		Kind:         "message.created",
		Conversation: sdk.Conversation{Kind: "group"},
		Self:         "qq:user:1",
	}})
	if observe.Kind != sdk.DecisionObserve {
		t.Fatalf("expected observe, got %+v", observe)
	}

	agentResult, _ := p.Decide(context.Background(), &sdk.Turn{Event: sdk.Event{Kind: "agent.result"}})
	if agentResult.Kind != sdk.DecisionReply {
		t.Fatalf("expected agent.result reply, got %+v", agentResult)
	}
}

func TestRandomCooldownDefersThenReplies(t *testing.T) {
	clock := testkit.NewFakeClock(time.Unix(1000, 0))
	p := attention.NewWithClock(attention.Config{
		RandomProbability:     1,
		RandomCooldownSeconds: 60,
	}, clock).(*attention.Plugin)
	conv := sdk.Conversation{ID: "qq:group:1", Kind: "group"}
	ev := sdk.Event{ID: "e1", Kind: "message.created", Conversation: conv, Self: "qq:user:1"}

	first, err := p.Decide(context.Background(), &sdk.Turn{Event: ev})
	if err != nil || first.Kind != sdk.DecisionReply || first.Reason != "random" {
		t.Fatalf("first random reply expected, got %+v err=%v", first, err)
	}
	clock.Advance(10 * time.Second)
	second, _ := p.Decide(context.Background(), &sdk.Turn{Event: ev})
	if second.Kind != sdk.DecisionDefer || second.Defer == nil || second.Defer.After != 50*time.Second {
		t.Fatalf("expected defer with remaining cooldown, got %+v", second)
	}
	clock.Advance(50 * time.Second)
	third, _ := p.Decide(context.Background(), &sdk.Turn{Event: ev})
	if third.Kind != sdk.DecisionReply || third.Reason != "random" {
		t.Fatalf("expected reply after cooldown, got %+v", third)
	}
}

func TestKeywordBypassesRandomCooldown(t *testing.T) {
	clock := testkit.NewFakeClock(time.Unix(1000, 0))
	p := attention.NewWithClock(attention.Config{
		Keywords:              []string{"伊卡洛斯"},
		RandomProbability:     1,
		RandomCooldownSeconds: 60,
	}, clock).(*attention.Plugin)
	conv := sdk.Conversation{ID: "qq:group:1", Kind: "group"}
	_, _ = p.Decide(context.Background(), &sdk.Turn{Event: sdk.Event{Kind: "message.created", Conversation: conv, Parts: []sdk.Part{{Type: sdk.PartText, Text: "随便"}}}})
	keyword, _ := p.Decide(context.Background(), &sdk.Turn{Event: sdk.Event{Kind: "message.created", Conversation: conv, Parts: []sdk.Part{{Type: sdk.PartText, Text: "伊卡洛斯在吗"}}}})
	if keyword.Kind != sdk.DecisionReply || keyword.Reason != "keyword" {
		t.Fatalf("keyword should reply even during cooldown, got %+v", keyword)
	}
}
