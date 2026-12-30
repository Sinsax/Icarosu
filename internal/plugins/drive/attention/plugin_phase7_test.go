package attention_test

import (
	"bytes"
	"context"
	"encoding/json"
	"log/slog"
	"strings"
	"sync"
	"testing"
	"time"

	"gopkg.in/yaml.v3"

	"icarosu/internal/config"
	"icarosu/internal/plugins/drive/attention"
	"icarosu/internal/sdk"
	"icarosu/internal/sdk/testkit"
)

const secretConversationID sdk.ConversationID = "secret-conversation-id-92831"

type sequenceRandom struct {
	mu     sync.Mutex
	values []float64
	calls  int
}

func (r *sequenceRandom) Float64() float64 {
	r.mu.Lock()
	defer r.mu.Unlock()
	i := r.calls
	r.calls++
	if len(r.values) == 0 {
		return 0
	}
	return r.values[i%len(r.values)]
}

func (r *sequenceRandom) Calls() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.calls
}

func groupEvent(id, convID string) sdk.Event {
	return sdk.Event{
		ID:           sdk.EventID(id),
		Kind:         "message.created",
		Conversation: sdk.Conversation{ID: sdk.ConversationID(convID), Kind: "group"},
		Self:         "qq:user:self",
		Parts:        []sdk.Part{{Type: sdk.PartText, Text: "随便聊聊"}},
		Meta:         map[string]string{},
	}
}

func decideWithTrace(t *testing.T, p sdk.Decider, ev sdk.Event) (sdk.Decision, *sdk.Trace) {
	t.Helper()
	tr := &sdk.Trace{EventID: ev.ID, ConversationID: ev.Conversation.ID}
	turn := &sdk.Turn{ID: sdk.TurnID("turn-" + string(ev.ID)), Event: ev, Trace: tr}
	d, err := p.Decide(context.Background(), turn)
	if err != nil {
		t.Fatalf("Decide: %v", err)
	}
	return d, tr
}

func TestDefaultConfigRuntimeDecodeAndLegacyCompatibility(t *testing.T) {
	def := attention.DefaultConfig()
	if def.Mode != attention.ModeOff || def.RandomProbability != 0.02 || def.RandomCooldownSeconds != 60 ||
		def.MaxConsecutiveProactiveReplies != 2 || def.ProactiveStreakResetSeconds != 600 ||
		def.ProactiveWindowSeconds != 300 || def.ProactiveWindowBudget != 5 || def.MaxDeferAttempts != 3 || def.RandomSeed != 0 {
		t.Fatalf("unexpected default config: %+v", def)
	}

	// 运行时会先以 DefaultConfig 初始化，再把旧 YAML 中存在的字段覆盖上去；
	// 新增字段在旧配置中缺失时必须继续使用安全的默认值。
	var doc yaml.Node
	if err := yaml.Unmarshal([]byte("random_probability: 0.25\n"), &doc); err != nil {
		t.Fatalf("yaml.Unmarshal: %v", err)
	}
	core := &config.Config{Plugins: map[string]yaml.Node{"drive.attention": *doc.Content[0]}}
	runtimeCfg := attention.DefaultConfig()
	found, err := core.Plugin("drive.attention", &runtimeCfg)
	if err != nil || !found {
		t.Fatalf("Plugin decode: found=%v err=%v", found, err)
	}
	if runtimeCfg.RandomProbability != 0.25 || runtimeCfg.RandomCooldownSeconds != 60 ||
		runtimeCfg.MaxConsecutiveProactiveReplies != 2 || runtimeCfg.ProactiveWindowBudget != 5 || runtimeCfg.Mode != attention.ModeOff {
		t.Fatalf("runtime decode overwrote omitted defaults: %+v", runtimeCfg)
	}

	// Config{} 是显式零配置，不注入默认概率；这保证旧测试和直接构造保持确定性。
	random := &sequenceRandom{values: []float64{0}}
	zero := attention.NewWithOptions(attention.Config{}, attention.Options{
		Clock:  testkit.NewFakeClock(time.Unix(1000, 0)),
		Random: random,
	}).(sdk.Decider)
	got, _ := decideWithTrace(t, zero, groupEvent("zero", "conv:zero"))
	if got.Kind != sdk.DecisionObserve || got.Reason != "not_addressed" || random.Calls() != 0 {
		t.Fatalf("zero config should not sample or reply: decision=%+v calls=%d", got, random.Calls())
	}

	// mode 缺省等价 off，并完整保留旧版行为的 MaxAttempts=1 与无 CancelKey。
	clock := testkit.NewFakeClock(time.Unix(1000, 0))
	legacy := attention.NewWithClock(attention.Config{RandomProbability: 1, RandomCooldownSeconds: 30}, clock).(sdk.Decider)
	ev := groupEvent("legacy-1", "conv:legacy")
	first, firstTrace := decideWithTrace(t, legacy, ev)
	if first.Kind != sdk.DecisionReply || first.Reason != "random" || firstTrace.Attention == nil || firstTrace.Attention.Mode != attention.ModeOff {
		t.Fatalf("unexpected legacy first decision: d=%+v trace=%+v", first, firstTrace.Attention)
	}
	clock.Advance(10 * time.Second)
	second, secondTrace := decideWithTrace(t, legacy, groupEvent("legacy-2", "conv:legacy"))
	if second.Kind != sdk.DecisionDefer || second.Defer == nil || second.Defer.After != 20*time.Second ||
		second.Defer.MaxAttempts != 1 || second.Defer.CancelKey != "" {
		t.Fatalf("unexpected legacy cooldown defer: %+v", second)
	}
	if secondTrace.Attention == nil || secondTrace.Attention.PolicyApplied || secondTrace.Attention.BudgetResult != "cooldown" {
		t.Fatalf("unexpected legacy trace: %+v", secondTrace.Attention)
	}

	var logs bytes.Buffer
	logger := slog.New(slog.NewTextHandler(&logs, nil))
	invalid := attention.NewWithConfig(attention.Config{Mode: "unsupported", RandomProbability: 1, RandomCooldownSeconds: 30}, logger).(sdk.Decider)
	_, invalidTrace := decideWithTrace(t, invalid, groupEvent("invalid", "conv:invalid"))
	if invalidTrace.Attention == nil || invalidTrace.Attention.Mode != attention.ModeOff {
		t.Fatalf("invalid mode should fall back to off: %+v", invalidTrace.Attention)
	}
	if !strings.Contains(logs.String(), "invalid attention mode") || !strings.Contains(logs.String(), "unsupported") {
		t.Fatalf("invalid mode fallback was not logged: %s", logs.String())
	}
}

