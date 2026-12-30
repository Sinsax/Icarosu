package tiered_test

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	_ "modernc.org/sqlite"

	"icarosu/internal/config"
	"icarosu/internal/plugins/memory/tiered"
	"icarosu/internal/sdk"
	"icarosu/internal/sdk/testkit"
	"icarosu/internal/store"
)

const phase8NoRecallText = "没想起来相关的事。别硬编，可以自然地问一句或承认走神。"

func openPhase8Store(t *testing.T) (*store.Store, string) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "bot.db")
	st, err := store.Open(config.StoreConfig{Driver: "sqlite", DSN: path})
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })
	return st, path
}

func phase8JSONArgs(t *testing.T, args map[string]any) []byte {
	t.Helper()
	encoded, err := json.Marshal(args)
	if err != nil {
		t.Fatalf("marshal tool args: %v", err)
	}
	return encoded
}

func TestPhase8MemoryToolsSaveRecallFiltersProvenanceAndNoResult(t *testing.T) {
	st, _ := openPhase8Store(t)
	base := time.Date(2026, 5, 1, 10, 0, 0, 123456789, time.UTC)
	mid := base.Add(time.Hour)
	late := base.Add(2 * time.Hour)
	clock := testkit.NewFakeClock(base)
	p := tiered.NewWithClock(st, testConfig(), nil, clock, nil)
	save := toolByName(t, p, "memory_save")
	recall := toolByName(t, p, "memory_recall")

	conv := sdk.Conversation{ID: "qq:group:phase8-memory", Kind: "group"}
	if _, err := st.AppendConversationMessage(store.ConversationMessageRecord{
		ConversationID: string(conv.ID), EventID: "phase8-evt", ActorID: "qq:user:1", ActorName: "小明",
		Role: "user", Content: "请记住我喜欢乌龙奶茶", CreatedAt: base,
	}); err != nil {
		t.Fatalf("append conversation message: %v", err)
	}

	res, err := save.Execute(context.Background(), sdk.ToolCall{
		EventID: "phase8-evt", Conversation: conv,
		Arguments: phase8JSONArgs(t, map[string]any{
			"content": "小明喜欢喝乌龙奶茶", "kind": "preference", "tags": []string{"饮品"},
		}),
	})
	if err != nil || !strings.HasPrefix(res.Text, "已保存记忆 ") {
		t.Fatalf("save with provenance: err=%v text=%q", err, res.Text)
	}
	preferenceID := strings.TrimSpace(strings.TrimPrefix(res.Text, "已保存记忆 "))
	item, err := st.GetMemoryItem(preferenceID)
	if err != nil {
		t.Fatalf("GetMemoryItem: %v", err)
	}
	if item.Scope != string(conv.ID) || item.Kind != store.MemoryKindPreference || item.Status != store.MemoryStatusActive ||
		item.Source != "explicit" || item.WriteSource != "explicit" || item.SourceEventID != "phase8-evt" ||
		item.SourceMessageSeq != 1 || !item.ObservedAt.Equal(base) || !item.UpdatedAt.Equal(base) {
		t.Fatalf("saved memory provenance mismatch: %+v", item)
	}

	clock.Advance(time.Hour)
	res, err = save.Execute(context.Background(), sdk.ToolCall{
		Conversation: conv,
		Arguments: phase8JSONArgs(t, map[string]any{
			"content": "昨天在奶茶店讨论新品配方", "kind": "episode", "tags": []string{"店铺"},
		}),
	})
	if err != nil {
		t.Fatalf("save episode: %v", err)
	}
	clock.Advance(time.Hour)
	res, err = save.Execute(context.Background(), sdk.ToolCall{
		Conversation: conv,
		Arguments: phase8JSONArgs(t, map[string]any{
			"content": "阿明是奶茶店老板", "kind": "profile",
		}),
	})
	if err != nil {
		t.Fatalf("save profile: %v", err)
	}
	res, err = save.Execute(context.Background(), sdk.ToolCall{
		Conversation: conv, Actor: sdk.Actor{ID: "phase8-global-admin", IsAdmin: true},
		Arguments: phase8JSONArgs(t, map[string]any{
			"content": "全局共享的奶茶配方", "kind": "fact", "scope": "global",
		}),
	})
	if err != nil {
		t.Fatalf("save global: %v", err)
	}
	if _, err := st.SaveMemoryItem(store.MemoryItemRecord{
		ID: "mem_phase8_archived", Scope: string(conv.ID), Kind: store.MemoryKindFact,
		Content: "已经归档的奶茶记录", Status: store.MemoryStatusArchived,
		ObservedAt: late, UpdatedAt: late, CreatedAt: late, WriteSource: "test",
	}); err != nil {
		t.Fatalf("save archived history: %v", err)
	}

	// 2-rune 中文查询走 LIKE 回退，默认只召回 active，并且不跨到 global。
	res, err = recall.Execute(context.Background(), sdk.ToolCall{
		Conversation: conv, Arguments: phase8JSONArgs(t, map[string]any{"query": "奶茶", "limit": 20}),
	})
	if err != nil {
		t.Fatalf("recall default active: %v", err)
	}
	for _, want := range []string{"小明喜欢喝乌龙奶茶", "昨天在奶茶店讨论新品配方", "阿明是奶茶店老板"} {
		if !strings.Contains(res.Text, want) {
			t.Fatalf("default recall missing %q: %q", want, res.Text)
		}
	}
	for _, unwanted := range []string{"已经归档的奶茶记录", "全局共享的奶茶配方"} {
		if strings.Contains(res.Text, unwanted) {
			t.Fatalf("scope/status filter leaked %q: %q", unwanted, res.Text)
		}
	}

	// 长词由 FTS5/BM25 路径命中；kind 过滤在排名前生效。
	res, err = recall.Execute(context.Background(), sdk.ToolCall{
		Conversation: conv,
		Arguments:    phase8JSONArgs(t, map[string]any{"query": "讨论新品", "kind": "episode", "limit": 10}),
	})
	if err != nil || !strings.Contains(res.Text, "昨天在奶茶店讨论新品配方") || strings.Contains(res.Text, "阿明") {
		t.Fatalf("long FTS + kind recall: err=%v text=%q", err, res.Text)
	}
	res, err = recall.Execute(context.Background(), sdk.ToolCall{
		Conversation: conv,
		Arguments:    phase8JSONArgs(t, map[string]any{"query": "奶茶", "kind": "preference", "limit": 10}),
	})
	if err != nil || !strings.Contains(res.Text, "小明喜欢喝乌龙奶茶") || strings.Contains(res.Text, "阿明") {
		t.Fatalf("kind-filtered recall: err=%v text=%q", err, res.Text)
	}

	// 显式 status 可调试归档记录；RFC3339Nano 时间范围命中 observed_at。
	res, err = recall.Execute(context.Background(), sdk.ToolCall{
		Conversation: conv,
		Arguments:    phase8JSONArgs(t, map[string]any{"query": "奶茶", "status": "archived", "limit": 10}),
	})
	if err != nil || !strings.Contains(res.Text, "已经归档的奶茶记录") || strings.Contains(res.Text, "小明") {
		t.Fatalf("archived status recall: err=%v text=%q", err, res.Text)
	}
	res, err = recall.Execute(context.Background(), sdk.ToolCall{
		Conversation: conv,
		Arguments: phase8JSONArgs(t, map[string]any{
			"query": "奶茶", "since": mid.Format(time.RFC3339Nano), "until": mid.Format(time.RFC3339Nano), "limit": 10,
		}),
	})
	if err != nil || !strings.Contains(res.Text, "昨天在奶茶店讨论新品配方") ||
		strings.Contains(res.Text, "小明喜欢喝乌龙奶茶") || strings.Contains(res.Text, "阿明") {
		t.Fatalf("time range recall: err=%v text=%q", err, res.Text)
	}

	// global 只能显式召回，其他会话的默认 scope 不泄露任何条目。
	res, err = recall.Execute(context.Background(), sdk.ToolCall{
		Conversation: conv,
		Arguments:    phase8JSONArgs(t, map[string]any{"query": "奶茶", "scope": "global", "limit": 10}),
	})
	if err != nil || !strings.Contains(res.Text, "全局共享的奶茶配方") || strings.Contains(res.Text, "小明") {
		t.Fatalf("global recall: err=%v text=%q", err, res.Text)
	}
	other := sdk.Conversation{ID: "qq:group:phase8-other", Kind: "group"}
	res, err = recall.Execute(context.Background(), sdk.ToolCall{
		Conversation: other, Arguments: phase8JSONArgs(t, map[string]any{"query": "完全不存在的词条"}),
	})
	if err != nil || res.Text != phase8NoRecallText {
		t.Fatalf("fixed no-result protocol: err=%v text=%q", err, res.Text)
	}

	// 召回不增加 UseCount。
	items, err := st.ListMemoryItems(string(conv.ID), 20)
	if err != nil {
		t.Fatalf("ListMemoryItems: %v", err)
	}
	for _, it := range items {
		if it.UseCount != 0 || it.SuccessCount != 0 || it.FailureCount != 0 {
			t.Fatalf("recall mutated usage counters: %+v", it)
		}
	}

	// 新写只接受规范类型；跨 scope 与非法过滤参数均显式拒绝。
	for _, kind := range []string{"skill", "relationship"} {
		if _, err := save.Execute(context.Background(), sdk.ToolCall{
			Conversation: conv,
			Arguments:    phase8JSONArgs(t, map[string]any{"content": "非法类型写入", "kind": kind}),
		}); err == nil {
			t.Fatalf("save accepted invalid/non-memory kind %q", kind)
		}
	}
	if _, err := save.Execute(context.Background(), sdk.ToolCall{
		Conversation: conv,
		Arguments:    phase8JSONArgs(t, map[string]any{"content": "跨会话写入", "scope": "qq:group:not-current"}),
	}); err == nil {
		t.Fatal("save accepted cross-conversation scope")
	}

	badRecallArgs := []map[string]any{
		{"query": ""},
		{"query": "合法回忆", "scope": "qq:group:not-current"},
		{"query": "合法回忆", "kind": "skill"},
		{"query": "合法回忆", "status": "frozen"},
		{"query": "合法回忆", "since": "not-a-time"},
		{"query": "合法回忆", "until": "not-a-time"},
		{"query": "合法回忆", "since": late.Format(time.RFC3339Nano), "until": base.Format(time.RFC3339Nano)},
		{"query": strings.Repeat("长", 513)},
		{"query": "合法\x01回忆"},
	}
	for i, args := range badRecallArgs {
		if _, err := recall.Execute(context.Background(), sdk.ToolCall{
			Conversation: conv, Arguments: phase8JSONArgs(t, args),
		}); err == nil {
			t.Fatalf("invalid recall case %d accepted: %+v", i, args)
		}
	}
}

