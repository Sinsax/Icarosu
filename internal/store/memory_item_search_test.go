package store

import (
	"database/sql"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"icarosu/internal/config"

	_ "modernc.org/sqlite"
)

func saveMemoryFixture(t *testing.T, st *Store, item MemoryItemRecord) string {
	t.Helper()
	id, err := st.SaveMemoryItem(item)
	if err != nil {
		t.Fatalf("SaveMemoryItem(%q): %v", item.Content, err)
	}
	return id
}

func memoryResultIDs(items []MemoryItemRecord) []string {
	ids := make([]string, 0, len(items))
	for _, it := range items {
		ids = append(ids, it.ID)
	}
	return ids
}

func containsMemoryID(items []MemoryItemRecord, id string) bool {
	for _, it := range items {
		if it.ID == id {
			return true
		}
	}
	return false
}

func TestSearchMemoryItemsChineseShortLikeLongFTSAndRanking(t *testing.T) {
	st := openTestStore(t)
	scope := "qq:group:100"
	idTea := saveMemoryFixture(t, st, MemoryItemRecord{Scope: scope, Kind: MemoryKindPreference, Content: "小明喜欢喝奶茶", Tags: []string{"饮品"}, Strength: 1, Status: MemoryStatusActive})
	idShop := saveMemoryFixture(t, st, MemoryItemRecord{Scope: scope, Kind: MemoryKindFact, Content: "公司楼下新开了奶茶店", Tags: []string{"店铺"}, Strength: 0.8, Status: MemoryStatusActive})
	idCat := saveMemoryFixture(t, st, MemoryItemRecord{Scope: scope, Kind: MemoryKindEpisode, Content: "昨天去公园散步看见了小猫", Tags: []string{"日常"}, Strength: 1, Status: MemoryStatusActive})

	// 2 rune 中文短词走 LIKE 回退，能同时命中两条奶茶记忆。
	res, err := st.SearchMemoryItems(MemorySearchOptions{Scope: scope, Query: "奶茶", Status: MemoryStatusActive, Limit: 10})
	if err != nil {
		t.Fatalf("short query: %v", err)
	}
	if res.Degraded {
		t.Fatalf("healthy store should not report degraded: %q", res.DegradedReason)
	}
	if len(res.Items) != 2 || !containsMemoryID(res.Items, idTea) || !containsMemoryID(res.Items, idShop) {
		t.Fatalf("short query results = %+v", memoryResultIDs(res.Items))
	}
	for _, it := range res.Items {
		if it.Score <= 0 {
			t.Fatalf("short query must compute positive score: %+v", it)
		}
		if !strings.Contains(it.Snippet, "奶茶") {
			t.Fatalf("short query snippet missing match: %q", it.Snippet)
		}
	}

	// 单字同样走 LIKE 回退。
	res, err = st.SearchMemoryItems(MemorySearchOptions{Scope: scope, Query: "猫", Status: MemoryStatusActive, Limit: 10})
	if err != nil || len(res.Items) != 1 || res.Items[0].ID != idCat {
		t.Fatalf("single rune query = %+v err=%v", memoryResultIDs(res.Items), err)
	}

	// 3+ rune 中文长词走 FTS5/BM25。
	res, err = st.SearchMemoryItems(MemorySearchOptions{Scope: scope, Query: "喜欢喝奶茶", Status: MemoryStatusActive, Limit: 10})
	if err != nil {
		t.Fatalf("long query: %v", err)
	}
	if res.Degraded {
		t.Fatalf("long query should use FTS: %q", res.DegradedReason)
	}
	if len(res.Items) != 1 || res.Items[0].ID != idTea {
		t.Fatalf("long query results = %+v", memoryResultIDs(res.Items))
	}
	if res.Items[0].Score <= 0 || strings.TrimSpace(res.Items[0].Snippet) == "" {
		t.Fatalf("long query must fill score/snippet: %+v", res.Items[0])
	}

	// 短词 + 长词混合时必须同时满足（AND 语义）。
	res, err = st.SearchMemoryItems(MemorySearchOptions{Scope: scope, Query: "奶茶 奶茶店", Status: MemoryStatusActive, Limit: 10})
	if err != nil || len(res.Items) != 1 || res.Items[0].ID != idShop {
		t.Fatalf("mixed query = %+v err=%v", memoryResultIDs(res.Items), err)
	}

	// 短词打分：词频更高且带 tag 命中的条目排前。
	heavy := saveMemoryFixture(t, st, MemoryItemRecord{Scope: scope, Kind: MemoryKindFact, Content: "咖啡 咖啡 咖啡", Tags: []string{"咖啡"}, Strength: 0.5, Status: MemoryStatusActive})
	light := saveMemoryFixture(t, st, MemoryItemRecord{Scope: scope, Kind: MemoryKindFact, Content: "喜欢咖啡", Tags: []string{}, Strength: 1, Status: MemoryStatusActive})
	res, err = st.SearchMemoryItems(MemorySearchOptions{Scope: scope, Query: "咖啡", Status: MemoryStatusActive, Limit: 10})
	if err != nil || len(res.Items) != 2 || res.Items[0].ID != heavy || res.Items[1].ID != light {
		t.Fatalf("short-term ranking = %+v err=%v", memoryResultIDs(res.Items), err)
	}
}

