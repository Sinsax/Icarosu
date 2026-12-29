package emotion_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"icarosu/internal/config"
	"icarosu/internal/kernel"
	"icarosu/internal/plugins/drive/emotion"
	"icarosu/internal/sdk"
	"icarosu/internal/sdk/testkit"
	"icarosu/internal/store"
)

func newEmotionForTest(cfg emotion.Config, opts emotion.Options) sdk.Plugin {
	return emotion.NewWithOptions(cfg, opts)
}

func observeAppraisal(t *testing.T, p sdk.Plugin, conv sdk.ConversationID, label string, valence, arousal, dominance float64) {
	t.Helper()
	p.(sdk.Observer).Observe(context.Background(), sdk.Event{
		ID:           sdk.EventID("appraisal:" + string(conv) + ":" + label),
		Kind:         "emotion.appraised",
		Conversation: sdk.Conversation{ID: conv, Kind: "group"},
		Meta: map[string]string{
			"label":     label,
			"valence":   fmt.Sprintf("%.4f", valence),
			"arousal":   fmt.Sprintf("%.4f", arousal),
			"dominance": fmt.Sprintf("%.4f", dominance),
		},
	})
}

func reportedFloat(t *testing.T, report sdk.ModuleReport, key string) float64 {
	t.Helper()
	v, ok := report.Details[key]
	if !ok {
		t.Fatalf("report detail %q missing: %+v", key, report.Details)
	}
	f, ok := v.(float64)
	if !ok {
		t.Fatalf("report detail %q has type %T", key, v)
	}
	return f
}

func TestEmotionStyleBlocksDifferForHighAndLowState(t *testing.T) {
	p := newEmotionForTest(emotion.DefaultConfig(), emotion.Options{Clock: testkit.NewFakeClock(time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC))})
	highConv := sdk.ConversationID("qq:group:high")
	lowConv := sdk.ConversationID("qq:group:low")
	observeAppraisal(t, p, highConv, "兴奋", 0.9, 0.9, 0.6)
	observeAppraisal(t, p, lowConv, "低落", -0.9, 0.2, -0.6)

	highBlocks, err := p.(sdk.ContextProvider).Provide(context.Background(), &sdk.Turn{Event: sdk.Event{Conversation: sdk.Conversation{ID: highConv}}})
	if err != nil {
		t.Fatalf("Provide high: %v", err)
	}
	lowBlocks, err := p.(sdk.ContextProvider).Provide(context.Background(), &sdk.Turn{Event: sdk.Event{Conversation: sdk.Conversation{ID: lowConv}}})
	if err != nil {
		t.Fatalf("Provide low: %v", err)
	}
	if len(highBlocks) != 1 || len(lowBlocks) != 1 {
		t.Fatalf("expected one style block each: high=%+v low=%+v", highBlocks, lowBlocks)
	}
	if highBlocks[0].Priority != 90 || !strings.Contains(highBlocks[0].Content, "活泼外放") {
		t.Fatalf("high style block = %+v", highBlocks[0])
	}
	if !strings.Contains(lowBlocks[0].Content, "低沉安静") {
		t.Fatalf("low style block = %+v", lowBlocks[0])
	}
	if highBlocks[0].Content == lowBlocks[0].Content {
		t.Fatalf("high and low style blocks must differ: %q", highBlocks[0].Content)
	}
	if !strings.Contains(highBlocks[0].Content, "不改变安全规则和工具权限") {
		t.Fatalf("style block must preserve safety boundary: %q", highBlocks[0].Content)
	}
}

func TestEmotionToolOrderChangesAcrossHighAndLowState(t *testing.T) {
	cfg := emotion.DefaultConfig()
	p := newEmotionForTest(cfg, emotion.Options{Clock: testkit.NewFakeClock(time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC))})
	all := []sdk.ToolSpec{
		{Name: "playful", Tags: []string{"playful"}},
		{Name: "social", Tags: []string{"social"}},
		{Name: "analytical", Tags: []string{"analytical"}},
		{Name: "quiet", Tags: []string{"quiet"}},
		{Name: "neutral"},
	}
	high := &sdk.Turn{Event: sdk.Event{Conversation: sdk.Conversation{ID: "high"}}, Emotion: &sdk.EmotionState{Valence: 0.8, Arousal: 0.8, Dominance: 0.3, Intensity: 0.70}}
	low := &sdk.Turn{Event: sdk.Event{Conversation: sdk.Conversation{ID: "low"}}, Emotion: &sdk.EmotionState{Valence: -0.8, Arousal: 0.2, Dominance: -0.3, Intensity: 0.49}}

	highOrder, err := p.(sdk.ToolSelector).SelectTools(context.Background(), high, all)
	if err != nil {
		t.Fatalf("SelectTools high: %v", err)
	}
	lowOrder, err := p.(sdk.ToolSelector).SelectTools(context.Background(), low, all)
	if err != nil {
		t.Fatalf("SelectTools low: %v", err)
	}
	if highOrder[0].Name != "playful" || highOrder[1].Name != "social" {
		t.Fatalf("high-state order = %v", toolNames(highOrder))
	}
	if lowOrder[0].Name != "analytical" || lowOrder[1].Name != "quiet" {
		t.Fatalf("low-state order = %v", toolNames(lowOrder))
	}
	if toolNames(highOrder)[0] == toolNames(lowOrder)[0] {
		t.Fatalf("high and low states did not change tool ordering: %v", toolNames(highOrder))
	}
}