func TestPhase8RecallHardLimitBudgetAndNoUseMutation(t *testing.T) {
	st, _ := openPhase8Store(t)
	scope := "qq:group:phase8-limits"
	for i := 0; i < 6; i++ {
		if _, err := st.SaveMemoryItem(store.MemoryItemRecord{
			Scope: scope, Kind: store.MemoryKindFact,
			Content: fmt.Sprintf("限额奶茶记忆%d%s", i, strings.Repeat("长", 12)),
			Status:  store.MemoryStatusActive, Strength: 1 - float64(i)*0.05, Confidence: 0.9,
		}); err != nil {
			t.Fatalf("save fixture %d: %v", i, err)
		}
	}

	cfg := testConfig()
	cfg.LongTerm.RecallLimit = 2
	cfg.LongTerm.RecallBudgetTokens = 600
	p := tiered.NewWithStore(st, cfg, nil, nil)
	recall := toolByName(t, p, "memory_recall")
	conv := sdk.Conversation{ID: sdk.ConversationID(scope), Kind: "group"}
	res, err := recall.Execute(context.Background(), sdk.ToolCall{
		Conversation: conv, Arguments: phase8JSONArgs(t, map[string]any{"query": "奶茶", "limit": 99}),
	})
	if err != nil {
		t.Fatalf("capped recall: %v", err)
	}
	var ids []string
	if err := json.Unmarshal([]byte(res.Meta["recalled_memory_ids"]), &ids); err != nil {
		t.Fatalf("decode recalled ids: %v meta=%+v", err, res.Meta)
	}
	if len(ids) != 4 || strings.Count(res.Text, "限额奶茶记忆") != 4 {
		t.Fatalf("hard limit should cap 99 to 2*default=4: ids=%v text=%q", ids, res.Text)
	}
	for _, id := range ids {
		item, err := st.GetMemoryItem(id)
		if err != nil {
			t.Fatalf("GetMemoryItem(%s): %v", id, err)
		}
		if item.UseCount != 0 || item.SuccessCount != 0 || item.FailureCount != 0 {
			t.Fatalf("recall mutated usage counters for %s: %+v", id, item)
		}
	}

	tight := cfg
	tight.LongTerm.RecallBudgetTokens = 5
	pTight := tiered.NewWithStore(st, tight, nil, nil)
	recallTight := toolByName(t, pTight, "memory_recall")
	res, err = recallTight.Execute(context.Background(), sdk.ToolCall{
		Conversation: conv, Arguments: phase8JSONArgs(t, map[string]any{"query": "奶茶", "limit": 99}),
	})
	if err != nil {
		t.Fatalf("tight budget recall: %v", err)
	}
	if got := strings.Count(res.Text, "限额奶茶记忆"); got != 1 {
		t.Fatalf("token budget must stop after first oversized item, got %d in %q", got, res.Text)
	}
}

