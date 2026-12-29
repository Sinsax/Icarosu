package standard_test

import (
	"context"
	"math"
	"path/filepath"
	"testing"
	"time"

	"icarosu/internal/config"
	"icarosu/internal/store"

	"icarosu/bundles/standard"
	"icarosu/internal/kernel"
	"icarosu/internal/sdk"
	"icarosu/internal/sdk/testkit"
)

func TestStandardBundleBootsAndReplies(t *testing.T) {
	k := kernel.New(kernel.Options{LLM: &testkit.FakeLLM{Reply: "在的"}})
	if err := k.Register(standard.Plugins()...); err != nil {
		t.Fatalf("Register: %v", err)
	}
	if err := k.Start(context.Background()); err != nil {
		t.Fatalf("Start: %v", err)
	}
	defer func() { _ = k.Stop(context.Background()) }()

	res, err := k.HandleEvent(context.Background(), sdk.Event{
		ID:   "e1",
		Kind: "message.created",
		Conversation: sdk.Conversation{
			ID:        "qq:private:200",
			AdapterID: "onebot",
			Kind:      "private",
			Metadata:  map[string]string{"native_id": "200"},
		},
		Actor: sdk.Actor{ID: "qq:user:200", Name: "小明"},
		Self:  "qq:user:1",
		Parts: []sdk.Part{{Type: sdk.PartText, Text: "在吗"}},
		Meta:  map[string]string{"native_message_id": "9"},
	})
	if err != nil {
		t.Fatalf("HandleEvent: %v", err)
	}
	if res.Decision.Kind != sdk.DecisionReply {
		t.Fatalf("expected reply decision, got %+v", res.Decision)
	}
	if len(res.Actions) != 1 {
		t.Fatalf("expected 1 action, got %+v", res.Actions)
	}
	if traces := k.RecentTraces(1); len(traces) != 1 || traces[0].TurnID != res.TurnID {
		t.Fatalf("expected trace for turn, got %+v", traces)
	}
	if plugins := k.PluginStatuses(); len(plugins) < 5 {
		t.Fatalf("expected plugin statuses, got %+v", plugins)
	}
}

func TestBundleAvoidsDuplicateSummarizers(t *testing.T) {
	// 无 Store：recent + summarizer 提供窗口与摘要。
	plugins := standard.Build(standard.Deps{})
	ids := map[string]bool{}
	for _, p := range plugins {
		ids[p.ID()] = true
	}
	if !ids["memory.recent"] || !ids["reflection.summarizer"] || ids["memory.tiered"] {
		t.Fatalf("unexpected fallback memory plugins: %+v", ids)
	}

	// 有 Store：tiered 已包含窗口与摘要，不再注册 recent/summarizer。
	st, err := store.Open(config.StoreConfig{Driver: "sqlite", DSN: filepath.Join(t.TempDir(), "bot.db")})
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	defer func() { _ = st.Close() }()
	plugins = standard.Build(standard.Deps{Store: st})
	ids = map[string]bool{}
	for _, p := range plugins {
		ids[p.ID()] = true
	}
	if !ids["memory.tiered"] || ids["memory.recent"] || ids["reflection.summarizer"] {
		t.Fatalf("tiered should replace recent/summarizer to avoid duplicate context: %+v", ids)
	}
}

func TestBundleAvoidsLegacyLearningDoubleWrites(t *testing.T) {
	// 无统一学习 Store：保留 stylelearn/jargonlearn 作为旧插件回退。
	plugins := standard.Build(standard.Deps{})
	ids := map[string]bool{}
	for _, p := range plugins {
		ids[p.ID()] = true
	}
	if !ids["reflection.stylelearn"] || !ids["reflection.jargonlearn"] || ids["reflection.learning"] {
		t.Fatalf("unexpected fallback learning plugins: %+v", ids)
	}

	st, err := store.Open(config.StoreConfig{Driver: "sqlite", DSN: filepath.Join(t.TempDir(), "bot.db")})
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	defer func() { _ = st.Close() }()
	plugins = standard.Build(standard.Deps{Learn: st})
	ids = map[string]bool{}
	for _, p := range plugins {
		ids[p.ID()] = true
	}
	if !ids["reflection.learning"] || ids["reflection.stylelearn"] || ids["reflection.jargonlearn"] {
		t.Fatalf("reflection.learning should replace legacy learners to avoid double writes: %+v", ids)
	}
}