func TestSearchMemoryItemsTagsAndEnglishCaseInsensitive(t *testing.T) {
	st := openTestStore(t)
	scope := "qq:group:200"
	idCoffee := saveMemoryFixture(t, st, MemoryItemRecord{Scope: scope, Kind: MemoryKindPreference, Content: "Alice prefers oat milk", Tags: []string{"coffee", "morning"}, Status: MemoryStatusActive})
	idTea := saveMemoryFixture(t, st, MemoryItemRecord{Scope: scope, Kind: MemoryKindPreference, Content: "Bob drinks tea", Tags: []string{"coffee"}, Status: MemoryStatusActive})
	idTag := saveMemoryFixture(t, st, MemoryItemRecord{Scope: scope, Kind: MemoryKindFact, Content: "只写在标签里的词", Tags: []string{"猫粮"}, Status: MemoryStatusActive})

	// 英文长词命中标签列（FTS 同时索引 content 与 tags）。
	res, err := st.SearchMemoryItems(MemorySearchOptions{Scope: scope, Query: "coffee", Status: MemoryStatusActive, Limit: 10})
	if err != nil || len(res.Items) != 2 || !containsMemoryID(res.Items, idCoffee) || !containsMemoryID(res.Items, idTea) {
		t.Fatalf("tag query = %+v err=%v", memoryResultIDs(res.Items), err)
	}
	// trigram 默认对 ASCII 大小写不敏感。
	for _, q := range []string{"oat", "OAT", "Oat"} {
		res, err = st.SearchMemoryItems(MemorySearchOptions{Scope: scope, Query: q, Status: MemoryStatusActive, Limit: 10})
		if err != nil || len(res.Items) != 1 || res.Items[0].ID != idCoffee {
			t.Fatalf("case-insensitive english query %q = %+v err=%v", q, memoryResultIDs(res.Items), err)
		}
	}
	// 中文短词（2 rune）通过 LIKE 命中 tags 列。
	res, err = st.SearchMemoryItems(MemorySearchOptions{Scope: scope, Query: "猫粮", Status: MemoryStatusActive, Limit: 10})
	if err != nil || len(res.Items) != 1 || res.Items[0].ID != idTag {
		t.Fatalf("short tag query = %+v err=%v", memoryResultIDs(res.Items), err)
	}

	// 空结果不是错误，也不应标记降级。
	res, err = st.SearchMemoryItems(MemorySearchOptions{Scope: scope, Query: "zzzz", Status: MemoryStatusActive, Limit: 10})
	if err != nil || res.Degraded || len(res.Items) != 0 {
		t.Fatalf("empty result = %+v err=%v degraded=%v", memoryResultIDs(res.Items), err, res.Degraded)
	}
}