func TestPhase8RecallDegradationIsObservableAndRebuildRecovers(t *testing.T) {
	st, path := openPhase8Store(t)
	scope := "qq:group:phase8-degraded"
	id, err := st.SaveMemoryItem(store.MemoryItemRecord{
		Scope: scope, Kind: store.MemoryKindFact, Content: "记忆检索降级验证条目",
		Status: store.MemoryStatusActive, Strength: 1,
	})
	if err != nil {
		t.Fatalf("save fixture: %v", err)
	}
	p := tiered.NewWithStore(st, testConfig(), nil, nil)
	recall := toolByName(t, p, "memory_recall")
	conv := sdk.Conversation{ID: sdk.ConversationID(scope), Kind: "group"}

	raw, err := sql.Open("sqlite", "file:"+path+"?_pragma=busy_timeout(5000)")
	if err != nil {
		t.Fatalf("open raw db: %v", err)
	}
	for _, stmt := range []string{
		`DROP TRIGGER IF EXISTS memory_items_fts_ai`,
		`DROP TRIGGER IF EXISTS memory_items_fts_ad`,
		`DROP TRIGGER IF EXISTS memory_items_fts_au`,
		`DROP TABLE IF EXISTS memory_items_fts`,
	} {
		if _, err := raw.Exec(stmt); err != nil {
			_ = raw.Close()
			t.Fatalf("drop fts object %q: %v", stmt, err)
		}
	}
	if err := raw.Close(); err != nil {
		t.Fatalf("close raw db: %v", err)
	}

	res, err := recall.Execute(context.Background(), sdk.ToolCall{
		Conversation: conv, Arguments: phase8JSONArgs(t, map[string]any{"query": "记忆检索"}),
	})
	if err != nil || !strings.Contains(res.Text, id) && !strings.Contains(res.Text, "记忆检索降级验证条目") {
		t.Fatalf("degraded recall failed: err=%v text=%q", err, res.Text)
	}
	if strings.TrimSpace(res.Meta["recall_degraded"]) == "" {
		t.Fatalf("degraded recall did not expose meta: %+v", res.Meta)
	}
	if got := p.(sdk.Reporter).Report(context.Background()).Counters["recall_degraded"]; got != 1 {
		t.Fatalf("recall_degraded counter = %d, want 1", got)
	}

	if err := st.RebuildMemoryItemFTS(); err != nil {
		t.Fatalf("RebuildMemoryItemFTS: %v", err)
	}
	res, err = recall.Execute(context.Background(), sdk.ToolCall{
		Conversation: conv, Arguments: phase8JSONArgs(t, map[string]any{"query": "记忆检索"}),
	})
	if err != nil || !strings.Contains(res.Text, "记忆检索降级验证条目") {
		t.Fatalf("recall after rebuild failed: err=%v text=%q", err, res.Text)
	}
	if _, degraded := res.Meta["recall_degraded"]; degraded {
		t.Fatalf("healthy FTS still reported degraded: %+v", res.Meta)
	}
	if got := p.(sdk.Reporter).Report(context.Background()).Counters["recall_degraded"]; got != 1 {
		t.Fatalf("recall_degraded counter changed after recovery: %d", got)
	}
}