func TestHardTriggersBypassBudgetsAndSkipRandomSampling(t *testing.T) {
	base := time.Unix(1000, 0)
	clock := testkit.NewFakeClock(base)
	random := &sequenceRandom{values: []float64{0}}
	cfg := attention.Config{
		Keywords:                       []string{"伊卡洛斯"},
		Mode:                           attention.ModeActive,
		RandomProbability:              1,
		RandomCooldownSeconds:          60,
		MaxConsecutiveProactiveReplies: 1,
		ProactiveStreakResetSeconds:    600,
		ProactiveWindowSeconds:         30,
		ProactiveWindowBudget:          1,
		MaxDeferAttempts:               3,
	}
	p := attention.NewWithOptions(cfg, attention.Options{Clock: clock, Random: random}).(sdk.Decider)

	// 先消耗主动回复预算并建立冷却、连续计数和滑动窗口记录。
	first, _ := decideWithTrace(t, p, groupEvent("warm", string(secretConversationID)))
	if first.Kind != sdk.DecisionReply {
		t.Fatalf("warmup reply expected: %+v", first)
	}
	clock.Advance(time.Second)
	if random.Calls() != 1 {
		t.Fatalf("soft path sampled %d times, want 1", random.Calls())
	}

	group := groupEvent("at", string(secretConversationID))
	group.Mentions = []sdk.ActorID{group.Self}
	cases := []struct {
		name   string
		event  sdk.Event
		reason string
		signal string
	}{
		{name: "at", event: group, reason: "at_bot", signal: "at_bot"},
		{name: "keyword", event: func() sdk.Event {
			ev := groupEvent("keyword", string(secretConversationID))
			ev.Parts = []sdk.Part{{Type: sdk.PartText, Text: "伊卡洛斯在吗"}}
			return ev
		}(), reason: "keyword", signal: "keyword"},
		{name: "agent_result", event: sdk.Event{Kind: "agent.result", Conversation: sdk.Conversation{ID: secretConversationID, Kind: "group"}}, reason: "agent_result", signal: "agent_result"},
		{name: "private", event: sdk.Event{Kind: "message.created", Conversation: sdk.Conversation{ID: secretConversationID, Kind: "private"}}, reason: "private", signal: "private"},
		{name: "local", event: sdk.Event{Kind: "message.created", Conversation: sdk.Conversation{ID: secretConversationID, Kind: "local"}}, reason: "local", signal: "local"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			d, tr := decideWithTrace(t, p, tc.event)
			if d.Kind != sdk.DecisionReply || d.Reason != tc.reason || d.Defer != nil || len(d.CancelDeferrals) != 0 {
				t.Fatalf("hard trigger should bypass all soft budgets: %+v", d)
			}
			if tr.Attention == nil || tr.Attention.Signal != tc.signal || tr.Attention.BudgetResult != "hard_trigger" ||
				tr.Attention.FinalDecision != sdk.DecisionReply || tr.Attention.FinalReason != tc.reason || !tr.Attention.PolicyApplied {
				t.Fatalf("unexpected hard-trigger trace: %+v", tr.Attention)
			}
		})
	}
	if random.Calls() != 1 {
		t.Fatalf("hard triggers must not consume randomness; calls=%d", random.Calls())
	}

	// 非 message 事件保持 observe，不参与概率采样。
	notice := sdk.Event{ID: "notice", Kind: "notice.created", Conversation: sdk.Conversation{ID: secretConversationID, Kind: "group"}}
	observed, noticeTrace := decideWithTrace(t, p, notice)
	if observed.Kind != sdk.DecisionObserve || observed.Reason != "non_message" || random.Calls() != 1 ||
		noticeTrace.Attention == nil || noticeTrace.Attention.Signal != "non_message" || noticeTrace.Attention.BudgetResult != "not_applicable" {
		t.Fatalf("unexpected non-message decision/trace: d=%+v trace=%+v calls=%d", observed, noticeTrace.Attention, random.Calls())
	}
}