func TestEmotionAffinityCanOverrideTagOrdering(t *testing.T) {
	cfg := emotion.DefaultConfig()
	cfg.ToolAffinity = map[string]string{"plain": "positive"}
	p := newEmotionForTest(cfg, emotion.Options{Clock: testkit.NewFakeClock(time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC))})
	all := []sdk.ToolSpec{{Name: "plain"}, {Name: "playful", Tags: []string{"playful"}}, {Name: "analytical", Tags: []string{"analytical"}}}
	high := &sdk.Turn{Emotion: &sdk.EmotionState{Valence: 0.8, Arousal: 0.8, Dominance: 0.3, Intensity: 0.70}}
	low := &sdk.Turn{Emotion: &sdk.EmotionState{Valence: -0.8, Arousal: 0.2, Dominance: -0.3, Intensity: 0.49}}

	highOrder, _ := p.(sdk.ToolSelector).SelectTools(context.Background(), high, all)
	lowOrder, _ := p.(sdk.ToolSelector).SelectTools(context.Background(), low, all)
	if highOrder[0].Name != "plain" {
		t.Fatalf("positive affinity should lead in high state: %v", toolNames(highOrder))
	}
	for i, spec := range lowOrder {
		if spec.Name != "plain" {
			continue
		}
		if i != len(lowOrder)-1 {
			t.Fatalf("positive affinity should sink in negative state: %v", toolNames(lowOrder))
		}
	}
	reasons := p.(sdk.ToolSelectionReasoner).ToolSelectionReasons(context.Background(), high, all)
	if !strings.Contains(reasons["plain"], "affinity:positive") {
		t.Fatalf("affinity reason missing: %+v", reasons)
	}
}

func TestEmotionSelectorCombinesSignalsAndPreservesTieOrder(t *testing.T) {
	cfg := emotion.DefaultConfig()
	cfg.ToolAffinity = map[string]string{"affinity_tool": "positive"}
	p := newEmotionForTest(cfg, emotion.Options{Clock: testkit.NewFakeClock(time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC))})
	turn := &sdk.Turn{
		Emotion: &sdk.EmotionState{Valence: 0.8, Arousal: 0.8, Dominance: 0.4, Intensity: 0.73},
		Learning: []sdk.LearningItem{
			{Kind: "skill", Status: "active", Confidence: 0.9, ToolHints: []string{"learned_tool", "both_tool"}},
			{Kind: "skill", Status: "archived", Confidence: 1.0, ToolHints: []string{"archived_tool"}},
		},
		Working: &sdk.WorkingSet{HotTools: []sdk.ToolHotness{{Tool: "hot_tool", Weight: 0.8}, {Tool: "both_tool", Weight: 0.8}}},
	}
	all := []sdk.ToolSpec{
		{Name: "neutral_a"},
		{Name: "neutral_b"},
		{Name: "archived_tool"},
		{Name: "hot_tool"},
		{Name: "affinity_tool"},
		{Name: "learned_tool"},
		{Name: "both_tool"},
	}
	ranked, err := p.(sdk.ToolSelector).SelectTools(context.Background(), turn, all)
	if err != nil {
		t.Fatalf("SelectTools: %v", err)
	}
	want := []string{"both_tool", "learned_tool", "affinity_tool", "hot_tool", "neutral_a", "neutral_b", "archived_tool"}
	if got := toolNames(ranked); strings.Join(got, ",") != strings.Join(want, ",") {
		t.Fatalf("combined ranking = %v, want %v", got, want)
	}
	reasons := p.(sdk.ToolSelectionReasoner).ToolSelectionReasons(context.Background(), turn, all)
	if reasons["both_tool"] != "learning:0.90,hot:0.80" {
		t.Fatalf("combined reason = %q", reasons["both_tool"])
	}
	if reasons["affinity_tool"] != "affinity:positive" {
		t.Fatalf("affinity reason = %q", reasons["affinity_tool"])
	}
	if reasons["archived_tool"] != "neutral" {
		t.Fatalf("archived learning hint must be ignored: %q", reasons["archived_tool"])
	}
	if reasons["neutral_a"] != "neutral" || reasons["neutral_b"] != "neutral" {
		t.Fatalf("neutral reasons = %+v", reasons)
	}
}