func TestSearchMemoryItemsHardFiltersPrecedeRanking(t *testing.T) {
	st := openTestStore(t)
	scopeA, scopeB := "qq:group:10", "qq:group:20"
	t0 := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	t1 := t0.Add(24 * time.Hour)
	t2 := t0.Add(48 * time.Hour)
	word := "记忆过滤验证"

	idActive := saveMemoryFixture(t, st, MemoryItemRecord{Scope: scopeA, Kind: MemoryKindFact, Content: word + " 活跃条目", Status: MemoryStatusActive, ObservedAt: t0, CreatedAt: t0, Strength: 1})
	idArchived := saveMemoryFixture(t, st, MemoryItemRecord{Scope: scopeA, Kind: MemoryKindFact, Content: word + " 归档条目", Status: MemoryStatusArchived, ObservedAt: t1, CreatedAt: t1, Strength: 1})
	idSuperseded := saveMemoryFixture(t, st, MemoryItemRecord{Scope: scopeA, Kind: MemoryKindPreference, Content: word + " 被替代条目", Status: MemoryStatusSuperseded, ObservedAt: t1, CreatedAt: t1, Strength: 1})
	idDeleted := saveMemoryFixture(t, st, MemoryItemRecord{Scope: scopeA, Kind: MemoryKindEpisode, Content: word + " 已删除条目", Status: MemoryStatusDeleted, ObservedAt: t2, CreatedAt: t2, Strength: 1})
	idOther := saveMemoryFixture(t, st, MemoryItemRecord{Scope: scopeB, Kind: MemoryKindFact, Content: word + " 其他会话", Status: MemoryStatusActive, ObservedAt: t1, CreatedAt: t1, Strength: 1})

	// 显式 active：只能看到当前 scope 的 active 条目。
	res, err := st.SearchMemoryItems(MemorySearchOptions{Scope: scopeA, Query: word, Status: MemoryStatusActive, Limit: 10})
	if err != nil || len(res.Items) != 1 || res.Items[0].ID != idActive {
		t.Fatalf("active filter = %+v err=%v", memoryResultIDs(res.Items), err)
	}

	// 按状态显式查询归档 / 被替代。
	res, err = st.SearchMemoryItems(MemorySearchOptions{Scope: scopeA, Query: word, Status: MemoryStatusArchived, Limit: 10})
	if err != nil || len(res.Items) != 1 || res.Items[0].ID != idArchived {
		t.Fatalf("archived filter = %+v err=%v", memoryResultIDs(res.Items), err)
	}
	res, err = st.SearchMemoryItems(MemorySearchOptions{Scope: scopeA, Query: word, Status: MemoryStatusSuperseded, Kind: MemoryKindPreference, Limit: 10})
	if err != nil || len(res.Items) != 1 || res.Items[0].ID != idSuperseded {
		t.Fatalf("superseded+kind filter = %+v err=%v", memoryResultIDs(res.Items), err)
	}

	// status 为空表示不限制状态，但 scope 仍是硬过滤。
	res, err = st.SearchMemoryItems(MemorySearchOptions{Scope: scopeA, Query: word, Limit: 10})
	if err != nil || len(res.Items) != 4 {
		t.Fatalf("all statuses in scope = %+v err=%v", memoryResultIDs(res.Items), err)
	}
	// 空 scope 的管理查询才跨会话。
	res, err = st.SearchMemoryItems(MemorySearchOptions{Query: word, Limit: 10})
	if err != nil || len(res.Items) != 5 || !containsMemoryID(res.Items, idOther) {
		t.Fatalf("cross-scope admin query = %+v err=%v", memoryResultIDs(res.Items), err)
	}

	// 时间范围在排序之前生效：since/until 命中 observed_at（UTC 定宽格式）。
	res, err = st.SearchMemoryItems(MemorySearchOptions{Scope: scopeA, Query: word, Since: t1, Until: t1, Limit: 10})
	if err != nil || len(res.Items) != 2 || !containsMemoryID(res.Items, idArchived) || !containsMemoryID(res.Items, idSuperseded) {
		t.Fatalf("time range filter = %+v err=%v", memoryResultIDs(res.Items), err)
	}
	res, err = st.SearchMemoryItems(MemorySearchOptions{Scope: scopeA, Query: word, Since: t2, Limit: 10})
	if err != nil || len(res.Items) != 1 || res.Items[0].ID != idDeleted {
		t.Fatalf("since filter = %+v err=%v", memoryResultIDs(res.Items), err)
	}
	res, err = st.SearchMemoryItems(MemorySearchOptions{Scope: scopeA, Query: word, Until: t0, Limit: 10})
	if err != nil || len(res.Items) != 1 || res.Items[0].ID != idActive {
		t.Fatalf("until filter = %+v err=%v", memoryResultIDs(res.Items), err)
	}

	// FindMemoryItems 固定 active + 空 scope 无结果；Review 查询跨 scope、不过滤状态。
	found, err := st.FindMemoryItems(scopeA, word, "", 10)
	if err != nil || len(found) != 1 || found[0].ID != idActive {
		t.Fatalf("FindMemoryItems = %+v err=%v", memoryResultIDs(found), err)
	}
	if found, err := st.FindMemoryItems("", word, "", 10); err != nil || len(found) != 0 {
		t.Fatalf("FindMemoryItems empty scope must not match: %+v err=%v", memoryResultIDs(found), err)
	}
	review, err := st.FindMemoryItemsForReview("", word, "", 10)
	if err != nil || len(review) != 5 {
		t.Fatalf("FindMemoryItemsForReview = %+v err=%v", memoryResultIDs(review), err)
	}
}