func TestActiveCooldownDeferAndRecovery(t *testing.T) {
	clock := testkit.NewFakeClock(time.Unix(2000, 0))
	cfg := attention.Config{
		Mode:                  attention.ModeActive,
		RandomProbability:     1,
		RandomCooldownSeconds: 30,
		MaxDeferAttempts:      4,
	}
	random := &sequenceRandom{values: []float64{0}}
	p := attention.NewWithOptions(cfg, attention.Options{Clock: clock, Random: random}).(sdk.Decider)

	first, _ := decideWithTrace(t, p, groupEvent("cool-1", string(secretConversationID)))
	if first.Kind != sdk.DecisionReply {
		t.Fatalf("first decision should reply: %+v", first)
	}
	clock.Advance(10 * time.Second)
	second, secondTrace := decideWithTrace(t, p, groupEvent("cool-2", string(secretConversationID)))
	if second.Kind != sdk.DecisionDefer || second.Defer == nil {
		t.Fatalf("expected cooldown defer: %+v", second)
	}
	key := second.Defer.CancelKey
	if second.Defer.After != 20*time.Second || second.Defer.MaxAttempts != 4 || second.Defer.Reason != "random_cooldown" {
		t.Fatalf("unexpected cooldown deferral: %+v", second.Defer)
	}
	if !strings.HasPrefix(key, "attention:") || strings.Contains(key, string(secretConversationID)) || len(key) < 32 {
		t.Fatalf("CancelKey must be an opaque per-conversation key: %q", key)
	}
	if secondTrace.Attention == nil || secondTrace.Attention.Mode != attention.ModeActive || !secondTrace.Attention.PolicyApplied ||
		secondTrace.Attention.BudgetResult != "cooldown" || secondTrace.Attention.CooldownRemainingMS != 20000 ||
		secondTrace.Attention.AfterMS != 20000 || secondTrace.Attention.MaxAttempts != 4 ||
		secondTrace.Attention.WouldDecision != sdk.DecisionDefer || secondTrace.Attention.FinalDecision != sdk.DecisionDefer {
		t.Fatalf("unexpected cooldown trace: %+v", secondTrace.Attention)
	}

	clock.Advance(20 * time.Second)
	third, thirdTrace := decideWithTrace(t, p, groupEvent("cool-3", string(secretConversationID)))
	if third.Kind != sdk.DecisionReply || third.Reason != "random" || third.Defer != nil {
		t.Fatalf("cooldown should expire: %+v", third)
	}
	if len(third.CancelDeferrals) != 1 || third.CancelDeferrals[0] != key {
		t.Fatalf("direct reply should cancel pending deferred key %q: %+v", key, third.CancelDeferrals)
	}
	if thirdTrace.Attention == nil || thirdTrace.Attention.BudgetResult != "within_budget" || thirdTrace.Attention.CooldownRemainingMS != 0 {
		t.Fatalf("unexpected post-cooldown trace: %+v", thirdTrace.Attention)
	}

	// 重投到达时若旧延迟键已过期，只能 observe，不能再次插话。
	staleEvent := groupEvent("cool-stale", string(secretConversationID))
	staleEvent.Meta["defer_cancel_key"] = key
	staleEvent.Meta["defer_attempt"] = "1"
	stale, staleTrace := decideWithTrace(t, p, staleEvent)
	if stale.Kind != sdk.DecisionObserve || stale.Reason != "defer_cancelled" {
		t.Fatalf("stale key should be rejected: %+v", stale)
	}
	if staleTrace.Attention == nil || staleTrace.Attention.Signal != "defer_cancelled" ||
		staleTrace.Attention.BudgetResult != "defer_cancelled" || staleTrace.Attention.WouldDecision != sdk.DecisionObserve ||
		staleTrace.Attention.FinalDecision != sdk.DecisionObserve || staleTrace.Attention.FinalReason != "defer_cancelled" {
		t.Fatalf("unexpected stale defer trace: %+v", staleTrace.Attention)
	}
	if random.Calls() != 3 {
		// 第一、二次软判定和第三次恢复判定各采样一次；过期键在采样前直接拒绝。
		t.Fatalf("stale deferred event should not sample randomness; calls=%d", random.Calls())
	}
}