func TestPhase8DegradedZeroResultStillExposesMetaAndMissCounter(t *testing.T) {
	st, path := openPhase8Store(t)
	scope := "qq:group:phase8-degraded-empty"
	p := tiered.NewWithStore(st, testConfig(), nil, nil)
	recall := toolByName(t, p, "memory_recall")
	conv := sdk.Conversation{ID: sdk.ConversationID(scope), Kind: "group"}

	raw, err := sql.Open("sqlite", "file:"+path+"?_pragma=busy_timeout(5000)")
	if err != nil {
		t.Fatalf("open raw db: %v", err)
	}
	for _, stmt := range []string{
		`DROP TRIGGER IF EXISTS memory_items_fts_ai`,
		`DROP TRIGGER IF EXISTS memory_items_fts_ad`,
		`DROP TRIGGER IF EXISTS memory_items_fts_au`,
		`DROP TABLE IF EXISTS memory_items_fts`,
	} {
		if _, err := raw.Exec(stmt); err != nil {
			_ = raw.Close()
			t.Fatalf("drop fts object %q: %v", stmt, err)
		}
	}
	if err := raw.Close(); err != nil {
		t.Fatalf("close raw db: %v", err)
	}

	res, err := recall.Execute(context.Background(), sdk.ToolCall{
		Conversation: conv,
		Arguments:    phase8JSONArgs(t, map[string]any{"query": "完全不存在检索词"}),
	})
	if err != nil {
		t.Fatalf("degraded zero-result recall: %v", err)
	}
	if res.Text != phase8NoRecallText {
		t.Fatalf("degraded zero-result text = %q, want fixed no-result text", res.Text)
	}
	if strings.TrimSpace(res.Meta["recall_degraded"]) == "" {
		t.Fatalf("degraded zero-result recall did not expose meta: %+v", res.Meta)
	}
	report := p.(sdk.Reporter).Report(context.Background())
	if got := report.Counters["recall_misses"]; got != 1 {
		t.Fatalf("recall_misses = %d, want 1", got)
	}
	if got := report.Counters["recall_degraded"]; got != 1 {
		t.Fatalf("recall_degraded = %d, want 1", got)
	}
}