func TestSearchMemoryItemsRejectsInvalidFilters(t *testing.T) {
	st := openTestStore(t)
	scope := "qq:group:1"
	t1 := time.Date(2026, 1, 2, 0, 0, 0, 0, time.UTC)
	t0 := t1.Add(-time.Hour)
	saveMemoryFixture(t, st, MemoryItemRecord{Scope: scope, Kind: MemoryKindFact, Content: "合法过滤条目", Status: MemoryStatusActive})
	saveMemoryFixture(t, st, MemoryItemRecord{Scope: scope, Kind: MemoryKindPreference, Content: "合法偏好条目", Status: MemoryStatusActive})

	cases := []struct {
		name string
		opts MemorySearchOptions
	}{
		{"scope control char", MemorySearchOptions{Scope: "qq:\x00:1", Query: "合法"}},
		{"scope too long", MemorySearchOptions{Scope: strings.Repeat("a", 257), Query: "合法"}},
		{"kind not canonical", MemorySearchOptions{Scope: scope, Kind: "skill", Query: "合法"}},
		{"status unknown", MemorySearchOptions{Scope: scope, Status: "frozen", Query: "合法"}},
		{"inverted time range", MemorySearchOptions{Scope: scope, Since: t1, Until: t0, Query: "合法"}},
		{"query too long", MemorySearchOptions{Scope: scope, Query: strings.Repeat("长", 513)}},
		{"query control char", MemorySearchOptions{Scope: scope, Query: "合法\x01条目"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := st.SearchMemoryItems(tc.opts); err == nil {
				t.Fatalf("expected error for %+v", tc.opts)
			}
		})
	}

	// 读取兼容：旧别名归一为规范 kind，不拒绝历史检索。
	res, err := st.SearchMemoryItems(MemorySearchOptions{Scope: scope, Query: "合法", Kind: "knowledge", Status: MemoryStatusActive, Limit: 10})
	if err != nil || len(res.Items) != 1 || res.Items[0].Kind != MemoryKindFact {
		t.Fatalf("legacy kind alias read = %+v err=%v", res.Items, err)
	}
	res, err = st.SearchMemoryItems(MemorySearchOptions{Scope: scope, Query: "合法", Kind: "pref", Status: MemoryStatusActive, Limit: 10})
	if err != nil || len(res.Items) != 1 || res.Items[0].Kind != MemoryKindPreference {
		t.Fatalf("legacy pref alias read = %+v err=%v", res.Items, err)
	}
}