func TestActiveConsecutiveLimitResetAndHardReset(t *testing.T) {
	t.Run("streak_window_expires", func(t *testing.T) {
		clock := testkit.NewFakeClock(time.Unix(3000, 0))
		cfg := attention.Config{
			Mode:                           attention.ModeActive,
			RandomProbability:              1,
			MaxConsecutiveProactiveReplies: 1,
			ProactiveStreakResetSeconds:    10,
			MaxDeferAttempts:               3,
		}
		p := attention.NewWithOptions(cfg, attention.Options{Clock: clock, Random: &sequenceRandom{values: []float64{0}}}).(sdk.Decider)
		if d, _ := decideWithTrace(t, p, groupEvent("streak-1", "conv:streak")); d.Kind != sdk.DecisionReply {
			t.Fatalf("first proactive reply expected: %+v", d)
		}
		clock.Advance(time.Second)
		d, tr := decideWithTrace(t, p, groupEvent("streak-2", "conv:streak"))
		if d.Kind != sdk.DecisionDefer || d.Reason != "proactive_streak" || d.Defer == nil ||
			d.Defer.After != 9*time.Second || d.Defer.MaxAttempts != 3 {
			t.Fatalf("unexpected consecutiveness defer: %+v", d)
		}
		if tr.Attention == nil || tr.Attention.BudgetResult != "consecutive_limit" || tr.Attention.ConsecutiveReplies != 1 ||
			tr.Attention.ConsecutiveLimit != 1 || tr.Attention.WouldAfterMS != 9000 || tr.Attention.AfterMS != 9000 {
			t.Fatalf("unexpected consecutiveness trace: %+v", tr.Attention)
		}
		clock.Advance(10 * time.Second)
		d, tr = decideWithTrace(t, p, groupEvent("streak-3", "conv:streak"))
		if d.Kind != sdk.DecisionReply {
			t.Fatalf("streak should reset after window: %+v", d)
		}
		if tr.Attention == nil || tr.Attention.ConsecutiveReplies != 0 || tr.Attention.BudgetResult != "within_budget" {
			t.Fatalf("expired streak should be written back before trace: %+v", tr.Attention)
		}
	})

	t.Run("hard_trigger_resets_streak", func(t *testing.T) {
		clock := testkit.NewFakeClock(time.Unix(3500, 0))
		cfg := attention.Config{
			Mode:                           attention.ModeActive,
			RandomProbability:              1,
			MaxConsecutiveProactiveReplies: 1,
			ProactiveStreakResetSeconds:    600,
			MaxDeferAttempts:               3,
		}
		p := attention.NewWithOptions(cfg, attention.Options{Clock: clock, Random: &sequenceRandom{values: []float64{0}}}).(sdk.Decider)
		_, _ = decideWithTrace(t, p, groupEvent("hard-reset-1", "conv:hard-reset"))
		clock.Advance(time.Second)
		at := groupEvent("hard-reset-at", "conv:hard-reset")
		at.Mentions = []sdk.ActorID{at.Self}
		hard, _ := decideWithTrace(t, p, at)
		if hard.Kind != sdk.DecisionReply || hard.Reason != "at_bot" {
			t.Fatalf("hard trigger expected reply: %+v", hard)
		}
		clock.Advance(time.Second)
		after, _ := decideWithTrace(t, p, groupEvent("hard-reset-2", "conv:hard-reset"))
		if after.Kind != sdk.DecisionReply || after.Reason != "random" {
			t.Fatalf("hard trigger should reset proactive streak: %+v", after)
		}
	})
}