func TestEmotionConfigProfilesGainsAndMaxDelta(t *testing.T) {
	base := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)
	volatileCfg := emotion.DefaultConfig()
	volatile := newEmotionForTest(volatileCfg, emotion.Options{Clock: testkit.NewFakeClock(base)})
	volReport := volatile.(sdk.Reporter).Report(context.Background())
	if volatileCfg.DebugVolatile != true || !strings.Contains(fmt.Sprint(volReport.Details["debug_volatile"]), "true") {
		t.Fatalf("volatile profile not active: %+v", volReport.Details)
	}
	if got := reportedFloat(t, volReport, "valence_gain"); math.Abs(got-0.40) > 1e-9 {
		t.Fatalf("volatile valence gain = %v", got)
	}
	if got := reportedFloat(t, volReport, "max_delta"); math.Abs(got-0.80) > 1e-9 {
		t.Fatalf("volatile max delta = %v", got)
	}

	stableCfg := emotion.DefaultConfig()
	stableCfg.DebugVolatile = false
	stable := newEmotionForTest(stableCfg, emotion.Options{Clock: testkit.NewFakeClock(base)})
	stableReport := stable.(sdk.Reporter).Report(context.Background())
	if got := reportedFloat(t, stableReport, "valence_gain"); math.Abs(got-0.25) > 1e-9 {
		t.Fatalf("stable valence gain = %v", got)
	}
	if got := reportedFloat(t, stableReport, "max_delta"); math.Abs(got-0.35) > 1e-9 {
		t.Fatalf("stable max delta = %v", got)
	}
	if got := reportedFloat(t, stableReport, "decay_minutes"); math.Abs(got-20) > 1e-9 {
		t.Fatalf("stable decay minutes = %v", got)
	}

	cappedCfg := emotion.DefaultConfig()
	cappedCfg.MaxDelta = 0.10
	cappedCfg.FastTrack = true
	capped := newEmotionForTest(cappedCfg, emotion.Options{Clock: testkit.NewFakeClock(base)})
	capped.(sdk.Observer).Observe(context.Background(), sdk.Event{
		ID:           "praise",
		Kind:         "message.created",
		Conversation: sdk.Conversation{ID: "capped"},
		Parts:        []sdk.Part{{Type: sdk.PartText, Text: "哈哈谢谢好耶"}},
	})
	st, err := capped.(sdk.EmotionProvider).Emotion(context.Background(), "capped")
	if err != nil {
		t.Fatalf("Emotion: %v", err)
	}
	if math.Abs(st.Valence-0.10) > 1e-9 || math.Abs(st.Arousal-0.10) > 1e-9 || math.Abs(st.Dominance-0.10) > 1e-9 {
		t.Fatalf("MaxDelta not applied: %+v", st)
	}

	// Fast track must not bypass explicit stable overrides.
	explicitCfg := emotion.DefaultConfig()
	explicitCfg.DebugVolatile = false
	explicitCfg.ValenceGain = 0.11
	explicitCfg.MaxDelta = 0.22
	explicit := newEmotionForTest(explicitCfg, emotion.Options{Clock: testkit.NewFakeClock(base)})
	explicitReport := explicit.(sdk.Reporter).Report(context.Background())
	if got := reportedFloat(t, explicitReport, "valence_gain"); math.Abs(got-0.11) > 1e-9 {
		t.Fatalf("explicit gain overridden: %v", got)
	}
	if got := reportedFloat(t, explicitReport, "max_delta"); math.Abs(got-0.22) > 1e-9 {
		t.Fatalf("explicit max delta overridden: %v", got)
	}
}

func TestEmotionDecaysOncePerTimestampAndRelaxesLabel(t *testing.T) {
	base := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)
	clock := testkit.NewFakeClock(base)
	p := newEmotionForTest(emotion.DefaultConfig(), emotion.Options{Clock: clock})
	conv := sdk.Conversation{ID: "qq:group:decay"}
	set := p.(sdk.ToolProvider).Tools()[0]
	if _, err := set.Execute(context.Background(), sdk.ToolCall{
		Conversation: conv,
		Arguments:    []byte(`{"valence":0.8,"arousal":0.8,"dominance":0.4,"label":"兴奋"}`),
	}); err != nil {
		t.Fatalf("emotion_set: %v", err)
	}

	clock.Advance(5 * time.Minute)
	if err := p.(sdk.TurnHook).BeforeTurn(context.Background(), &sdk.Turn{Event: sdk.Event{Conversation: conv}}); err != nil {
		t.Fatalf("BeforeTurn: %v", err)
	}
	afterBefore, err := p.(sdk.EmotionProvider).Emotion(context.Background(), conv.ID)
	if err != nil {
		t.Fatalf("Emotion after BeforeTurn: %v", err)
	}
	factor := math.Exp(-1)
	if math.Abs(afterBefore.Valence-0.8*factor) > 1e-6 || math.Abs(afterBefore.Arousal-0.8*factor) > 1e-6 || math.Abs(afterBefore.Dominance-0.4*factor) > 1e-6 {
		t.Fatalf("decay mismatch: %+v", afterBefore)
	}
	if !afterBefore.UpdatedAt.Equal(clock.Now()) {
		t.Fatalf("decay timestamp = %s, want %s", afterBefore.UpdatedAt, clock.Now())
	}
	again, _ := p.(sdk.EmotionProvider).Emotion(context.Background(), conv.ID)
	if !again.UpdatedAt.Equal(afterBefore.UpdatedAt) || again.Valence != afterBefore.Valence {
		t.Fatalf("same-timestamp read decayed twice: first=%+v again=%+v", afterBefore, again)
	}

	clock.Advance(24 * time.Hour)
	relaxed, _ := p.(sdk.EmotionProvider).Emotion(context.Background(), conv.ID)
	if math.Abs(relaxed.Valence) > 1e-6 || relaxed.Arousal > 1e-6 || math.Abs(relaxed.Dominance) > 1e-6 || relaxed.Label != "平静" {
		t.Fatalf("long decay did not relax to neutral label: %+v", relaxed)
	}
}

func openEmotionStore(t *testing.T) *store.Store {
	t.Helper()
	st, err := store.Open(config.StoreConfig{Driver: "sqlite", DSN: filepath.Join(t.TempDir(), "emotion.db")})
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })
	return st
}