func TestSearchMemoryItemsTreatsQueryTextAsLiteral(t *testing.T) {
	st := openTestStore(t)
	scope := "qq:group:1"
	saveMemoryFixture(t, st, MemoryItemRecord{Scope: scope, Kind: MemoryKindFact, Content: "foo bar baz", Status: MemoryStatusActive})
	saveMemoryFixture(t, st, MemoryItemRecord{Scope: scope, Kind: MemoryKindFact, Content: "安全规则不能被忽略", Status: MemoryStatusActive})
	saveMemoryFixture(t, st, MemoryItemRecord{Scope: scope, Kind: MemoryKindFact, Content: "100% pure", Status: MemoryStatusActive})
	saveMemoryFixture(t, st, MemoryItemRecord{Scope: scope, Kind: MemoryKindFact, Content: "under_score", Status: MemoryStatusActive})

	// FTS 运算符与语法字符必须被当作普通短语，不能改写查询语义或报语法错误。
	for _, q := range []string{
		"foo OR bar",
		"foo AND baz",
		"foo*",
		"NEAR(foo bar)",
		`"foo bar"`,
		"foo NOT baz",
		"(" + "))",
	} {
		res, err := st.SearchMemoryItems(MemorySearchOptions{Scope: scope, Query: q, Status: MemoryStatusActive, Limit: 10})
		if err != nil {
			t.Fatalf("query %q must not be a syntax error: %v", q, err)
		}
		if len(res.Items) != 0 {
			t.Fatalf("query %q was interpreted as FTS syntax and matched %+v", q, memoryResultIDs(res.Items))
		}
	}

	// 确认普通词仍然可检索，上面得到的空结果是字面量语义而不是索引坏了。
	res, err := st.SearchMemoryItems(MemorySearchOptions{Scope: scope, Query: "foo", Status: MemoryStatusActive, Limit: 10})
	if err != nil || len(res.Items) != 1 {
		t.Fatalf("plain foo query = %+v err=%v", memoryResultIDs(res.Items), err)
	}

	// LIKE 通配符 % 与 _ 也必须按字面量转义，不能把查询变成全表匹配。
	res, err = st.SearchMemoryItems(MemorySearchOptions{Scope: scope, Query: "%", Status: MemoryStatusActive, Limit: 10})
	if err != nil || len(res.Items) != 1 || res.Items[0].Content != "100% pure" {
		t.Fatalf("percent literal query = %+v err=%v", memoryResultIDs(res.Items), err)
	}
	res, err = st.SearchMemoryItems(MemorySearchOptions{Scope: scope, Query: "0%", Status: MemoryStatusActive, Limit: 10})
	if err != nil || len(res.Items) != 1 || res.Items[0].Content != "100% pure" {
		t.Fatalf("percent suffix query = %+v err=%v", memoryResultIDs(res.Items), err)
	}
	res, err = st.SearchMemoryItems(MemorySearchOptions{Scope: scope, Query: "_", Status: MemoryStatusActive, Limit: 10})
	if err != nil || len(res.Items) != 1 || res.Items[0].Content != "under_score" {
		t.Fatalf("underscore literal query = %+v err=%v", memoryResultIDs(res.Items), err)
	}
}