func TestPhase8HotMemoriesExcludeNonActiveLifecycleStates(t *testing.T) {
	st, _ := openPhase8Store(t)
	base := time.Date(2026, 5, 1, 10, 0, 0, 0, time.UTC)
	clock := testkit.NewFakeClock(base)
	cfg := testConfig()
	cfg.Hot.MaxMemories = 8
	scope := "qq:group:phase8-hot"
	for _, status := range []string{
		store.MemoryStatusActive, store.MemoryStatusSuperseded, store.MemoryStatusArchived, store.MemoryStatusDeleted,
	} {
		if _, err := st.SaveMemoryItem(store.MemoryItemRecord{
			ID: "hot_" + status, Scope: scope, Kind: store.MemoryKindPreference,
			Content: "热记忆状态过滤-" + status, Status: status,
			UseCount: 6, Strength: 1, Confidence: 0.9, EmotionalSalience: 0.8, LastUsedAt: base,
		}); err != nil {
			t.Fatalf("save %s: %v", status, err)
		}
	}
	p := tiered.NewWithClock(st, cfg, nil, clock, nil)
	ws, err := p.(sdk.WorkingSetProvider).WorkingSet(context.Background(), sdk.ConversationID(scope))
	if err != nil {
		t.Fatalf("WorkingSet: %v", err)
	}
	if len(ws.HotMemories) != 1 || ws.HotMemories[0].ID != "hot_"+store.MemoryStatusActive {
		t.Fatalf("hot memories must project only active entries: %+v", ws.HotMemories)
	}
}