func TestEmotionStatePersistsLazilyAndRestoresAcrossRestart(t *testing.T) {
	st := openEmotionStore(t)
	base := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)
	clock := testkit.NewFakeClock(base)
	conv := sdk.Conversation{ID: "qq:group:persist"}

	// Seed the database before construction: the first read must lazily load it.
	if err := st.SaveEmotionState(store.EmotionStateRecord{
		ConversationID: string(conv.ID), Valence: 0.5, Arousal: 0.6, Dominance: 0.2,
		Intensity: 0.58, Label: "愉快", UpdatedAt: base,
	}); err != nil {
		t.Fatalf("seed emotion: %v", err)
	}
	p1 := newEmotionForTest(emotion.DefaultConfig(), emotion.Options{Store: st, Clock: clock})
	loaded, err := p1.(sdk.EmotionProvider).Emotion(context.Background(), conv.ID)
	if err != nil || math.Abs(loaded.Valence-0.5) > 1e-9 || loaded.Label != "愉快" {
		t.Fatalf("lazy load: state=%+v err=%v", loaded, err)
	}

	set := p1.(sdk.ToolProvider).Tools()[0]
	if _, err := set.Execute(context.Background(), sdk.ToolCall{
		Conversation: conv, Arguments: []byte(`{"valence":0.75,"arousal":0.55,"dominance":0.35,"label":"自信"}`),
	}); err != nil {
		t.Fatalf("emotion_set: %v", err)
	}
	rec, err := st.LoadEmotionState(string(conv.ID))
	if err != nil {
		t.Fatalf("LoadEmotionState: %v", err)
	}
	if rec.Label != "自信" || math.Abs(rec.Valence-0.75) > 1e-9 || !rec.UpdatedAt.Equal(base) {
		t.Fatalf("persisted record = %+v", rec)
	}

	// A fresh plugin instance sharing the same store reproduces the state.
	p2 := newEmotionForTest(emotion.DefaultConfig(), emotion.Options{Store: st, Clock: clock})
	restored, err := p2.(sdk.EmotionProvider).Emotion(context.Background(), conv.ID)
	if err != nil || restored.Label != "自信" || math.Abs(restored.Valence-0.75) > 1e-9 || math.Abs(restored.Arousal-0.55) > 1e-9 {
		t.Fatalf("restored state = %+v err=%v", restored, err)
	}
	if !restored.UpdatedAt.Equal(base) {
		t.Fatalf("restored timestamp = %s, want %s", restored.UpdatedAt, base)
	}
}

type fakeEmotionStore struct {
	mu        sync.Mutex
	record    store.EmotionStateRecord
	loadErr   error
	saveErr   error
	loads     int
	saves     int
	lastSaved store.EmotionStateRecord
}

func (s *fakeEmotionStore) LoadEmotionState(string) (store.EmotionStateRecord, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.loads++
	if s.loadErr != nil {
		return store.EmotionStateRecord{}, s.loadErr
	}
	return s.record, nil
}

func (s *fakeEmotionStore) SaveEmotionState(record store.EmotionStateRecord) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.saves++
	if s.saveErr != nil {
		return s.saveErr
	}
	s.record = record
	s.lastSaved = record
	return nil
}

func TestEmotionStoreFailuresAreFailOpen(t *testing.T) {
	fs := &fakeEmotionStore{loadErr: errors.New("load exploded"), saveErr: errors.New("save exploded")}
	p := newEmotionForTest(emotion.DefaultConfig(), emotion.Options{Store: fs, Clock: testkit.NewFakeClock(time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC))})
	p.(sdk.Observer).Observe(context.Background(), sdk.Event{
		ID:           "failing-store-fast-track",
		Kind:         "message.created",
		Conversation: sdk.Conversation{ID: "qq:group:fail-open"},
		Parts:        []sdk.Part{{Type: sdk.PartText, Text: "哈哈谢谢"}},
	})
	blocks, err := p.(sdk.ContextProvider).Provide(context.Background(), &sdk.Turn{Event: sdk.Event{Conversation: sdk.Conversation{ID: "qq:group:fail-open"}}})
	if err != nil || len(blocks) != 1 {
		t.Fatalf("load failure must not block in-memory state: blocks=%+v err=%v", blocks, err)
	}
	if _, err := p.(sdk.ToolProvider).Tools()[0].Execute(context.Background(), sdk.ToolCall{
		Conversation: sdk.Conversation{ID: "qq:group:fail-open"},
		Arguments:    []byte(`{"valence":-0.4,"label":"失望"}`),
	}); err != nil {
		t.Fatalf("save failure must be fail-open: %v", err)
	}
	state, _ := p.(sdk.EmotionProvider).Emotion(context.Background(), "qq:group:fail-open")
	if state.Label != "失望" || math.Abs(state.Valence+0.4) > 1e-9 {
		t.Fatalf("in-memory state was not updated: %+v", state)
	}
	fs.mu.Lock()
	loads, saves := fs.loads, fs.saves
	fs.mu.Unlock()
	if loads == 0 || saves == 0 {
		t.Fatalf("store failure path not exercised: loads=%d saves=%d", loads, saves)
	}
}