func TestActiveSlidingWindowBudgetAndExpiry(t *testing.T) {
	clock := testkit.NewFakeClock(time.Unix(4000, 0))
	cfg := attention.Config{
		Mode:                           attention.ModeActive,
		RandomProbability:              1,
		ProactiveWindowSeconds:         30,
		ProactiveWindowBudget:          2,
		MaxDeferAttempts:               3,
		RandomCooldownSeconds:          0,
		MaxConsecutiveProactiveReplies: 0,
	}
	p := attention.NewWithOptions(cfg, attention.Options{Clock: clock, Random: &sequenceRandom{values: []float64{0}}}).(sdk.Decider)
	for i := 0; i < 2; i++ {
		d, _ := decideWithTrace(t, p, groupEvent("win-"+string(rune('a'+i)), "conv:window"))
		if d.Kind != sdk.DecisionReply {
			t.Fatalf("window warmup %d should reply: %+v", i, d)
		}
		clock.Advance(time.Second)
	}
	d, tr := decideWithTrace(t, p, groupEvent("win-defer", "conv:window"))
	if d.Kind != sdk.DecisionDefer || d.Reason != "proactive_window_budget" || d.Defer == nil ||
		d.Defer.After != 28*time.Second || d.Defer.MaxAttempts != 3 {
		t.Fatalf("unexpected window defer: %+v", d)
	}
	if tr.Attention == nil || tr.Attention.BudgetResult != "window_budget" || tr.Attention.WindowReplies != 2 ||
		tr.Attention.WindowLimit != 2 || tr.Attention.WindowSeconds != 30 || tr.Attention.WouldAfterMS != 28000 {
		t.Fatalf("unexpected window trace: %+v", tr.Attention)
	}
	clock.Advance(28 * time.Second)
	d, tr = decideWithTrace(t, p, groupEvent("win-after", "conv:window"))
	if d.Kind != sdk.DecisionReply {
		t.Fatalf("oldest window entry should expire: %+v", d)
	}
	if tr.Attention == nil || tr.Attention.WindowReplies != 1 || tr.Attention.BudgetResult != "within_budget" {
		t.Fatalf("unexpected post-window trace: %+v", tr.Attention)
	}
}