func TestPhase8ConcurrentSaveAndFTSRecall(t *testing.T) {
	st, _ := openPhase8Store(t)
	cfg := testConfig()
	cfg.LongTerm.RecallLimit = 16
	cfg.LongTerm.RecallBudgetTokens = 10000
	p := tiered.NewWithStore(st, cfg, nil, nil)
	save := toolByName(t, p, "memory_save")
	recall := toolByName(t, p, "memory_recall")
	conv := sdk.Conversation{ID: "qq:group:phase8-concurrent", Kind: "group"}

	const writers = 8
	var wg sync.WaitGroup
	errs := make(chan error, writers*2)
	for i := 0; i < writers; i++ {
		i := i
		wg.Add(2)
		go func() {
			defer wg.Done()
			_, err := save.Execute(context.Background(), sdk.ToolCall{
				TurnID:       sdk.TurnID(fmt.Sprintf("turn-save-%d", i)),
				Conversation: conv,
				Arguments:    phase8JSONArgs(t, map[string]any{"content": fmt.Sprintf("并发检索条目%d", i), "kind": "fact"}),
			})
			if err != nil {
				errs <- fmt.Errorf("save %d: %w", i, err)
			}
		}()
		go func() {
			defer wg.Done()
			for n := 0; n < 3; n++ {
				if _, err := recall.Execute(context.Background(), sdk.ToolCall{
					TurnID:       sdk.TurnID(fmt.Sprintf("turn-recall-%d-%d", i, n)),
					Conversation: conv,
					Arguments:    phase8JSONArgs(t, map[string]any{"query": "并发检索", "limit": 20}),
				}); err != nil {
					errs <- fmt.Errorf("recall %d/%d: %w", i, n, err)
					return
				}
			}
		}()
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Fatal(err)
	}

	items, err := st.ListMemoryItems(string(conv.ID), 50)
	if err != nil {
		t.Fatalf("ListMemoryItems: %v", err)
	}
	if len(items) != writers {
		t.Fatalf("concurrent saves = %d, want %d", len(items), writers)
	}
	res, err := recall.Execute(context.Background(), sdk.ToolCall{
		Conversation: conv, Arguments: phase8JSONArgs(t, map[string]any{"query": "并发检索", "limit": 99}),
	})
	if err != nil {
		t.Fatalf("final recall: %v", err)
	}
	if got := strings.Count(res.Text, "并发检索条目"); got != writers {
		t.Fatalf("final concurrent recall = %d, want %d: %q", got, writers, res.Text)
	}
	for _, item := range items {
		if item.UseCount != 0 {
			t.Fatalf("concurrent recall mutated use_count: %+v", item)
		}
	}
}