func TestSearchMemoryItemsDegradedFallbackAndRebuild(t *testing.T) {
	st := openTestStore(t)
	scope := "qq:group:1"
	id := saveMemoryFixture(t, st, MemoryItemRecord{Scope: scope, Kind: MemoryKindFact, Content: "记忆索引降级验证", Tags: []string{"索引"}, Status: MemoryStatusActive})

	for _, stmt := range []string{
		`DROP TRIGGER IF EXISTS memory_items_fts_ai`,
		`DROP TRIGGER IF EXISTS memory_items_fts_ad`,
		`DROP TRIGGER IF EXISTS memory_items_fts_au`,
		`DROP TABLE IF EXISTS memory_items_fts`,
	} {
		if _, err := st.db.Exec(stmt); err != nil {
			t.Fatalf("drop fts (%s): %v", stmt, err)
		}
	}

	// 索引缺失时显式标记降级并回退 LIKE，而不是静默返回空结果。
	res, err := st.SearchMemoryItems(MemorySearchOptions{Scope: scope, Query: "记忆索引降级验证", Status: MemoryStatusActive, Limit: 5})
	if err != nil {
		t.Fatalf("degraded search: %v", err)
	}
	if !res.Degraded || strings.TrimSpace(res.DegradedReason) == "" {
		t.Fatalf("missing FTS must be reported degraded: %+v", res)
	}
	if len(res.Items) != 1 || res.Items[0].ID != id {
		t.Fatalf("degraded LIKE fallback = %+v", memoryResultIDs(res.Items))
	}

	if err := st.RebuildMemoryItemFTS(); err != nil {
		t.Fatalf("rebuild FTS: %v", err)
	}
	res, err = st.SearchMemoryItems(MemorySearchOptions{Scope: scope, Query: "记忆索引降级验证", Status: MemoryStatusActive, Limit: 5})
	if err != nil || res.Degraded || len(res.Items) != 1 || res.Items[0].ID != id {
		t.Fatalf("after rebuild = %+v err=%v degraded=%v", memoryResultIDs(res.Items), err, res.Degraded)
	}

	// 重建后的触发器必须继续同步新写入与删除。
	id2 := saveMemoryFixture(t, st, MemoryItemRecord{Scope: scope, Kind: MemoryKindFact, Content: "重建之后新写入的索引条目", Status: MemoryStatusActive})
	res, err = st.SearchMemoryItems(MemorySearchOptions{Scope: scope, Query: "重建之后新写入", Status: MemoryStatusActive, Limit: 5})
	if err != nil || res.Degraded || len(res.Items) != 1 || res.Items[0].ID != id2 {
		t.Fatalf("post-rebuild insert sync = %+v err=%v degraded=%v", memoryResultIDs(res.Items), err, res.Degraded)
	}
	if err := st.DeleteMemoryItem(id2); err != nil {
		t.Fatalf("delete: %v", err)
	}
	res, err = st.SearchMemoryItems(MemorySearchOptions{Scope: scope, Query: "重建之后新写入", Status: MemoryStatusActive, Limit: 5})
	if err != nil || len(res.Items) != 0 {
		t.Fatalf("delete trigger did not sync FTS: %+v err=%v", memoryResultIDs(res.Items), err)
	}
}

func TestSearchMemoryItemsReturnsProvenanceScoreSnippetAndLimit(t *testing.T) {
	st := openTestStore(t)
	scope := "qq:group:1"
	observed := time.Date(2026, 3, 1, 8, 0, 0, 0, time.UTC)
	updated := observed.Add(time.Hour)
	id := saveMemoryFixture(t, st, MemoryItemRecord{
		Scope: scope, Kind: MemoryKindPreference, Content: "小明最喜欢的饮料是奶茶", Tags: []string{"奶茶"},
		Source: "chat", Confidence: 0.9, Strength: 1.2,
		Status: MemoryStatusActive, SourceEventID: "evt-42", SourceMessageSeq: 42, WriteSource: "explicit",
		CreatedAt: observed, ObservedAt: observed, UpdatedAt: updated,
	})

	res, err := st.SearchMemoryItems(MemorySearchOptions{Scope: scope, Query: "奶茶", Status: MemoryStatusActive, Limit: 5})
	if err != nil || len(res.Items) != 1 {
		t.Fatalf("short search = %+v err=%v", memoryResultIDs(res.Items), err)
	}
	item := res.Items[0]
	if item.ID != id || item.Status != MemoryStatusActive || item.SourceEventID != "evt-42" || item.SourceMessageSeq != 42 || item.WriteSource != "explicit" {
		t.Fatalf("provenance fields = %+v", item)
	}
	if !item.ObservedAt.Equal(observed) || !item.UpdatedAt.Equal(updated) || !item.CreatedAt.Equal(observed) {
		t.Fatalf("time fields = observed:%v updated:%v created:%v", item.ObservedAt, item.UpdatedAt, item.CreatedAt)
	}
	if item.Score <= 0 || !strings.Contains(item.Snippet, "[奶茶]") {
		t.Fatalf("score/snippet = %v %q", item.Score, item.Snippet)
	}

	// FTS 长词路径同样返回正分数与截断片段。
	res, err = st.SearchMemoryItems(MemorySearchOptions{Scope: scope, Query: "最喜欢的饮料", Status: MemoryStatusActive, Limit: 5})
	if err != nil || len(res.Items) != 1 {
		t.Fatalf("long search = %+v err=%v", memoryResultIDs(res.Items), err)
	}
	if res.Items[0].Score <= 0 || strings.TrimSpace(res.Items[0].Snippet) == "" || res.Items[0].ID != id {
		t.Fatalf("fts score/snippet = %+v", res.Items[0])
	}

	// 默认 limit=5，显式 limit 生效。
	for i := 0; i < 6; i++ {
		saveMemoryFixture(t, st, MemoryItemRecord{Scope: scope, Kind: MemoryKindFact, Content: "批量记忆条目" + strings.Repeat("甲", i+1), Status: MemoryStatusActive, Strength: 1})
	}
	res, err = st.SearchMemoryItems(MemorySearchOptions{Scope: scope, Query: "批量", Status: MemoryStatusActive})
	if err != nil || len(res.Items) != 5 {
		t.Fatalf("default limit = %d err=%v", len(res.Items), err)
	}
	res, err = st.SearchMemoryItems(MemorySearchOptions{Scope: scope, Query: "批量", Status: MemoryStatusActive, Limit: 2})
	if err != nil || len(res.Items) != 2 {
		t.Fatalf("explicit limit = %d err=%v", len(res.Items), err)
	}
}

