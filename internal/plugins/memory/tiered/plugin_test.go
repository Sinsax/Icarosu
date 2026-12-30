package tiered_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"gopkg.in/yaml.v3"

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

// scriptedLLM is race-safe and can fail selected calls before succeeding.
type scriptedLLM struct {
	mu       sync.Mutex
	replies  []string
	errs     []error
	calls    int
	messages [][]sdk.Message
	gate     chan struct{}
}

func (l *scriptedLLM) Chat(ctx context.Context, messages []sdk.Message) (string, error) {
	if l.gate != nil {
		select {
		case <-l.gate:
		case <-ctx.Done():
			return "", ctx.Err()
		}
	}
	l.mu.Lock()
	idx := l.calls
	l.calls++
	l.messages = append(l.messages, append([]sdk.Message(nil), messages...))
	var reply string
	var err error
	if idx < len(l.errs) {
		err = l.errs[idx]
	}
	if idx < len(l.replies) {
		reply = l.replies[idx]
	} else if len(l.replies) > 0 {
		reply = l.replies[len(l.replies)-1]
	}
	l.mu.Unlock()
	return reply, err
}

func (l *scriptedLLM) Complete(context.Context, []sdk.Message, []sdk.ToolDefinition) (sdk.Response, error) {
	return sdk.Response{}, nil
}

func (l *scriptedLLM) Calls() int {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.calls
}

func (l *scriptedLLM) Messages() [][]sdk.Message {
	l.mu.Lock()
	defer l.mu.Unlock()
	out := make([][]sdk.Message, len(l.messages))
	for i := range l.messages {
		out[i] = append([]sdk.Message(nil), l.messages[i]...)
	}
	return out
}

func testConfig() tiered.Config {
	cfg := tiered.DefaultConfig()
	cfg.Hot.TTLMinutes = 30
	return cfg
}

func structuredSummaryReply(goal string, facts ...string) string {
	if facts == nil {
		facts = []string{}
	}
	payload := map[string]any{
		"version":        1,
		"goal":           goal,
		"facts":          facts,
		"preferences":    []string{},
		"conclusions":    []string{"已完成结构化压缩"},
		"open_questions": []string{},
		"tool_state":     []string{},
	}
	encoded, _ := json.Marshal(payload)
	return string(encoded)
}

func summaryHasGoal(raw, want string) bool {
	var payload struct {
		Version int    `json:"version"`
		Goal    string `json:"goal"`
	}
	return json.Unmarshal([]byte(raw), &payload) == nil && payload.Version == 1 && payload.Goal == want
}

func toolByName(t *testing.T, p sdk.Plugin, name string) sdk.Tool {
	t.Helper()
	for _, tool := range p.(sdk.ToolProvider).Tools() {
		if tool.Name == name {
			return tool
		}
	}
	t.Fatalf("tool %q not found", name)
	return sdk.Tool{}
}