func TestShadowModeMatchesOffAndTracksHypotheticalActive(t *testing.T) {
	base := time.Unix(5000, 0)
	cfgBase := attention.Config{
		Mode:                           attention.ModeOff,
		RandomProbability:              1,
		RandomCooldownSeconds:          0,
		MaxConsecutiveProactiveReplies: 1,
		ProactiveStreakResetSeconds:    600,
		ProactiveWindowSeconds:         0,
		MaxDeferAttempts:               3,
	}
	offClock := testkit.NewFakeClock(base)
	shadowClock := testkit.NewFakeClock(base)
	off := attention.NewWithOptions(cfgBase, attention.Options{Clock: offClock, Random: &sequenceRandom{values: []float64{0}}}).(sdk.Decider)
	cfgShadow := cfgBase
	cfgShadow.Mode = attention.ModeShadow
	shadow := attention.NewWithOptions(cfgShadow, attention.Options{Clock: shadowClock, Random: &sequenceRandom{values: []float64{0}}}).(sdk.Decider)

	var shadowTraces []*sdk.Trace
	for i := 0; i < 3; i++ {
		ev := groupEvent("shadow-"+string(rune('a'+i)), "conv:shadow")
		actualOff, _ := decideWithTrace(t, off, ev)
		actualShadow, tr := decideWithTrace(t, shadow, ev)
		if actualShadow.Kind != actualOff.Kind || actualShadow.Reason != actualOff.Reason {
			t.Fatalf("shadow changed actual decision at %d: off=%+v shadow=%+v", i, actualOff, actualShadow)
		}
		shadowTraces = append(shadowTraces, tr)
		offClock.Advance(time.Second)
		shadowClock.Advance(time.Second)
	}
	if shadowTraces[0].Attention == nil || shadowTraces[0].Attention.WouldDecision != sdk.DecisionReply ||
		shadowTraces[0].Attention.WouldReason != "random" || shadowTraces[0].Attention.BudgetResult != "within_budget" {
		t.Fatalf("unexpected first shadow trace: %+v", shadowTraces[0].Attention)
	}
	for i := 1; i < 3; i++ {
		a := shadowTraces[i].Attention
		if a == nil || a.Mode != attention.ModeShadow || a.PolicyApplied || a.WouldDecision != sdk.DecisionDefer ||
			a.WouldReason != "proactive_streak" || a.BudgetResult != "consecutive_limit" || a.FinalDecision != sdk.DecisionReply {
			t.Fatalf("unexpected shadow trace %d: %+v", i, a)
		}
	}
	rep := shadow.(sdk.Reporter).Report(context.Background())
	if rep.Counters["reply"] != 3 || rep.Counters["shadow_would_defer"] != 2 || rep.Counters["shadow_divergence"] != 2 {
		t.Fatalf("unexpected shadow report counters: %+v", rep.Counters)
	}
	if rep.Details["last_mode"] != attention.ModeShadow || rep.Details["last_would_decision"] != string(sdk.DecisionDefer) ||
		rep.Details["last_would_reason"] != "proactive_streak" {
		t.Fatalf("unexpected shadow details: %+v", rep.Details)
	}

	// shadow 虚拟状态也必须跟随硬触发重置。
	offClock2 := testkit.NewFakeClock(base)
	shadowClock2 := testkit.NewFakeClock(base)
	_ = offClock2
	shadow2 := attention.NewWithOptions(cfgShadow, attention.Options{Clock: shadowClock2, Random: &sequenceRandom{values: []float64{0}}}).(sdk.Decider)
	_, _ = decideWithTrace(t, shadow2, groupEvent("shadow-reset-1", "conv:shadow-reset"))
	at := groupEvent("shadow-reset-at", "conv:shadow-reset")
	at.Mentions = []sdk.ActorID{at.Self}
	_, _ = decideWithTrace(t, shadow2, at)
	shadowClock2.Advance(2 * time.Second)
	_, tr := decideWithTrace(t, shadow2, groupEvent("shadow-reset-2", "conv:shadow-reset"))
	if tr.Attention == nil || tr.Attention.WouldDecision != sdk.DecisionReply || tr.Attention.ConsecutiveReplies != 0 {
		t.Fatalf("shadow virtual state did not reset on hard trigger: %+v", tr.Attention)
	}
}