func createLegacyV7DB(t *testing.T, dsn string) {
	t.Helper()
	db, err := sql.Open("sqlite", "file:"+dsn)
	if err != nil {
		t.Fatalf("open raw v7 db: %v", err)
	}
	defer func() { _ = db.Close() }()
	stmts := []string{
		`CREATE TABLE schema_version (version INTEGER NOT NULL)`,
		`INSERT INTO schema_version (version) VALUES (1),(2),(3),(4),(5),(6),(7)`,
	}
	stmts = append(stmts, v5SchemaStatements()...)
	stmts = append(stmts, v6SchemaStatements()...)
	stmts = append(stmts, v7SchemaStatements()...)
	stmts = append(stmts,
		`INSERT INTO memory_items (id, scope, kind, content, tags, source, created_at) VALUES
			('m_fact', 'qq:group:1', 'fact', '旧事实条目可检索', '[]', 'chat', '2025-01-01 00:00:00 +0000 UTC'),
			('m_pref', 'qq:group:1', 'pref', '旧偏好条目', '[]', '', '2025-01-02 00:00:00 +0000 UTC'),
			('m_rel', 'qq:group:1', 'relationship', '旧关系条目', '[]', '', '2025-01-03 00:00:00 +0000 UTC'),
			('m_expr', 'qq:group:1', 'expression', '旧表达条目', '[]', '', '2025-01-04 00:00:00 +0000 UTC'),
			('m_unknown', 'qq:group:1', 'weird_kind', '未知类型条目', '[]', '', '2025-01-05 00:00:00 +0000 UTC')`,
		`INSERT INTO learning_items (id, scope, kind, title, content, confidence, status, created_at) VALUES
			('l_fact', 'qq:group:1', 'fact', '旧学习事实', '从学习迁入的记忆事实', 0.8, 'active', '2025-01-06 00:00:00 +0000 UTC'),
			('l_jargon', 'qq:group:1', 'jargon', '黑话', '开盒', 0.7, 'active', '2025-01-07 00:00:00 +0000 UTC')`,
	)
	for _, stmt := range stmts {
		if _, err := db.Exec(stmt); err != nil {
			t.Fatalf("setup v7 db: %v", err)
		}
	}
}