func TestEmotionAfterTurnUpdatesPADStreakAndTrace(t *testing.T) {
	base := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)
	cfg := emotion.DefaultConfig()
	cfg.ValenceGain = 0.05
	cfg.ArousalGain = 0.05
	cfg.DominanceGain = 0.05
	cfg.MaxDelta = 0.20
	p := newEmotionForTest(cfg, emotion.Options{Clock: testkit.NewFakeClock(base)})
	hook := p.(sdk.TurnHook)

	successConv := sdk.Conversation{ID: "success"}
	successTrace := &sdk.Trace{Tools: []sdk.TraceTool{{Name: "memory_recall", OK: true}, {Name: "calendar", OK: true}}}
	successTurn := &sdk.Turn{ID: "turn-success", Event: sdk.Event{Conversation: successConv}, Trace: successTrace}
	if err := hook.AfterTurn(context.Background(), successTurn, sdk.TurnResult{TurnID: successTurn.ID, Trace: successTrace}); err != nil {
		t.Fatalf("AfterTurn success: %v", err)
	}
	successState, _ := p.(sdk.EmotionProvider).Emotion(context.Background(), successConv.ID)
	if math.Abs(successState.Valence-0.0345) > 1e-9 || math.Abs(successState.Arousal-0.014375) > 1e-9 || math.Abs(successState.Dominance-0.025875) > 1e-9 {
		t.Fatalf("success state = %+v", successState)
	}
	if successTrace.EmotionAfter == nil || math.Abs(successTrace.EmotionAfter.Valence-successState.Valence) > 1e-9 {
		t.Fatalf("success EmotionAfter missing: %+v", successTrace.EmotionAfter)
	}

	failureConv := sdk.Conversation{ID: "failure"}
	failureTrace1 := &sdk.Trace{Tools: []sdk.TraceTool{{Name: "time", OK: false}}}
	failureTurn1 := &sdk.Turn{ID: "turn-fail-1", Event: sdk.Event{Conversation: failureConv}, Trace: failureTrace1}
	if err := hook.AfterTurn(context.Background(), failureTurn1, sdk.TurnResult{TurnID: failureTurn1.ID, Trace: failureTrace1}); err != nil {
		t.Fatalf("AfterTurn first failure: %v", err)
	}
	failOne, _ := p.(sdk.EmotionProvider).Emotion(context.Background(), failureConv.ID)
	if math.Abs(failOne.Valence+0.055) > 1e-9 || math.Abs(failOne.Arousal-0.05) > 1e-9 || math.Abs(failOne.Dominance+0.05) > 1e-9 {
		t.Fatalf("first failure state = %+v", failOne)
	}

	// A separate result-only trace must still receive EmotionAfter; repeated failures grow stronger.
	failureTrace2 := &sdk.Trace{Tools: []sdk.TraceTool{{Name: "time", OK: false}}}
	failureTurn2 := &sdk.Turn{ID: "turn-fail-2", Event: sdk.Event{Conversation: failureConv}}
	if err := hook.AfterTurn(context.Background(), failureTurn2, sdk.TurnResult{TurnID: failureTurn2.ID, Trace: failureTrace2}); err != nil {
		t.Fatalf("AfterTurn second failure: %v", err)
	}
	failTwo, _ := p.(sdk.EmotionProvider).Emotion(context.Background(), failureConv.ID)
	if failTwo.Valence >= failOne.Valence || failTwo.Arousal <= failOne.Arousal {
		t.Fatalf("consecutive failure did not intensify: one=%+v two=%+v", failOne, failTwo)
	}
	if failureTrace2.EmotionAfter == nil || failureTrace2.EmotionAfter.Valence != failTwo.Valence {
		t.Fatalf("result-only trace missing EmotionAfter: %+v", failureTrace2.EmotionAfter)
	}

	// Turn errors without any tool trace still drive failure appraisal.
	errConv := sdk.Conversation{ID: "turn-error"}
	if err := hook.AfterTurn(context.Background(), &sdk.Turn{ID: "turn-error", Event: sdk.Event{Conversation: errConv}}, sdk.TurnResult{Err: errors.New("llm failed")}); err != nil {
		t.Fatalf("AfterTurn error: %v", err)
	}
	errState, _ := p.(sdk.EmotionProvider).Emotion(context.Background(), errConv.ID)
	if errState.Valence >= 0 {
		t.Fatalf("turn error should reduce valence: %+v", errState)
	}
}

func TestEmotionSetClampsAndValidatesArguments(t *testing.T) {
	p := newEmotionForTest(emotion.DefaultConfig(), emotion.Options{Clock: testkit.NewFakeClock(time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC))})
	tool := p.(sdk.ToolProvider).Tools()[0]
	if _, err := tool.Execute(context.Background(), sdk.ToolCall{Conversation: sdk.Conversation{ID: "clamp"}, Arguments: []byte(`{"valence":5,"arousal":-2,"dominance":-9,"label":"  太\n开心   "}`)}); err != nil {
		t.Fatalf("emotion_set clamp: %v", err)
	}
	state, _ := p.(sdk.EmotionProvider).Emotion(context.Background(), "clamp")
	if state.Valence != 1 || state.Arousal != 0 || state.Dominance != -1 || state.Label != "太 开心" {
		t.Fatalf("clamped state = %+v", state)
	}
	if state.Intensity < 0 || state.Intensity > 1 {
		t.Fatalf("intensity out of range: %+v", state)
	}
	if _, err := tool.Execute(context.Background(), sdk.ToolCall{Arguments: []byte(`{"valence":0.2}`)}); err == nil {
		t.Fatal("empty conversation must be rejected")
	}
	if _, err := tool.Execute(context.Background(), sdk.ToolCall{Conversation: sdk.Conversation{ID: "bad-json"}, Arguments: []byte(`{`)}); err == nil {
		t.Fatal("invalid JSON must be rejected")
	}
}