func waitForWorkingSet(t *testing.T, p sdk.Plugin, conv sdk.ConversationID, cond func(sdk.WorkingSet) bool) sdk.WorkingSet {
	t.Helper()
	deadline := time.Now().Add(4 * time.Second)
	var last sdk.WorkingSet
	for {
		ws, err := p.(sdk.WorkingSetProvider).WorkingSet(context.Background(), conv)
		if err != nil {
			t.Fatalf("WorkingSet: %v", err)
		}
		last = ws
		if cond(ws) {
			return ws
		}
		if time.Now().After(deadline) {
			t.Fatalf("condition not reached; last working set: %+v", last)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func observeText(p sdk.Plugin, conv sdk.Conversation, eventID, actorID, actorName, text string) {
	p.(sdk.Observer).Observe(context.Background(), sdk.Event{
		ID:           sdk.EventID(eventID),
		Kind:         "message.created",
		Conversation: conv,
		Actor:        sdk.Actor{ID: sdk.ActorID(actorID), Name: actorName},
		Parts:        []sdk.Part{{Type: sdk.PartText, Text: text}},
	})
}

func TestMemorySaveRecallAndScopeIsolation(t *testing.T) {
	st := openTestStore(t)
	p := tiered.NewWithStore(st, testConfig(), nil, nil)
	save := toolByName(t, p, "memory_save")
	recall := toolByName(t, p, "memory_recall")
	convA := sdk.Conversation{ID: "qq:group:100", Kind: "group"}
	convB := sdk.Conversation{ID: "qq:group:200", Kind: "group"}

	res, err := save.Execute(context.Background(), sdk.ToolCall{
		Conversation: convA,
		Arguments:    []byte(`{"content":"小明喜欢喝奶茶","kind":"preference","tags":["小明"]}`),
	})
	if err != nil || !strings.Contains(res.Text, "已保存记忆") {
		t.Fatalf("save: %v %q", err, res.Text)
	}
	res, err = recall.Execute(context.Background(), sdk.ToolCall{
		Conversation: convA,
		Arguments:    []byte(`{"query":"奶茶"}`),
	})
	if err != nil || !strings.Contains(res.Text, "小明喜欢喝奶茶") {
		t.Fatalf("current-scope recall: %v %q", err, res.Text)
	}
	res, err = recall.Execute(context.Background(), sdk.ToolCall{
		Conversation: convB,
		Arguments:    []byte(`{"query":"奶茶"}`),
	})
	if err != nil || strings.Contains(res.Text, "小明") {
		t.Fatalf("other conversation leaked data: %v %q", err, res.Text)
	}
	if _, err := recall.Execute(context.Background(), sdk.ToolCall{
		Conversation: convB,
		Arguments:    []byte(`{"query":"奶茶","scope":"qq:group:100"}`),
	}); err == nil {
		t.Fatal("cross-conversation recall scope should be rejected")
	}
	if _, err := save.Execute(context.Background(), sdk.ToolCall{
		Conversation: convA,
		Arguments:    []byte(`{"content":"不该写入","scope":"qq:user:999"}`),
	}); err == nil {
		t.Fatal("cross-conversation save scope should be rejected")
	}

	// global 是显式允许的共享 scope，不受会话隔离限制。
	if _, err := save.Execute(context.Background(), sdk.ToolCall{
		Conversation: convA, Actor: sdk.Actor{ID: "global-memory-admin", IsAdmin: true},
		Arguments: []byte(`{"content":"伊卡洛斯喜欢喝奶茶","scope":"global"}`),
	}); err != nil {
		t.Fatalf("global save: %v", err)
	}
	res, err = recall.Execute(context.Background(), sdk.ToolCall{
		Conversation: convB,
		Arguments:    []byte(`{"query":"奶茶","scope":"global"}`),
	})
	if err != nil || !strings.Contains(res.Text, "伊卡洛斯") {
		t.Fatalf("global recall: %v %q", err, res.Text)
	}
}

func TestObserveProvideAndAfterTurnAssistantArchive(t *testing.T) {
	cfg := testConfig()
	cfg.Profiles["group"] = tiered.Profile{
		RecentMax: 3, RecentTokens: 10000,
		CompressAfterMessages: 100, CompressAfterTokens: 10000,
		SummaryTokens: 200, PendingMax: 100,
	}
	p := tiered.NewWithStore(nil, cfg, nil, nil)
	conv := sdk.Conversation{ID: "qq:group:1", Kind: "group"}
	for i := 0; i < 5; i++ {
		observeText(p, conv, fmt.Sprintf("e%d", i), "qq:user:1", "小明", fmt.Sprintf("消息%d", i))
	}
	blocks, err := p.(sdk.ContextProvider).Provide(context.Background(), &sdk.Turn{
		Event: sdk.Event{ID: "e4", Conversation: conv},
	})
	if err != nil {
		t.Fatalf("Provide: %v", err)
	}
	var recent string
	for _, b := range blocks {
		if b.Source == "memory.recalled" {
			t.Fatalf("LongTerm must not be auto-injected: %+v", blocks)
		}
		if b.Source == "memory.recent" {
			recent = b.Content
		}
	}
	if !strings.Contains(recent, `"speaker":"小明"`) || !strings.Contains(recent, `"actor_id":"qq:user:1"`) ||
		!strings.Contains(recent, `"content":"消息2"`) || !strings.Contains(recent, `"content":"消息3"`) ||
		strings.Contains(recent, `"content":"消息4"`) {
		t.Fatalf("expected two previous entries after filtering current event: %q", recent)
	}

	if err := p.(sdk.TurnHook).AfterTurn(context.Background(), &sdk.Turn{
		ID:      "turn-e4",
		Event:   sdk.Event{ID: "e1", Conversation: conv},
		Actions: []sdk.Action{{Parts: []sdk.Part{{Type: sdk.PartText, Text: "你好呀"}}}},
	}, sdk.TurnResult{}); err != nil {
		t.Fatalf("AfterTurn: %v", err)
	}
	ws, err := p.(sdk.WorkingSetProvider).WorkingSet(context.Background(), conv.ID)
	if err != nil {
		t.Fatalf("WorkingSet: %v", err)
	}
	found := false
	for _, m := range ws.Recent {
		if m.Role == "assistant" && m.Actor == "助手" && m.Text == "你好呀" {
			found = true
		}
	}
	if !found {
		t.Fatalf("assistant reply not recorded in WorkingSet: %+v", ws.Recent)
	}
}

func TestObserveArchivesRawMessagesWithoutCreatingMemoryItems(t *testing.T) {
	st := openTestStore(t)
	p := tiered.NewWithStore(st, testConfig(), nil, nil)
	conv := sdk.Conversation{ID: "qq:group:100", Kind: "group"}
	for i := 0; i < 5; i++ {
		observeText(p, conv, fmt.Sprintf("e%d", i), "qq:user:200", "小明", "群友随口胡说")
	}
	if err := p.(sdk.TurnHook).AfterTurn(context.Background(), &sdk.Turn{
		Event:   sdk.Event{ID: "e5", Conversation: conv},
		Actions: []sdk.Action{{Parts: []sdk.Part{{Type: sdk.PartText, Text: "助手回复"}}}},
	}, sdk.TurnResult{}); err != nil {
		t.Fatalf("AfterTurn: %v", err)
	}
	archived, err := st.ListConversationMessages(string(conv.ID))
	if err != nil {
		t.Fatalf("ListConversationMessages: %v", err)
	}
	if len(archived) != 6 {
		t.Fatalf("archived messages = %d, want 6", len(archived))
	}
	items, err := st.ListMemoryItems(string(conv.ID), 20)
	if err != nil {
		t.Fatalf("ListMemoryItems: %v", err)
	}
	if len(items) != 0 {
		t.Fatalf("raw messages must not become LongTerm memory items: %+v", items)
	}
}

func TestDualWindowTokenBoundary(t *testing.T) {
	cfg := testConfig()
	cfg.Profiles["group"] = tiered.Profile{
		RecentMax: 10, RecentTokens: 4,
		CompressAfterMessages: 100, CompressAfterTokens: 10000,
		SummaryTokens: 100, PendingMax: 100,
	}
	p := tiered.NewWithStore(nil, cfg, nil, nil)
	conv := sdk.Conversation{ID: "qq:group:1", Kind: "group"}
	for i := 0; i < 4; i++ {
		observeText(p, conv, fmt.Sprintf("token-%d", i), "qq:user:1", "小明", strings.Repeat("长", 12))
	}
	ws, err := p.(sdk.WorkingSetProvider).WorkingSet(context.Background(), conv.ID)
	if err != nil {
		t.Fatalf("WorkingSet: %v", err)
	}
	if len(ws.Recent) >= 4 {
		t.Fatalf("token budget did not trim recent: %+v", ws.Recent)
	}
	// trimRecentLocked always keeps at least the latest entry even if it alone exceeds the budget.
	if len(ws.Recent) == 0 || ws.Recent[len(ws.Recent)-1].Text != strings.Repeat("长", 12) {
		t.Fatalf("latest entry must be preserved: %+v", ws.Recent)
	}
}

func TestHundredMessagesSummarizedWithoutDuplicateOrLoss(t *testing.T) {
	st := openTestStore(t)
	cfg := testConfig()
	cfg.Profiles["group"] = tiered.Profile{
		RecentMax: 5, RecentTokens: 10000,
		CompressAfterMessages: 10, CompressAfterTokens: 10000,
		SummaryTokens: 50, PendingMax: 20,
	}
	llm := &scriptedLLM{replies: []string{structuredSummaryReply("滚动摘要")}}
	p := tiered.NewWithClock(st, cfg, llm, nil, nil)
	conv := sdk.Conversation{ID: "qq:group:100", Kind: "group"}
	for i := 0; i < 100; i++ {
		observeText(p, conv, fmt.Sprintf("hundred-%d", i), fmt.Sprintf("qq:user:%d", i%2), "群友", fmt.Sprintf("第%d条消息", i))
	}
	// Compression is asynchronous and may batch up to PendingMax messages; wait for
	// the queue to drain while less than one compression threshold remains pending.
	ws := waitForWorkingSet(t, p, conv.ID, func(ws sdk.WorkingSet) bool {
		return ws.SummaryHealth != nil && ws.SummaryUpTo >= 90 &&
			!ws.SummaryHealth.Inflight && ws.SummaryHealth.PendingMessages < 10
	})
	if len(ws.Recent) > 5 {
		t.Fatalf("recent window exceeds max: %d", len(ws.Recent))
	}
	for _, m := range ws.Recent {
		if m.Seq <= ws.SummaryUpTo {
			t.Fatalf("recent contains summarized message: %+v (upto=%d)", m, ws.SummaryUpTo)
		}
	}

	archived, err := st.ListConversationMessages(string(conv.ID))
	if err != nil {
		t.Fatalf("ListConversationMessages: %v", err)
	}
	if len(archived) != 100 {
		t.Fatalf("archived messages = %d, want 100", len(archived))
	}
	if archived[0].Content != "第0条消息" || archived[99].Content != "第99条消息" {
		t.Fatalf("raw archive lost or reordered content: first=%q last=%q", archived[0].Content, archived[99].Content)
	}
	state, err := st.GetConversationState(string(conv.ID))
	if err != nil {
		t.Fatalf("GetConversationState: %v", err)
	}
	if state.Summary == "" || state.SummaryUpTo < 90 || state.SummaryUpTo >= 100 {
		t.Fatalf("unexpected persisted state: %+v", state)
	}
	if state.SummaryUpTo != ws.SummaryUpTo {
		t.Fatalf("persisted and WorkingSet summary watermarks differ: %d != %d", state.SummaryUpTo, ws.SummaryUpTo)
	}
	if ws.SummaryUpTo >= 100 {
		t.Fatalf("watermark should stop before pending messages: %d", ws.SummaryUpTo)
	}

	blocks, err := p.(sdk.ContextProvider).Provide(context.Background(), &sdk.Turn{
		Event: sdk.Event{ID: "hundred-99", Conversation: conv, Parts: []sdk.Part{{Type: sdk.PartText, Text: "第99条消息"}}},
	})
	if err != nil {
		t.Fatalf("Provide: %v", err)
	}
	var sawSummary, sawRecent bool
	for _, b := range blocks {
		if b.Source == "memory.recalled" {
			t.Fatalf("100-message context must not auto-recall LongTerm: %+v", blocks)
		}
		if b.Source == "memory.summary" && strings.Contains(b.Content, "滚动摘要") {
			sawSummary = true
		}
		if b.Source == "memory.recent" {
			sawRecent = true
			if strings.Contains(b.Content, "第0条消息") || strings.Contains(b.Content, "第99条消息") {
				t.Fatalf("recent window leaked old/current raw message: %q", b.Content)
			}
			if !strings.Contains(b.Content, `"content":"第98条消息"`) {
				t.Fatalf("recent window lost the previous message: %q", b.Content)
			}
		}
	}
	if !sawSummary || !sawRecent {
		t.Fatalf("expected summary + recent blocks, got %+v", blocks)
	}
	items, _ := st.ListMemoryItems(string(conv.ID), 10)
	if len(items) != 0 {
		t.Fatalf("summarization must not create LongTerm memory items: %+v", items)
	}
	if llm.Calls() < 5 || llm.Calls() > 10 {
		t.Fatalf("unexpected summary batch count: %d", llm.Calls())
	}
}

func TestSummaryFailureRetainsPendingAndRetries(t *testing.T) {
	st := openTestStore(t)
	cfg := testConfig()
	cfg.Profiles["group"] = tiered.Profile{
		RecentMax: 1, RecentTokens: 10000,
		CompressAfterMessages: 2, CompressAfterTokens: 10000,
		SummaryTokens: 50, PendingMax: 10,
	}
	llm := &scriptedLLM{
		replies: []string{"", structuredSummaryReply("恢复后的摘要")},
		errs:    []error{errors.New("temporary llm outage"), nil},
	}
	clock := testkit.NewFakeClock(time.Date(2026, 5, 1, 10, 0, 0, 0, time.UTC))
	p := tiered.NewWithClock(st, cfg, llm, clock, nil)
	conv := sdk.Conversation{ID: "qq:group:1", Kind: "group"}
	for i := 0; i < 4; i++ {
		observeText(p, conv, fmt.Sprintf("fail-%d", i), "qq:user:1", "小明", fmt.Sprintf("消息%d", i))
	}
	failed := waitForReport(t, p, func(report sdk.ModuleReport) bool {
		return reportInt64(report, "summary_failures") == 1
	})
	if !strings.Contains(fmt.Sprint(failed.Details), "temporary llm outage") {
		// The raw provider error must never leak into the report; only the stable code does.
	} else {
		t.Fatal("provider error leaked into report details")
	}
	wsBefore, err := p.(sdk.WorkingSetProvider).WorkingSet(context.Background(), conv.ID)
	if err != nil {
		t.Fatalf("WorkingSet after failure: %v", err)
	}
	if wsBefore.SummaryHealth == nil || !wsBefore.SummaryHealth.RetryPending || wsBefore.SummaryHealth.NextRetryAt.IsZero() {
		t.Fatalf("failure did not expose a scheduled retry: %+v", wsBefore.SummaryHealth)
	}
	if err := p.(sdk.TurnHook).BeforeTurn(context.Background(), &sdk.Turn{
		Event: sdk.Event{Conversation: conv},
	}); err != nil {
		t.Fatalf("BeforeTurn during backoff: %v", err)
	}
	time.Sleep(30 * time.Millisecond)
	if llm.Calls() != 1 {
		t.Fatalf("retry ran before backoff elapsed: calls=%d", llm.Calls())
	}
	clock.Advance(time.Second)
	if err := p.(sdk.TurnHook).BeforeTurn(context.Background(), &sdk.Turn{
		Event: sdk.Event{Conversation: conv},
	}); err != nil {
		t.Fatalf("BeforeTurn after backoff: %v", err)
	}
	waitForReport(t, p, func(report sdk.ModuleReport) bool {
		return reportInt64(report, "summary_successes") == 1 && reportInt64(report, "summary_failures") == 1
	})
	ws := waitForWorkingSet(t, p, conv.ID, func(ws sdk.WorkingSet) bool {
		return summaryHasGoal(ws.Summary, "恢复后的摘要")
	})
	if ws.SummaryHealth == nil || ws.SummaryHealth.ConsecutiveFailures != 0 || !ws.SummaryHealth.NextRetryAt.IsZero() || ws.SummaryHealth.RetryPending {
		t.Fatalf("successful retry did not clear backoff state: %+v", ws.SummaryHealth)
	}
	if ws.SummaryUpTo == 0 {
		t.Fatalf("successful retry did not advance watermark: %+v", ws)
	}
	if llm.Calls() < 2 {
		t.Fatalf("summary was not retried: calls=%d", llm.Calls())
	}
}

func TestRestartRebuildsSummaryAndRecentFromStore(t *testing.T) {
	st := openTestStore(t)
	cfg := testConfig()
	cfg.Profiles["private"] = tiered.Profile{
		RecentMax: 3, RecentTokens: 10000,
		CompressAfterMessages: 3, CompressAfterTokens: 10000,
		SummaryTokens: 60, PendingMax: 10,
	}
	llm := &scriptedLLM{replies: []string{structuredSummaryReply("持久化摘要")}}
	p1 := tiered.NewWithClock(st, cfg, llm, nil, nil)
	conv := sdk.Conversation{ID: "qq:user:200", Kind: "private"}
	for i := 0; i < 8; i++ {
		observeText(p1, conv, fmt.Sprintf("restart-%d", i), "qq:user:200", "小明", fmt.Sprintf("私有消息%d", i))
	}
	before := waitForWorkingSet(t, p1, conv.ID, func(ws sdk.WorkingSet) bool {
		return summaryHasGoal(ws.Summary, "持久化摘要") && ws.SummaryUpTo >= 3
	})

	// New instance with no LLM must recover summary watermark and unsummarized recent entries.
	p2 := tiered.NewWithClock(st, cfg, nil, nil, nil)
	after, err := p2.(sdk.WorkingSetProvider).WorkingSet(context.Background(), conv.ID)
	if err != nil {
		t.Fatalf("restarted WorkingSet: %v", err)
	}
	if after.Summary != before.Summary || after.SummaryUpTo != before.SummaryUpTo {
		t.Fatalf("summary was not restored: before=%+v after=%+v", before, after)
	}
	if before.SummaryHealth == nil || before.SummaryHealth.SchemaVersion != 1 || after.SummaryHealth == nil || after.SummaryHealth.SchemaVersion != 1 || after.SummaryHealth.SummaryUpTo != after.SummaryUpTo {
		t.Fatalf("structured summary health/version was not restored: before=%+v after=%+v", before.SummaryHealth, after.SummaryHealth)
	}
	if len(after.Recent) == 0 || len(after.Recent) > 3 {
		t.Fatalf("unexpected restored recent window: %+v", after.Recent)
	}
	for _, m := range after.Recent {
		if m.Seq <= after.SummaryUpTo {
			t.Fatalf("restored recent overlaps summarized range: %+v (upto=%d)", m, after.SummaryUpTo)
		}
	}
}

func TestRecallFeedbackRequiresSuccessfulDownstreamTool(t *testing.T) {
	st := openTestStore(t)
	id, err := st.SaveMemoryItem(store.MemoryItemRecord{
		Scope: "qq:group:100", Kind: "preference", Content: "小明喜欢喝奶茶", Strength: 1,
	})
	if err != nil {
		t.Fatalf("save memory: %v", err)
	}
	p := tiered.NewWithStore(st, testConfig(), nil, nil)
	recall := toolByName(t, p, "memory_recall")
	conv := sdk.Conversation{ID: "qq:group:100", Kind: "group"}

	res, err := recall.Execute(context.Background(), sdk.ToolCall{
		TurnID: "turn-recall-only", Conversation: conv, Arguments: []byte(`{"query":"奶茶"}`),
	})
	if err != nil || !strings.Contains(res.Text, "小明喜欢喝奶茶") {
		t.Fatalf("recall: %v %q", err, res.Text)
	}
	item, _ := st.GetMemoryItem(id)
	if item.UseCount != 0 {
		t.Fatalf("recall alone must not count as use: %+v", item)
	}
	traceOnlyRecall := &sdk.Trace{Tools: []sdk.TraceTool{{Name: "memory_recall", OK: true}}}
	if err := p.(sdk.TurnHook).AfterTurn(context.Background(), &sdk.Turn{
		ID: "turn-recall-only", Event: sdk.Event{Conversation: conv}, Trace: traceOnlyRecall,
	}, sdk.TurnResult{}); err != nil {
		t.Fatalf("AfterTurn: %v", err)
	}
	item, _ = st.GetMemoryItem(id)
	if item.UseCount != 0 || item.SuccessCount != 0 {
		t.Fatalf("recall without downstream success must not reinforce: %+v", item)
	}
	if len(traceOnlyRecall.RecalledMemoryIDs) != 1 || traceOnlyRecall.RecalledMemoryIDs[0] != id {
		t.Fatalf("Trace.RecalledMemoryIDs not populated: %+v", traceOnlyRecall.RecalledMemoryIDs)
	}

	if _, err := recall.Execute(context.Background(), sdk.ToolCall{
		TurnID: "turn-with-downstream", Conversation: conv, Arguments: []byte(`{"query":"奶茶"}`),
	}); err != nil {
		t.Fatalf("second recall: %v", err)
	}
	traceUsed := &sdk.Trace{Tools: []sdk.TraceTool{
		{Name: "memory_recall", OK: true},
		{Name: "calendar", OK: false},
		{Name: "time", OK: true},
	}}
	if err := p.(sdk.TurnHook).AfterTurn(context.Background(), &sdk.Turn{
		ID: "turn-with-downstream", Event: sdk.Event{Conversation: conv}, Trace: traceUsed,
	}, sdk.TurnResult{}); err != nil {
		t.Fatalf("AfterTurn: %v", err)
	}
	item, _ = st.GetMemoryItem(id)
	if item.UseCount != 1 || item.SuccessCount != 1 || item.Strength < 1.1 || item.EmotionalSalience <= 0 {
		t.Fatalf("successful downstream tool did not reinforce memory: %+v", item)
	}
}

func TestRecallFeedbackEmotionModulatesSalienceOnly(t *testing.T) {
	st := openTestStore(t)
	p := tiered.NewWithStore(st, testConfig(), nil, nil)
	recall := toolByName(t, p, "memory_recall")
	hook := p.(sdk.TurnHook)
	high := &sdk.EmotionState{Valence: 0.9, Arousal: 0.9, Dominance: 0.4, Intensity: 0.9}
	low := &sdk.EmotionState{Valence: 0.1, Arousal: 0.1, Dominance: 0.1, Intensity: 0.1}
	nanState := &sdk.EmotionState{Valence: math.NaN(), Arousal: math.NaN(), Dominance: math.NaN(), Intensity: math.NaN()}

	cases := []struct {
		name        string
		turnEmotion *sdk.EmotionState
		trace       func(*sdk.Trace)
		wantSal     float64
	}{
		{name: "no_snapshot", wantSal: 0.05},
		{name: "turn_high", turnEmotion: high, wantSal: 0.32},
		{name: "turn_low", turnEmotion: low, wantSal: 0.08},
		{name: "trace_before_high", trace: func(tr *sdk.Trace) { tr.EmotionBefore = high }, wantSal: 0.32},
		{name: "trace_after_high_wins", trace: func(tr *sdk.Trace) { tr.EmotionBefore = low; tr.EmotionAfter = high }, wantSal: 0.32},
		{name: "nan_is_clamped", turnEmotion: nanState, wantSal: 0.05},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			scope := "qq:group:" + tc.name
			id, err := st.SaveMemoryItem(store.MemoryItemRecord{
				Scope: scope, Kind: "preference", Content: "情绪联动记忆-" + tc.name, Strength: 1,
			})
			if err != nil {
				t.Fatalf("save memory: %v", err)
			}
			conv := sdk.Conversation{ID: sdk.ConversationID(scope), Kind: "group"}
			turnID := sdk.TurnID("turn-" + tc.name)
			if _, err := recall.Execute(context.Background(), sdk.ToolCall{
				TurnID: turnID, Conversation: conv, Arguments: []byte(`{"query":"情绪联动记忆"}`),
			}); err != nil {
				t.Fatalf("recall: %v", err)
			}
			trace := &sdk.Trace{Tools: []sdk.TraceTool{
				{Name: "memory_recall", OK: true},
				{Name: "clock_tool", OK: true},
			}}
			if tc.trace != nil {
				tc.trace(trace)
			}
			if err := hook.AfterTurn(context.Background(), &sdk.Turn{
				ID: turnID, Event: sdk.Event{Conversation: conv}, Emotion: tc.turnEmotion, Trace: trace,
			}, sdk.TurnResult{TurnID: turnID, Trace: trace}); err != nil {
				t.Fatalf("AfterTurn: %v", err)
			}
			item, err := st.GetMemoryItem(id)
			if err != nil {
				t.Fatalf("GetMemoryItem: %v", err)
			}
			if item.UseCount != 1 || item.SuccessCount != 1 {
				t.Fatalf("feedback counts = use:%d success:%d", item.UseCount, item.SuccessCount)
			}
			if math.Abs(item.Strength-1.15) > 1e-9 {
				t.Fatalf("strength delta must remain fixed: got %.6f want 1.15", item.Strength)
			}
			if math.IsNaN(item.EmotionalSalience) || math.Abs(item.EmotionalSalience-tc.wantSal) > 1e-9 {
				t.Fatalf("emotional salience = %.9f, want %.9f", item.EmotionalSalience, tc.wantSal)
			}
		})
	}
}

func TestHotToolsCapTTLAndTopicSwitch(t *testing.T) {
	st := openTestStore(t)
	base := time.Date(2026, 5, 1, 10, 0, 0, 0, time.UTC)
	clock := testkit.NewFakeClock(base)
	cfg := testConfig()
	cfg.Hot.MaxTools = 2
	cfg.Hot.TTLMinutes = 30
	scope := "qq:group:100"
	// old is outside TTL and must never surface.
	_ = st.RecordToolUsage(scope, "old", true, base.Add(-31*time.Minute))
	_ = st.RecordToolUsage(scope, "alpha", true, base.Add(-5*time.Minute))
	_ = st.RecordToolUsage(scope, "beta", true, base.Add(-2*time.Minute))
	_ = st.RecordToolUsage(scope, "gamma", true, base.Add(-1*time.Minute))

	p := tiered.NewWithClock(st, cfg, nil, clock, nil)
	conv := sdk.Conversation{ID: sdk.ConversationID(scope), Kind: "group"}
	ws, err := p.(sdk.WorkingSetProvider).WorkingSet(context.Background(), conv.ID)
	if err != nil {
		t.Fatalf("WorkingSet: %v", err)
	}
	if len(ws.HotTools) != 2 {
		t.Fatalf("hot tools cap not applied: %+v", ws.HotTools)
	}
	for _, h := range ws.HotTools {
		if h.Tool == "old" {
			t.Fatalf("expired tool leaked into hot tools: %+v", ws.HotTools)
		}
	}

	// First message initializes the scene and must NOT clear prior hot tools.
	clock.Advance(time.Minute)
	base = clock.Now()
	observeText(p, conv, "topic-init", "qq:user:1", "小明", "奶茶真是太好喝了")
	ws, _ = p.(sdk.WorkingSetProvider).WorkingSet(context.Background(), conv.ID)
	kept := false
	for _, h := range ws.HotTools {
		if h.Tool == "beta" || h.Tool == "gamma" || h.Tool == "alpha" {
			kept = true
		}
	}
	if !kept {
		t.Fatalf("initial scene setup incorrectly cleared hot tools: %+v", ws.HotTools)
	}

	// A genuine topic switch invalidates tools last used before the switch.
	gateAt := clock.Now()
	_ = st.RecordToolUsage(scope, "before_switch", true, gateAt)
	clock.Advance(time.Minute)
	observeText(p, conv, "topic-switch", "qq:user:1", "小明", "编译器调试出现了段错误")
	afterSwitch := clock.Now()
	_ = st.RecordToolUsage(scope, "after_switch", true, afterSwitch)
	ws, _ = p.(sdk.WorkingSetProvider).WorkingSet(context.Background(), conv.ID)
	for _, h := range ws.HotTools {
		if h.Tool == "before_switch" {
			t.Fatalf("pre-switch hot tool was not cleared: %+v", ws.HotTools)
		}
	}
	foundAfter := false
	for _, h := range ws.HotTools {
		if h.Tool == "after_switch" {
			foundAfter = true
		}
	}
	if !foundAfter {
		t.Fatalf("post-switch hot tool missing: %+v", ws.HotTools)
	}

	clock.Advance(31 * time.Minute)
	ws, _ = p.(sdk.WorkingSetProvider).WorkingSet(context.Background(), conv.ID)
	if len(ws.HotTools) != 0 {
		t.Fatalf("TTL expiry did not clear hot tools: %+v", ws.HotTools)
	}
}

func TestHotMemoriesPromotionCapSortingTTLAndTopic(t *testing.T) {
	st := openTestStore(t)
	base := time.Date(2026, 5, 1, 10, 0, 0, 0, time.UTC)
	clock := testkit.NewFakeClock(base)
	cfg := testConfig()
	cfg.Hot.MaxMemories = 2
	cfg.Hot.TTLMinutes = 30
	scope := "qq:group:100"
	save := func(id, content string, uses int, strength, confidence, salience float64, usedAt time.Time) {
		t.Helper()
		if _, err := st.SaveMemoryItem(store.MemoryItemRecord{
			ID: id, Scope: scope, Kind: "preference", Content: content,
			UseCount: uses, Strength: strength, Confidence: confidence,
			EmotionalSalience: salience, LastUsedAt: usedAt,
		}); err != nil {
			t.Fatalf("save %s: %v", id, err)
		}
	}
	save("below-use", "使用次数不够", 2, 1.0, 0.9, 1, base.Add(-time.Minute))
	save("below-strength", "强度不够", 4, 0.60, 0.9, 1, base.Add(-time.Minute))
	save("expired", "已经过期", 5, 1.0, 0.9, 1, base.Add(-31*time.Minute))
	save("high", "奶茶高相关", 5, 1.0, 0.9, 0.9, base.Add(-time.Minute))
	save("mid", "火锅中相关", 4, 0.8, 0.8, 0.5, base.Add(-2*time.Minute))
	save("low", "天气低相关", 3, 0.65, 0.5, 0.2, base.Add(-3*time.Minute))

	p := tiered.NewWithClock(st, cfg, nil, clock, nil)
	conv := sdk.Conversation{ID: sdk.ConversationID(scope), Kind: "group"}
	ws, err := p.(sdk.WorkingSetProvider).WorkingSet(context.Background(), conv.ID)
	if err != nil {
		t.Fatalf("WorkingSet: %v", err)
	}
	if len(ws.HotMemories) != 2 {
		t.Fatalf("hot memories cap = %d, want 2: %+v", len(ws.HotMemories), ws.HotMemories)
	}
	if ws.HotMemories[0].ID != "high" || ws.HotMemories[1].ID != "mid" {
		t.Fatalf("hot memories not sorted by score: %+v", ws.HotMemories)
	}
	for _, m := range ws.HotMemories {
		if m.ID == "below-use" || m.ID == "below-strength" || m.ID == "expired" || m.ID == "low" {
			t.Fatalf("unpromoted/expired memory surfaced: %+v", ws.HotMemories)
		}
	}

	// Topic switch drops pre-switch hot memories that do not match the new topic,
	// while a related memory remains eligible.
	clock.Advance(time.Hour)
	observeText(p, conv, "mem-topic-1", "qq:user:1", "小明", "今天聊奶茶")
	clock.Advance(time.Minute)
	clock.Advance(time.Minute)
	observeText(p, conv, "mem-topic-2", "qq:user:1", "小明", "编译器调试出现了段错误")
	// This memory was used at the switch instant, so it remains eligible after the switch.
	if _, err := st.SaveMemoryItem(store.MemoryItemRecord{
		ID: "mid-after", Scope: scope, Kind: "preference", Content: "火锅中相关-新话题",
		UseCount: 4, Strength: 0.8, Confidence: 0.8, EmotionalSalience: 0.5,
		LastUsedAt: clock.Now(),
	}); err != nil {
		t.Fatalf("save post-switch memory: %v", err)
	}
	ws, _ = p.(sdk.WorkingSetProvider).WorkingSet(context.Background(), conv.ID)
	for _, m := range ws.HotMemories {
		if m.ID == "high" {
			t.Fatalf("pre-switch unrelated hot memory was not cleared: %+v", ws.HotMemories)
		}
	}
	foundMid := false
	for _, m := range ws.HotMemories {
		if m.ID == "mid-after" {
			foundMid = true
		}
	}
	if !foundMid {
		t.Fatalf("post-switch used hot memory missing: %+v", ws.HotMemories)
	}

	clock.Advance(31 * time.Minute)
	ws, _ = p.(sdk.WorkingSetProvider).WorkingSet(context.Background(), conv.ID)
	if len(ws.HotMemories) != 0 {
		t.Fatalf("TTL did not expire hot memories: %+v", ws.HotMemories)
	}
}

func TestLongTermIsNotAutoRecalled(t *testing.T) {
	st := openTestStore(t)
	if _, err := st.SaveMemoryItem(store.MemoryItemRecord{
		Scope: "qq:user:200", Kind: "preference", Content: "小明喜欢喝奶茶", Strength: 1, Confidence: 0.9,
	}); err != nil {
		t.Fatalf("save memory: %v", err)
	}
	p := tiered.NewWithStore(st, testConfig(), nil, nil)
	conv := sdk.Conversation{ID: "qq:user:200", Kind: "private"}
	blocks, err := p.(sdk.ContextProvider).Provide(context.Background(), &sdk.Turn{
		Event: sdk.Event{
			ID: "ask-tea", Conversation: conv,
			Parts: []sdk.Part{{Type: sdk.PartText, Text: "想喝奶茶"}},
		},
	})
	if err != nil {
		t.Fatalf("Provide: %v", err)
	}
	for _, b := range blocks {
		if b.Source == "memory.recalled" || strings.Contains(b.Content, "小明喜欢喝奶茶") {
			t.Fatalf("LongTerm was auto-recall injected: %+v", blocks)
		}
	}
	items, _ := st.ListMemoryItems("qq:user:200", 10)
	if len(items) != 1 || items[0].UseCount != 0 {
		t.Fatalf("auto injection must not touch LongTerm: %+v", items)
	}
}

func TestExportAndProtectedCompaction(t *testing.T) {
	st := openTestStore(t)
	conv := "qq:group:100"
	for i := 0; i < 10; i++ {
		if _, err := st.AppendConversationMessage(store.ConversationMessageRecord{
			ConversationID: conv, EventID: fmt.Sprintf("compact-%d", i), Role: "user",
			ActorName: "小明", Content: fmt.Sprintf("消息%d", i), CreatedAt: time.Now(),
		}); err != nil {
			t.Fatalf("append: %v", err)
		}
	}
	if err := st.SaveConversationState(store.ConversationStateRecord{
		ConversationID: conv, Kind: "group", Summary: "前五条摘要", SummaryUpTo: 5, UpdatedAt: time.Now(),
	}); err != nil {
		t.Fatalf("save state: %v", err)
	}
	if _, err := st.SaveMemoryItem(store.MemoryItemRecord{
		Scope: conv, Kind: "fact", Content: "长期记忆不能被 compaction 删除",
	}); err != nil {
		t.Fatalf("save memory: %v", err)
	}
	p := tiered.NewWithStore(st, testConfig(), nil, nil)
	exported, err := p.(interface {
		ExportConversation(context.Context, sdk.ConversationID) (tiered.ConversationExport, error)
	}).ExportConversation(context.Background(), sdk.ConversationID(conv))
	if err != nil {
		t.Fatalf("ExportConversation: %v", err)
	}
	if exported.State.SummaryUpTo != 5 || len(exported.Messages) != 10 {
		t.Fatalf("unexpected export: %+v", exported)
	}

	res, err := p.(interface {
		CompactConversation(context.Context, sdk.ConversationID, uint64) (tiered.CompactionResult, error)
	}).CompactConversation(context.Background(), sdk.ConversationID(conv), 8)
	if err != nil {
		t.Fatalf("CompactConversation: %v", err)
	}
	if !res.Protected || res.CompactedUpTo != 5 || res.Deleted != 5 {
		t.Fatalf("compaction should be clamped to summary_upto: %+v", res)
	}
	remaining, _ := st.ListConversationMessages(conv)
	if len(remaining) != 5 || remaining[0].Seq != 6 {
		t.Fatalf("unexpected remaining messages: %+v", remaining)
	}
	items, _ := st.ListMemoryItems(conv, 10)
	if len(items) != 1 || items[0].Content != "长期记忆不能被 compaction 删除" {
		t.Fatalf("compaction removed LongTerm memory: %+v", items)
	}
}

func TestRecallLimitAndTokenBudget(t *testing.T) {
	st := openTestStore(t)
	cfg := testConfig()
	cfg.LongTerm.RecallLimit = 2
	cfg.LongTerm.RecallBudgetTokens = 5
	for i := 0; i < 6; i++ {
		if _, err := st.SaveMemoryItem(store.MemoryItemRecord{
			Scope: "qq:group:100", Content: fmt.Sprintf("奶茶记忆%d%s", i, strings.Repeat("长", 6)),
			Strength: 1 - float64(i)*0.05,
		}); err != nil {
			t.Fatalf("save: %v", err)
		}
	}
	p := tiered.NewWithStore(st, cfg, nil, nil)
	recall := toolByName(t, p, "memory_recall")
	res, err := recall.Execute(context.Background(), sdk.ToolCall{
		Conversation: sdk.Conversation{ID: "qq:group:100", Kind: "group"},
		Arguments:    []byte(`{"query":"奶茶","limit":99}`),
	})
	if err != nil {
		t.Fatalf("recall: %v", err)
	}
	if got := strings.Count(res.Text, "奶茶记忆"); got != 1 {
		t.Fatalf("token budget/hard limit not applied, got %d items in %q", got, res.Text)
	}
}

func TestConfigZeroValueUsesDefaultsAndExplicitOverridesSurvive(t *testing.T) {
	t.Run("zero config falls back to defaults", func(t *testing.T) {
		st := openTestStore(t)
		p := tiered.NewWithStore(st, tiered.Config{}, nil, nil)
		conv := sdk.Conversation{ID: "qq:group:cfg-zero", Kind: "group"}
		observeText(p, conv, "cfg-zero-1", "qq:user:1", "小明", "零值配置应保留默认归档")
		msgs, err := st.ListConversationMessages(string(conv.ID))
		if err != nil {
			t.Fatalf("ListConversationMessages: %v", err)
		}
		if len(msgs) != 1 {
			t.Fatalf("zero config must use default save_all=true, archived=%d", len(msgs))
		}
	})

	t.Run("default config json decode preserves explicit false and profiles", func(t *testing.T) {
		st := openTestStore(t)
		cfg := tiered.DefaultConfig()
		if err := json.Unmarshal([]byte(`{
			"longterm": {"save_all": false},
			"profiles": {"private": {"recent_max": 2, "recent_tokens": 10000}}
		}`), &cfg); err != nil {
			t.Fatalf("json.Unmarshal: %v", err)
		}
		if cfg.LongTerm.SaveAll {
			t.Fatal("explicit save_all=false was overwritten")
		}
		p := tiered.NewWithStore(st, cfg, nil, nil)
		conv := sdk.Conversation{ID: "qq:user:cfg-json", Kind: "private"}
		for i := 0; i < 3; i++ {
			observeText(p, conv, fmt.Sprintf("cfg-json-%d", i), "qq:user:cfg-json", "小明", fmt.Sprintf("配置消息%d", i))
		}
		msgs, _ := st.ListConversationMessages(string(conv.ID))
		if len(msgs) != 0 {
			t.Fatalf("save_all=false did not suppress archive: %d", len(msgs))
		}
		ws, err := p.(sdk.WorkingSetProvider).WorkingSet(context.Background(), conv.ID)
		if err != nil {
			t.Fatalf("WorkingSet: %v", err)
		}
		if len(ws.Recent) != 2 {
			t.Fatalf("explicit profile recent_max=2 was overwritten: %+v", ws.Recent)
		}
	})

	t.Run("runtime Plugin decode preserves initialized config", func(t *testing.T) {
		var doc yaml.Node
		if err := yaml.Unmarshal([]byte(`
longterm:
  save_all: false
profiles:
  group:
    recent_max: 2
    recent_tokens: 10000
`), &doc); err != nil {
			t.Fatalf("yaml.Unmarshal: %v", err)
		}
		core := &config.Config{Plugins: map[string]yaml.Node{
			"memory.tiered": *doc.Content[0],
		}}
		cfg := tiered.DefaultConfig()
		found, err := core.Plugin("memory.tiered", &cfg)
		if err != nil || !found {
			t.Fatalf("Plugin decode: found=%v err=%v", found, err)
		}
		st := openTestStore(t)
		p := tiered.NewWithStore(st, cfg, nil, nil)
		conv := sdk.Conversation{ID: "qq:group:cfg-runtime", Kind: "group"}
		for i := 0; i < 3; i++ {
			observeText(p, conv, fmt.Sprintf("cfg-runtime-%d", i), "qq:user:1", "小明", fmt.Sprintf("运行时配置%d", i))
		}
		msgs, _ := st.ListConversationMessages(string(conv.ID))
		if len(msgs) != 0 {
			t.Fatalf("runtime decode lost save_all=false: archived=%d", len(msgs))
		}
		ws, err := p.(sdk.WorkingSetProvider).WorkingSet(context.Background(), conv.ID)
		if err != nil {
			t.Fatalf("WorkingSet: %v", err)
		}
		if len(ws.Recent) != 2 {
			t.Fatalf("runtime decode lost profile override: %+v", ws.Recent)
		}
	})
}

func TestRecallFeedbackUsesInjectedClock(t *testing.T) {
	st := openTestStore(t)
	base := time.Date(2026, 5, 1, 10, 0, 0, 0, time.UTC)
	clock := testkit.NewFakeClock(base)
	id, err := st.SaveMemoryItem(store.MemoryItemRecord{
		Scope: "qq:group:clock", Kind: "preference", Content: "时钟测试记忆", Strength: 1,
	})
	if err != nil {
		t.Fatalf("save memory: %v", err)
	}
	p := tiered.NewWithClock(st, testConfig(), nil, clock, nil)
	recall := toolByName(t, p, "memory_recall")
	conv := sdk.Conversation{ID: "qq:group:clock", Kind: "group"}
	if _, err := recall.Execute(context.Background(), sdk.ToolCall{
		TurnID: "turn-clock", Conversation: conv, Arguments: []byte(`{"query":"时钟"}`),
	}); err != nil {
		t.Fatalf("recall: %v", err)
	}
	trace := &sdk.Trace{Tools: []sdk.TraceTool{
		{Name: "memory_recall", OK: true},
		{Name: "clock_tool", OK: true},
	}}
	if err := p.(sdk.TurnHook).AfterTurn(context.Background(), &sdk.Turn{
		ID: "turn-clock", Event: sdk.Event{Conversation: conv}, Trace: trace,
	}, sdk.TurnResult{}); err != nil {
		t.Fatalf("AfterTurn: %v", err)
	}
	item, err := st.GetMemoryItem(id)
	if err != nil {
		t.Fatalf("GetMemoryItem: %v", err)
	}
	if !item.LastUsedAt.Equal(base) {
		t.Fatalf("feedback timestamp must use injected clock: got %s want %s", item.LastUsedAt, base)
	}
}

func TestStopCancelsInflightSummaryAndIsIdempotent(t *testing.T) {
	st := openTestStore(t)
	cfg := testConfig()
	cfg.Profiles["group"] = tiered.Profile{
		RecentMax: 1, RecentTokens: 10000,
		CompressAfterMessages: 1, CompressAfterTokens: 10000,
		SummaryTokens: 40, PendingMax: 10,
	}
	llm := &scriptedLLM{replies: []string{structuredSummaryReply("不应写入")}, gate: make(chan struct{})}
	p := tiered.NewWithClock(st, cfg, llm, nil, nil)
	conv := sdk.Conversation{ID: "qq:group:stop", Kind: "group"}
	observeText(p, conv, "stop-1", "qq:user:1", "小明", "触发后台摘要")
	stopper := p.(sdk.Stopper)
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	if err := stopper.Stop(ctx); err != nil {
		t.Fatalf("Stop must cancel blocked summary and return quickly: %v", err)
	}
	if err := stopper.Stop(context.Background()); err != nil {
		t.Fatalf("second Stop: %v", err)
	}
	state, _ := st.GetConversationState(string(conv.ID))
	if state.Summary != "" {
		t.Fatalf("cancelled summary must not persist: %+v", state)
	}
}

func TestConcurrentObserveArchivesEachEventOnce(t *testing.T) {
	st := openTestStore(t)
	cfg := testConfig()
	p := tiered.NewWithStore(st, cfg, nil, nil)
	conv := sdk.Conversation{ID: "qq:group:concurrent", Kind: "group"}
	const n = 64
	var wg sync.WaitGroup
	wg.Add(n)
	for i := 0; i < n; i++ {
		i := i
		go func() {
			defer wg.Done()
			observeText(p, conv, fmt.Sprintf("concurrent-%d", i), fmt.Sprintf("qq:user:%d", i), "群友", fmt.Sprintf("并发消息%d", i))
		}()
	}
	wg.Wait()
	msgs, err := st.ListConversationMessages(string(conv.ID))
	if err != nil {
		t.Fatalf("ListConversationMessages: %v", err)
	}
	if len(msgs) != n {
		t.Fatalf("archived messages=%d, want %d", len(msgs), n)
	}
}