func pluginByID(plugins []sdk.Plugin, id string) sdk.Plugin {
	for _, p := range plugins {
		if p.ID() == id {
			return p
		}
	}
	return nil
}

func pluginIDCounts(plugins []sdk.Plugin) map[string]int {
	counts := map[string]int{}
	for _, p := range plugins {
		counts[p.ID()]++
	}
	return counts
}

func TestStandardBundleEmotionRegistrationAndDependencies(t *testing.T) {
	base := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)
	clock := testkit.NewFakeClock(base)
	for name, deps := range map[string]standard.Deps{
		"default": {Clock: clock},
	} {
		counts := pluginIDCounts(standard.Build(deps))
		if counts["drive.emotion"] != 1 {
			t.Fatalf("%s: drive.emotion registration count = %d, want 1 (%+v)", name, counts["drive.emotion"], counts)
		}
	}

	st, err := store.Open(config.StoreConfig{Driver: "sqlite", DSN: filepath.Join(t.TempDir(), "bot.db")})
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	defer func() { _ = st.Close() }()

	plugins := standard.Build(standard.Deps{Store: st, Learn: st, EmotionStore: st, Clock: clock})
	counts := pluginIDCounts(plugins)
	for _, id := range []string{"drive.emotion", "memory.tiered", "reflection.learning"} {
		if counts[id] != 1 {
			t.Fatalf("%s registration count = %d, want 1 (%+v)", id, counts[id], counts)
		}
	}
	for _, id := range []string{"memory.recent", "reflection.summarizer", "reflection.stylelearn", "reflection.jargonlearn"} {
		if counts[id] != 0 {
			t.Fatalf("duplicate compatibility plugin %s should be absent: %+v", id, counts)
		}
	}
	ep := pluginByID(plugins, "drive.emotion")
	if ep == nil {
		t.Fatal("drive.emotion plugin missing")
	}
	var setTool sdk.Tool
	for _, tool := range ep.(sdk.ToolProvider).Tools() {
		if tool.Name == "emotion_set" {
			setTool = tool
			break
		}
	}
	if setTool.Name == "" {
		t.Fatal("emotion_set tool missing")
	}
	conv := sdk.Conversation{ID: "qq:group:bundle-emotion", Kind: "group"}
	if _, err := setTool.Execute(context.Background(), sdk.ToolCall{
		Conversation: conv, Arguments: []byte(`{"valence":0.8,"arousal":0.7,"dominance":0.4,"label":"兴奋"}`),
	}); err != nil {
		t.Fatalf("emotion_set: %v", err)
	}

	// A fresh standard build must lazily load the persisted state from EmotionStore.
	reloaded := standard.Build(standard.Deps{EmotionStore: st, Clock: clock})
	ep2 := pluginByID(reloaded, "drive.emotion")
	if ep2 == nil {
		t.Fatal("drive.emotion missing after rebuild")
	}
	before, err := ep2.(sdk.EmotionProvider).Emotion(context.Background(), conv.ID)
	if err != nil {
		t.Fatalf("Emotion after rebuild: %v", err)
	}
	if before.Label != "兴奋" || math.Abs(before.Valence-0.8) > 1e-9 {
		t.Fatalf("persisted emotion was not loaded: %+v", before)
	}

	// Injected Clock drives decay, proving the standard bundle does not silently use time.Now.
	clock.Advance(60 * time.Minute)
	after, err := ep2.(sdk.EmotionProvider).Emotion(context.Background(), conv.ID)
	if err != nil {
		t.Fatalf("Emotion after decay: %v", err)
	}
	if after.Valence >= before.Valence || after.Intensity >= before.Intensity {
		t.Fatalf("injected clock did not decay state: before=%+v after=%+v", before, after)
	}
}