type blockingEmotionLLM struct {
	entered chan struct{}
	once    sync.Once
}

func (l *blockingEmotionLLM) Chat(ctx context.Context, _ []sdk.Message) (string, error) {
	l.once.Do(func() { close(l.entered) })
	<-ctx.Done()
	return "", ctx.Err()
}

func (l *blockingEmotionLLM) Complete(context.Context, []sdk.Message, []sdk.ToolDefinition) (sdk.Response, error) {
	return sdk.Response{}, nil
}

type immediateEmotionRunner struct{}

func (immediateEmotionRunner) Go(ctx context.Context, _ sdk.Job, fn func(context.Context) error) func() {
	jobCtx, cancel := context.WithCancel(ctx)
	go func() { _ = fn(jobCtx) }()
	return cancel
}

type countingEmotionEmitter struct {
	mu     sync.Mutex
	events []sdk.Event
}

func (e *countingEmotionEmitter) Emit(_ context.Context, ev sdk.Event) error {
	e.mu.Lock()
	e.events = append(e.events, ev)
	e.mu.Unlock()
	return nil
}

func (e *countingEmotionEmitter) EmitAfter(_ context.Context, _ time.Duration, ev sdk.Event) error {
	return e.Emit(context.Background(), ev)
}

func (e *countingEmotionEmitter) count() int {
	e.mu.Lock()
	defer e.mu.Unlock()
	return len(e.events)
}

func TestEmotionStopIsIdempotentCancelsSlowTrackAndRejectsWrites(t *testing.T) {
	llm := &blockingEmotionLLM{entered: make(chan struct{})}
	emitter := &countingEmotionEmitter{}
	p := newEmotionForTest(emotion.DefaultConfig(), emotion.Options{LLM: llm, Runner: immediateEmotionRunner{}, Emitter: emitter})
	conv := sdk.Conversation{ID: "qq:group:stop"}
	p.(sdk.Observer).Observe(context.Background(), sdk.Event{
		ID:           "stop-slow",
		Kind:         "message.created",
		Conversation: conv,
		Parts:        []sdk.Part{{Type: sdk.PartText, Text: "哈哈慢轨"}},
	})
	select {
	case <-llm.entered:
	case <-time.After(time.Second):
		t.Fatal("slow appraisal did not start")
	}

	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	stopper := p.(sdk.Stopper)
	if err := stopper.Stop(ctx); err != nil {
		t.Fatalf("Stop must cancel slow appraisal and return: %v", err)
	}
	if err := stopper.Stop(context.Background()); err != nil {
		t.Fatalf("second Stop: %v", err)
	}
	p.(sdk.Observer).Observe(context.Background(), sdk.Event{
		ID:           "after-stop",
		Kind:         "message.created",
		Conversation: conv,
		Parts:        []sdk.Part{{Type: sdk.PartText, Text: "哈哈谢谢"}},
	})
	if emitter.count() != 0 {
		t.Fatalf("stopped plugin emitted appraisal event: %d", emitter.count())
	}
	if _, err := p.(sdk.ToolProvider).Tools()[0].Execute(context.Background(), sdk.ToolCall{
		Conversation: conv,
		Arguments:    []byte(`{"valence":0.5}`),
	}); err == nil || !strings.Contains(err.Error(), "stopped") {
		t.Fatalf("emotion_set after Stop = %v, want stopped error", err)
	}
}

func TestEmotionConcurrentUpdatesAndPersistenceAreRaceSafe(t *testing.T) {
	fs := &fakeEmotionStore{}
	p := newEmotionForTest(emotion.DefaultConfig(), emotion.Options{Store: fs, Clock: testkit.NewFakeClock(time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC))})
	conv := sdk.Conversation{ID: "qq:group:concurrent"}
	const goroutines = 24
	const iterations = 20
	var wg sync.WaitGroup
	var failures atomic.Int64
	wg.Add(goroutines)
	for g := 0; g < goroutines; g++ {
		g := g
		go func() {
			defer wg.Done()
			for i := 0; i < iterations; i++ {
				text := "哈哈谢谢"
				if (g+i)%2 == 1 {
					text = "烦死了讨厌"
				}
				p.(sdk.Observer).Observe(context.Background(), sdk.Event{
					ID:           sdk.EventID(fmt.Sprintf("c-%d-%d", g, i)),
					Kind:         "message.created",
					Conversation: conv,
					Parts:        []sdk.Part{{Type: sdk.PartText, Text: text}},
				})
				state, err := p.(sdk.EmotionProvider).Emotion(context.Background(), conv.ID)
				if err != nil || state.Valence < -1 || state.Valence > 1 || state.Arousal < 0 || state.Arousal > 1 || state.Dominance < -1 || state.Dominance > 1 {
					failures.Add(1)
				}
				if _, err := p.(sdk.ContextProvider).Provide(context.Background(), &sdk.Turn{Event: sdk.Event{Conversation: conv}}); err != nil {
					failures.Add(1)
				}
				if _, err := p.(sdk.ToolSelector).SelectTools(context.Background(), &sdk.Turn{Event: sdk.Event{Conversation: conv}}, []sdk.ToolSpec{{Name: "social", Tags: []string{"social"}}, {Name: "quiet", Tags: []string{"quiet"}}}); err != nil {
					failures.Add(1)
				}
			}
		}()
	}
	wg.Wait()
	if failures.Load() != 0 {
		t.Fatalf("concurrent operations returned %d invalid results", failures.Load())
	}
	fs.mu.Lock()
	loads, saves := fs.loads, fs.saves
	last := fs.lastSaved
	fs.mu.Unlock()
	if loads == 0 || saves == 0 {
		t.Fatalf("concurrent persistence not exercised: loads=%d saves=%d", loads, saves)
	}
	if last.Valence < -1 || last.Valence > 1 || last.Arousal < 0 || last.Arousal > 1 {
		t.Fatalf("persisted final state out of bounds: %+v", last)
	}
}