func TestDeterministicRandomAndSamplingBoundaries(t *testing.T) {
	clock := testkit.NewFakeClock(time.Unix(6000, 0))
	cfg := attention.Config{
		Mode:                           attention.ModeActive,
		RandomProbability:              0.5,
		MaxConsecutiveProactiveReplies: 0,
		ProactiveWindowSeconds:         0,
		MaxDeferAttempts:               3,
	}

	t.Run("injected_sequence", func(t *testing.T) {
		random := &sequenceRandom{values: []float64{0.1, 0.9}}
		p := attention.NewWithOptions(cfg, attention.Options{Clock: clock, Random: random}).(sdk.Decider)
		first, firstTrace := decideWithTrace(t, p, groupEvent("seq-1", "conv:seq-1"))
		if first.Kind != sdk.DecisionReply || random.Calls() != 1 || firstTrace.Attention == nil ||
			!firstTrace.Attention.RandomSampled || firstTrace.Attention.RandomValue != 0.1 || firstTrace.Attention.Signal != "random" {
			t.Fatalf("unexpected first sampled decision: %+v trace=%+v calls=%d", first, firstTrace.Attention, random.Calls())
		}
		second, secondTrace := decideWithTrace(t, p, groupEvent("seq-2", "conv:seq-2"))
		if second.Kind != sdk.DecisionObserve || second.Reason != "not_addressed" || random.Calls() != 2 ||
			secondTrace.Attention == nil || secondTrace.Attention.RandomValue != 0.9 || secondTrace.Attention.Signal != "none" ||
			secondTrace.Attention.BudgetResult != "probability_miss" {
			t.Fatalf("unexpected second sampled decision: %+v trace=%+v calls=%d", second, secondTrace.Attention, random.Calls())
		}
	})

	t.Run("fixed_seed_is_reproducible", func(t *testing.T) {
		twoPlugins := func() [2]sdk.Decider {
			makeOne := func() sdk.Decider {
				c := cfg
				c.RandomSeed = 42
				return attention.NewWithOptions(c, attention.Options{Clock: clock}).(sdk.Decider)
			}
			return [2]sdk.Decider{makeOne(), makeOne()}
		}
		plugins := twoPlugins()
		for i := 0; i < 24; i++ {
			ev := groupEvent("seed-"+string(rune('a'+i)), "conv:seed-"+string(rune('a'+i)))
			a, _ := decideWithTrace(t, plugins[0], ev)
			b, _ := decideWithTrace(t, plugins[1], ev)
			if a.Kind != b.Kind || a.Reason != b.Reason {
				t.Fatalf("same seed diverged at %d: %+v vs %+v", i, a, b)
			}
		}
	})

	t.Run("hard_paths_never_sample", func(t *testing.T) {
		random := &sequenceRandom{values: []float64{0}}
		p := attention.NewWithOptions(cfg, attention.Options{Clock: clock, Random: random}).(sdk.Decider)
		for _, ev := range []sdk.Event{
			{Kind: "message.created", Conversation: sdk.Conversation{ID: "conv:sample-hard", Kind: "private"}},
			{Kind: "agent.result", Conversation: sdk.Conversation{ID: "conv:sample-hard", Kind: "group"}},
			{Kind: "notice.created", Conversation: sdk.Conversation{ID: "conv:sample-hard", Kind: "group"}},
		} {
			_, _ = decideWithTrace(t, p, ev)
		}
		if random.Calls() != 0 {
			t.Fatalf("hard/non-message paths sampled randomness %d times", random.Calls())
		}
	})
}

func TestActiveCancelKeyIsolationAndCrossConversationRejection(t *testing.T) {
	clock := testkit.NewFakeClock(time.Unix(7000, 0))
	cfg := attention.Config{
		Mode:                  attention.ModeActive,
		RandomProbability:     1,
		RandomCooldownSeconds: 30,
		MaxDeferAttempts:      3,
	}
	p := attention.NewWithOptions(cfg, attention.Options{Clock: clock, Random: &sequenceRandom{values: []float64{0}}}).(sdk.Decider)

	keys := make(map[string]string, 2)
	for i, convID := range []string{"conv:alpha", "conv:beta"} {
		first, _ := decideWithTrace(t, p, groupEvent("iso-"+string(rune('a'+i))+"-r", convID))
		if first.Kind != sdk.DecisionReply {
			t.Fatalf("first decision for %s should reply: %+v", convID, first)
		}
		clock.Advance(time.Second)
		deferred, _ := decideWithTrace(t, p, groupEvent("iso-"+string(rune('a'+i))+"-d", convID))
		if deferred.Kind != sdk.DecisionDefer || deferred.Defer == nil {
			t.Fatalf("second decision for %s should defer: %+v", convID, deferred)
		}
		keys[convID] = deferred.Defer.CancelKey
	}
	if keys["conv:alpha"] == "" || keys["conv:alpha"] == keys["conv:beta"] {
		t.Fatalf("conversation keys must be distinct and opaque: %+v", keys)
	}

	// 将 alpha 的键投递到 beta 必须被视为过期，避免跨会话错误取消。
	betaStale := groupEvent("iso-beta-stale", "conv:beta")
	betaStale.Meta["defer_cancel_key"] = keys["conv:alpha"]
	betaStale.Meta["defer_attempt"] = "1"
	got, tr := decideWithTrace(t, p, betaStale)
	if got.Kind != sdk.DecisionObserve || got.Reason != "defer_cancelled" || tr.Attention == nil ||
		tr.Attention.BudgetResult != "defer_cancelled" {
		t.Fatalf("cross-conversation cancel key accepted: %+v trace=%+v", got, tr.Attention)
	}

	// alpha 自己有效的重投键仍会被识别并重新评估。
	alphaValid := groupEvent("iso-alpha-valid", "conv:alpha")
	alphaValid.Meta["defer_cancel_key"] = keys["conv:alpha"]
	alphaValid.Meta["defer_attempt"] = "1"
	got, tr = decideWithTrace(t, p, alphaValid)
	if got.Reason == "defer_cancelled" || tr.Attention == nil || tr.Attention.BudgetResult == "defer_cancelled" || tr.Attention.DeferAttempt != 1 {
		t.Fatalf("own cancel key was rejected: %+v trace=%+v", got, tr.Attention)
	}
}