func TestMigrationV7ToV8NormalizesKindsBackfillsFTSAndPreventsDualWrite(t *testing.T) {
	dsn := filepath.Join(t.TempDir(), "v7.db")
	createLegacyV7DB(t, dsn)

	st, err := Open(config.StoreConfig{Driver: "sqlite", DSN: dsn})
	if err != nil {
		t.Fatalf("migrate v7 to v8: %v", err)
	}
	defer func() { _ = st.Close() }()

	if report := st.Report(t.Context()); report.Details["schema_version"] != 9 {
		t.Fatalf("schema version = %+v", report.Details)
	}

	memories, err := st.ListAllMemoryItems("qq:group:1")
	if err != nil {
		t.Fatalf("list migrated memories: %v", err)
	}
	byID := make(map[string]MemoryItemRecord, len(memories))
	for _, m := range memories {
		byID[m.ID] = m
	}
	if len(memories) != 5 {
		t.Fatalf("migrated memory count = %d: %+v", len(memories), memoryResultIDs(memories))
	}
	if m := byID["m_fact"]; m.Kind != MemoryKindFact || m.Status != MemoryStatusActive || m.WriteSource != "legacy:chat" || m.SourceEventID != "" || m.SourceMessageSeq != 0 || m.ObservedAt.IsZero() || m.UpdatedAt.IsZero() {
		t.Fatalf("legacy fact provenance = %+v", m)
	}
	if m := byID["m_pref"]; m.Kind != MemoryKindPreference || m.Status != MemoryStatusActive || m.WriteSource != "legacy" {
		t.Fatalf("legacy pref normalized = %+v", m)
	}
	if m := byID["m_rel"]; m.Kind != MemoryKindProfile || m.Status != MemoryStatusActive {
		t.Fatalf("legacy relationship normalized = %+v", m)
	}
	if m := byID["m_unknown"]; m.Kind != MemoryKindEpisode || m.Status != MemoryStatusArchived || m.WriteSource != "migration.v8.unknown_kind" {
		t.Fatalf("unknown kind archived = %+v", m)
	}
	if _, ok := byID["m_expr"]; ok {
		t.Fatalf("expression should have moved out of memory_items: %+v", byID["m_expr"])
	}
	if _, ok := byID["mem_legacy_l_fact"]; !ok {
		t.Fatalf("learning fact not migrated into memory: %+v", memoryResultIDs(memories))
	} else if m := byID["mem_legacy_l_fact"]; m.Kind != MemoryKindFact || m.Status != MemoryStatusActive || m.WriteSource != "migration.v8.learning" || m.Content != "从学习迁入的记忆事实" {
		t.Fatalf("migrated learning fact = %+v", m)
	}

	learning, err := st.ListLearningItems("qq:group:1", "", 20)
	if err != nil {
		t.Fatalf("list migrated learning: %v", err)
	}
	learningKinds := map[string]string{}
	for _, l := range learning {
		learningKinds[l.ID] = l.Kind
	}
	if learningKinds["l_jargon"] != "jargon" {
		t.Fatalf("learning jargon lost: %+v", learning)
	}
	if _, ok := learningKinds["l_fact"]; ok {
		t.Fatalf("learning fact must not stay dual-active: %+v", learning)
	}
	if learningKinds["learn_legacy_m_expr"] != "expression" {
		t.Fatalf("memory expression not migrated into learning: %+v", learningKinds)
	}

	// 迁移时回填的 FTS 索引必须立即可搜；未知类型归档后不进入默认 active 召回。
	res, err := st.SearchMemoryItems(MemorySearchOptions{Scope: "qq:group:1", Query: "旧事实条目", Status: MemoryStatusActive, Limit: 5})
	if err != nil || res.Degraded || len(res.Items) != 1 || res.Items[0].ID != "m_fact" {
		t.Fatalf("backfilled FTS search = %+v err=%v degraded=%v", memoryResultIDs(res.Items), err, res.Degraded)
	}
	res, err = st.SearchMemoryItems(MemorySearchOptions{Scope: "qq:group:1", Query: "从学习迁入的记忆事实", Status: MemoryStatusActive, Limit: 5})
	if err != nil || res.Degraded || len(res.Items) != 1 || res.Items[0].ID != "mem_legacy_l_fact" {
		t.Fatalf("migrated learning fact FTS = %+v err=%v degraded=%v", memoryResultIDs(res.Items), err, res.Degraded)
	}
	res, err = st.SearchMemoryItems(MemorySearchOptions{Scope: "qq:group:1", Query: "未知类型条目", Status: MemoryStatusActive, Limit: 5})
	if err != nil || len(res.Items) != 0 {
		t.Fatalf("archived unknown kind must not surface as active: %+v err=%v", memoryResultIDs(res.Items), err)
	}
	res, err = st.SearchMemoryItems(MemorySearchOptions{Scope: "qq:group:1", Query: "未知类型条目", Status: MemoryStatusArchived, Limit: 5})
	if err != nil || len(res.Items) != 1 || res.Items[0].ID != "m_unknown" {
		t.Fatalf("archived unknown kind should remain queryable: %+v err=%v", memoryResultIDs(res.Items), err)
	}
}