type countingPolicy struct{ calls atomic.Int64 }

func (p *countingPolicy) Check(context.Context, *sdk.Turn) error {
	p.calls.Add(1)
	return nil
}

type countingOutputPolicy struct{ calls atomic.Int64 }

func (p *countingOutputPolicy) CheckOutput(context.Context, *sdk.Turn, string) error {
	p.calls.Add(1)
	return nil
}

func TestEmotionKernelTraceRankingAndGovernanceBoundaries(t *testing.T) {
	clock := testkit.NewFakeClock(time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC))
	p := newEmotionForTest(emotion.DefaultConfig(), emotion.Options{Clock: clock})
	conv := sdk.Conversation{ID: "qq:private:kernel", Kind: "private"}
	observeAppraisal(t, p, conv.ID, "兴奋", 0.9, 0.9, 0.4)

	var adminRuns atomic.Int64
	llm := &testkit.FakeLLM{
		Reply:     "done",
		ToolCalls: []sdk.LLMToolCall{{ID: "call-admin", Name: "admin_debug", Arguments: "{}"}},
	}
	policy := &countingPolicy{}
	outputPolicy := &countingOutputPolicy{}
	engine := kernel.NewTurnEngine(kernel.TurnOptions{
		Clock:            clock,
		LLM:              llm,
		ToolSelector:     p.(sdk.ToolSelector),
		EmotionProvider:  p.(sdk.EmotionProvider),
		Providers:        []sdk.ContextProvider{p.(sdk.ContextProvider)},
		Hooks:            []sdk.TurnHook{p.(sdk.TurnHook)},
		Policies:         []sdk.Policy{policy},
		OutputPolicies:   []sdk.OutputPolicy{outputPolicy},
		MaxSelectedTools: 3,
	})
	tools := []sdk.Tool{
		{Name: "admin_debug", AdminOnly: true, Tags: []string{"critical"}, Schema: json.RawMessage(`{}`), Execute: func(context.Context, sdk.ToolCall) (sdk.ToolResult, error) {
			adminRuns.Add(1)
			return sdk.Text("secret"), nil
		}},
		{Name: "playful_tool", Tags: []string{"playful"}, Schema: json.RawMessage(`{}`), Execute: func(context.Context, sdk.ToolCall) (sdk.ToolResult, error) { return sdk.Text("ok"), nil }},
		{Name: "social_tool", Tags: []string{"social"}, Schema: json.RawMessage(`{}`), Execute: func(context.Context, sdk.ToolCall) (sdk.ToolResult, error) { return sdk.Text("ok"), nil }},
		{Name: "analytical_tool", Tags: []string{"analytical"}, Schema: json.RawMessage(`{}`), Execute: func(context.Context, sdk.ToolCall) (sdk.ToolResult, error) { return sdk.Text("ok"), nil }},
		{Name: "neutral_tool", Schema: json.RawMessage(`{}`), Execute: func(context.Context, sdk.ToolCall) (sdk.ToolResult, error) { return sdk.Text("ok"), nil }},
	}
	for _, tool := range tools {
		if err := engine.RegisterTool(tool); err != nil {
			t.Fatalf("RegisterTool %s: %v", tool.Name, err)
		}
	}
	res, err := engine.Run(context.Background(), sdk.Event{
		ID:           "kernel-emotion",
		Kind:         "message.created",
		Conversation: conv,
		Actor:        sdk.Actor{ID: "user", IsAdmin: false},
		Parts:        []sdk.Part{{Type: sdk.PartText, Text: "hello"}},
	})
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	sel := res.Trace.ToolSelection
	if sel == nil {
		t.Fatal("missing tool selection trace")
	}
	if got := strings.Join(sel.Kept, ","); got != "admin_debug,playful_tool,social_tool" {
		t.Fatalf("selected tools = %s", got)
	}
	if got := strings.Join(sel.Dropped, ","); got != "analytical_tool,neutral_tool" {
		t.Fatalf("dropped tools = %s", got)
	}
	if sel.Reasons["admin_debug"] != "critical" || sel.Reasons["playful_tool"] != "selector" || sel.Reasons["analytical_tool"] != "cap" {
		t.Fatalf("execution reasons = %+v", sel.Reasons)
	}
	if !strings.Contains(sel.RankingReasons["admin_debug"], "critical") || !strings.Contains(sel.RankingReasons["playful_tool"], "emotion:playful") || sel.RankingReasons["neutral_tool"] != "neutral" {
		t.Fatalf("ranking reasons = %+v", sel.RankingReasons)
	}
	if adminRuns.Load() != 0 {
		t.Fatalf("emotion ranking bypassed admin permission: runs=%d", adminRuns.Load())
	}
	if len(res.Trace.Tools) != 1 || res.Trace.Tools[0].OK {
		t.Fatalf("admin tool should be denied and traced: %+v", res.Trace.Tools)
	}
	if policy.calls.Load() != 1 || outputPolicy.calls.Load() != 1 {
		t.Fatalf("governance stages bypassed: policy=%d output=%d", policy.calls.Load(), outputPolicy.calls.Load())
	}
	if res.Trace.EmotionBefore == nil || res.Trace.EmotionAfter == nil {
		t.Fatalf("emotion snapshots missing from trace: before=%+v after=%+v", res.Trace.EmotionBefore, res.Trace.EmotionAfter)
	}
	if res.Trace.EmotionAfter.Valence >= res.Trace.EmotionBefore.Valence {
		t.Fatalf("failed tool should reduce valence: before=%+v after=%+v", res.Trace.EmotionBefore, res.Trace.EmotionAfter)
	}
}