func TestAttentionTraceAndReportDoNotLeakContentOrIdentifiers(t *testing.T) {
	clock := testkit.NewFakeClock(time.Unix(8000, 0))
	cfg := attention.Config{
		Mode:                  attention.ModeActive,
		RandomProbability:     1,
		RandomCooldownSeconds: 30,
		MaxDeferAttempts:      3,
	}
	p := attention.NewWithOptions(cfg, attention.Options{Clock: clock, Random: &sequenceRandom{values: []float64{0}}}).(sdk.Decider)
	ev := groupEvent("privacy-1", string(secretConversationID))
	ev.Actor = sdk.Actor{ID: "secret-actor-id-7123", Name: "秘密用户"}
	ev.Parts = []sdk.Part{{Type: sdk.PartText, Text: "这是绝对不能出现在诊断里的正文"}}
	_, _ = decideWithTrace(t, p, ev)
	clock.Advance(time.Second)
	ev = groupEvent("privacy-2", string(secretConversationID))
	ev.Actor = sdk.Actor{ID: "secret-actor-id-7123", Name: "秘密用户"}
	ev.Parts = []sdk.Part{{Type: sdk.PartText, Text: "这是绝对不能出现在诊断里的正文"}}
	_, tr := decideWithTrace(t, p, ev)
	if tr.Attention == nil {
		t.Fatal("missing attention trace")
	}
	rawTrace, err := json.Marshal(tr.Attention)
	if err != nil {
		t.Fatalf("marshal attention trace: %v", err)
	}
	rawReport, err := json.Marshal(p.(sdk.Reporter).Report(context.Background()))
	if err != nil {
		t.Fatalf("marshal attention report: %v", err)
	}
	for _, raw := range [][]byte{rawTrace, rawReport} {
		for _, secret := range []string{string(secretConversationID), "secret-actor-id-7123", "秘密用户", "绝对不能出现在诊断里的正文"} {
			if strings.Contains(string(raw), secret) {
				t.Fatalf("attention telemetry leaked %q: %s", secret, raw)
			}
		}
	}
	if tr.Attention.PolicyVersion != attention.PolicyVersion || tr.Attention.FinalReason != "random_cooldown" {
		t.Fatalf("expected policy version and final reason in trace: %+v", tr.Attention)
	}
}

func TestConcurrentConversationsKeepIsolatedAttentionState(t *testing.T) {
	clock := testkit.NewFakeClock(time.Unix(9000, 0))
	cfg := attention.Config{
		Mode:                  attention.ModeActive,
		RandomProbability:     1,
		RandomCooldownSeconds: 60,
		MaxDeferAttempts:      3,
	}
	p := attention.NewWithOptions(cfg, attention.Options{Clock: clock, Random: &sequenceRandom{values: []float64{0}}}).(sdk.Decider)
	const conversations = 24
	errs := make(chan string, conversations)
	keys := make(chan string, conversations)
	var wg sync.WaitGroup
	for i := 0; i < conversations; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			convID := "conv:concurrent:" + string(rune('a'+i))
			first, err := p.Decide(context.Background(), &sdk.Turn{Event: groupEvent("cc-first-"+string(rune('a'+i)), convID), Trace: &sdk.Trace{}})
			if err != nil || first.Kind != sdk.DecisionReply {
				errs <- "first decision not reply: " + convID
				return
			}
			second, err := p.Decide(context.Background(), &sdk.Turn{Event: groupEvent("cc-second-"+string(rune('a'+i)), convID), Trace: &sdk.Trace{}})
			if err != nil || second.Kind != sdk.DecisionDefer || second.Defer == nil || second.Defer.CancelKey == "" {
				errs <- "second decision not defer: " + convID
				return
			}
			keys <- second.Defer.CancelKey
		}(i)
	}
	wg.Wait()
	close(errs)
	close(keys)
	for msg := range errs {
		t.Error(msg)
	}
	seen := make(map[string]struct{}, conversations)
	for key := range keys {
		if _, duplicate := seen[key]; duplicate {
			t.Fatalf("duplicate cancel key across conversations: %q", key)
		}
		seen[key] = struct{}{}
	}
	if len(seen) != conversations {
		t.Fatalf("got %d isolated keys, want %d", len(seen), conversations)
	}
}