func toolNames(specs []sdk.ToolSpec) []string {
	out := make([]string, len(specs))
	for i, spec := range specs {
		out[i] = spec.Name
	}
	return out
}

type delayedEmotionRunner struct {
	mu       sync.Mutex
	callback func(context.Context) error
	jobCtx   context.Context
}

func (r *delayedEmotionRunner) Go(ctx context.Context, _ sdk.Job, fn func(context.Context) error) func() {
	r.mu.Lock()
	r.callback = fn
	r.jobCtx = ctx
	r.mu.Unlock()
	return func() {}
}

func (r *delayedEmotionRunner) runDelayed() error {
	r.mu.Lock()
	fn, ctx := r.callback, r.jobCtx
	r.mu.Unlock()
	if fn == nil {
		return nil
	}
	return fn(ctx)
}

type countingEmotionLLM struct {
	calls atomic.Int64
}

func (l *countingEmotionLLM) Chat(context.Context, []sdk.Message) (string, error) {
	l.calls.Add(1)
	return `{"valence":0.5,"arousal":0.5,"dominance":0.1,"label":"测试"}`, nil
}

func (l *countingEmotionLLM) Complete(context.Context, []sdk.Message, []sdk.ToolDefinition) (sdk.Response, error) {
	return sdk.Response{}, nil
}

func TestEmotionStopSafeWhenRunnerDispatchesLate(t *testing.T) {
	runner := &delayedEmotionRunner{}
	llm := &countingEmotionLLM{}
	emitter := &countingEmotionEmitter{}
	store := &fakeEmotionStore{}
	p := newEmotionForTest(emotion.DefaultConfig(), emotion.Options{
		LLM: llm, Runner: runner, Emitter: emitter, Store: store,
		Clock: testkit.NewFakeClock(time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)),
	})
	conv := sdk.Conversation{ID: "qq:group:delayed-stop"}
	p.(sdk.Observer).Observe(context.Background(), sdk.Event{
		ID:           "delayed-slow",
		Kind:         "message.created",
		Conversation: conv,
		Parts:        []sdk.Part{{Type: sdk.PartText, Text: "普通消息"}},
	})
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	if err := p.(sdk.Stopper).Stop(ctx); err != nil {
		t.Fatalf("Stop: %v", err)
	}
	// A runner may dispatch its closure only after Stop returned. The callback must
	// observe the closed gate and perform no LLM, store, or emitter work.
	if err := runner.runDelayed(); err != nil {
		t.Fatalf("late callback: %v", err)
	}
	if llm.calls.Load() != 0 || emitter.count() != 0 {
		t.Fatalf("late callback did work: llm=%d emitter=%d", llm.calls.Load(), emitter.count())
	}
	store.mu.Lock()
	saves := store.saves
	store.mu.Unlock()
	if saves != 0 {
		t.Fatalf("late callback persisted after Stop: saves=%d", saves)
	}
}

func TestEmotionRejectsNonFiniteInputsWithoutInflatingState(t *testing.T) {
	p := newEmotionForTest(emotion.DefaultConfig(), emotion.Options{Clock: testkit.NewFakeClock(time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC))})
	p.(sdk.Observer).Observe(context.Background(), sdk.Event{
		ID:           "nonfinite-appraisal",
		Kind:         "emotion.appraised",
		Conversation: sdk.Conversation{ID: "qq:group:nonfinite"},
		Meta: map[string]string{
			"valence": "NaN", "arousal": "NaN", "dominance": "NaN", "label": "异常",
		},
	})
	state, _ := p.(sdk.EmotionProvider).Emotion(context.Background(), "qq:group:nonfinite")
	if math.IsNaN(state.Valence) || math.IsNaN(state.Arousal) || math.IsNaN(state.Dominance) || math.IsNaN(state.Intensity) {
		t.Fatalf("non-finite input leaked into state: %+v", state)
	}
	if state.Valence != 0 || state.Arousal != 0 || state.Dominance != 0 || state.Intensity != 0 {
		t.Fatalf("non-finite input must map to neutral PAD: %+v", state)
	}
	turn := &sdk.Turn{Emotion: &sdk.EmotionState{Valence: math.NaN(), Arousal: math.NaN(), Dominance: math.NaN(), Intensity: math.NaN()}}
	reasons := p.(sdk.ToolSelectionReasoner).ToolSelectionReasons(context.Background(), turn, []sdk.ToolSpec{{Name: "plain"}})
	if reasons["plain"] != "neutral" {
		t.Fatalf("non-finite emotion changed neutral ranking: %+v", reasons)
	}
}
