package store

import (
	"fmt"
	"strings"
	"testing"
	"time"
)

func TestSearchMemoryItemsLikeScoresBeforeLimitBeyondOneThousandRows(t *testing.T) {
	st := openTestStore(t)
	scope := "qq:group:like-ranking"
	created := dbTimeValue(time.Date(2025, 8, 1, 0, 0, 0, 0, time.UTC))

	tx, err := st.db.Begin()
	if err != nil {
		t.Fatalf("begin like ranking fixture: %v", err)
	}
	insert := func(id, content, tags string, strength float64) {
		t.Helper()
		if _, err := tx.Exec(`INSERT INTO memory_items
			(id, scope, kind, content, tags, source, confidence, strength,
			 use_count, success_count, failure_count, emotional_salience, created_at)
			VALUES (?, ?, ?, ?, ?, 'test', 0.8, ?, 0, 0, 0, 0, ?)`,
			id, scope, MemoryKindFact, content, tags, strength, created); err != nil {
			t.Fatalf("insert like ranking fixture %s: %v", id, err)
		}
	}
	// 1000 条单次命中、满 strength 的条目超过旧实现 1000 行预取上限；
	// 目标条目必须依靠 SQL 词频排序在 LIMIT 之前胜出。
	for i := 0; i < 1000; i++ {
		insert(fmt.Sprintf("like_filler_%04d", i), fmt.Sprintf("奶条目%04d", i), "[]", 1.0)
	}
	insert("like_content_heavy", strings.Repeat("奶", 10)+"低强度正文高频", "[]", 0.1)
	tagRepeat := make([]string, 20)
	for i := range tagRepeat {
		tagRepeat[i] = "奶"
	}
	tagJSON := `["` + strings.Join(tagRepeat, `","`) + `"]`
	insert("like_tag_heavy", "奶低强度标签高频", tagJSON, 0.05)
	if err := tx.Commit(); err != nil {
		t.Fatalf("commit like ranking fixture: %v", err)
	}

	res, err := st.SearchMemoryItems(MemorySearchOptions{
		Scope:  scope,
		Query:  "奶",
		Status: MemoryStatusActive,
		Limit:  1,
	})
	if err != nil {
		t.Fatalf("short LIKE search: %v", err)
	}
	if res.Degraded {
		t.Fatalf("short-term LIKE path must not report degraded: %q", res.DegradedReason)
	}
	if len(res.Items) != 1 || res.Items[0].ID != "like_tag_heavy" {
		t.Fatalf("LIMIT 1 across >1000 rows = %+v, want like_tag_heavy", memoryResultIDs(res.Items))
	}
	if res.Items[0].Score != 11 {
		t.Fatalf("tag-weighted LIKE score = %v, want 11 (1 content + 20*0.5 tags)", res.Items[0].Score)
	}

	res, err = st.SearchMemoryItems(MemorySearchOptions{
		Scope:  scope,
		Query:  "奶",
		Status: MemoryStatusActive,
		Limit:  2,
	})
	if err != nil || len(res.Items) != 2 {
		t.Fatalf("top-two LIKE results = %+v err=%v", memoryResultIDs(res.Items), err)
	}
	if res.Items[0].ID != "like_tag_heavy" || res.Items[1].ID != "like_content_heavy" {
		t.Fatalf("top-two ordering = %+v, want tag-heavy then content-heavy", memoryResultIDs(res.Items))
	}
	if res.Items[1].Score != 10 {
		t.Fatalf("content-frequency LIKE score = %v, want 10", res.Items[1].Score)
	}
}

func TestSearchMemoryItemsLikeMixedTermLengthsAndTagsMatchGoScoreOrdering(t *testing.T) {
	st := openTestStore(t)
	scope := "qq:group:like-mixed-terms"
	idLong := saveMemoryFixture(t, st, MemoryItemRecord{
		Scope: scope, Kind: MemoryKindFact, Content: strings.Repeat("猫", 5) + " 奶茶",
		Tags: []string{"tag"}, Strength: 1, Status: MemoryStatusActive,
	})
	idShort := saveMemoryFixture(t, st, MemoryItemRecord{
		Scope: scope, Kind: MemoryKindFact, Content: "猫 " + strings.Repeat("奶茶", 4),
		Tags: []string{"tag"}, Strength: 1, Status: MemoryStatusActive,
	})
	idTagWeighted := saveMemoryFixture(t, st, MemoryItemRecord{
		Scope: scope, Kind: MemoryKindFact, Content: "猫 奶茶",
		Tags: []string{"猫", "猫", "猫", "猫"}, Strength: 1, Status: MemoryStatusActive,
	})

	res, err := st.SearchMemoryItems(MemorySearchOptions{
		Scope: scope, Query: "猫 奶茶", Status: MemoryStatusActive, Limit: 1,
	})
	if err != nil {
		t.Fatalf("mixed-term LIKE search: %v", err)
	}
	if len(res.Items) != 1 || res.Items[0].ID != idLong || res.Items[0].Score != 6 {
		t.Fatalf("mixed-term LIMIT 1 = %+v (ids=%v), want %s score 6",
			res.Items, memoryResultIDs(res.Items), idLong)
	}

	res, err = st.SearchMemoryItems(MemorySearchOptions{
		Scope: scope, Query: "猫 奶茶", Status: MemoryStatusActive, Limit: 3,
	})
	if err != nil || len(res.Items) != 3 {
		t.Fatalf("mixed-term top three = %+v err=%v", memoryResultIDs(res.Items), err)
	}
	wantIDs := []string{idLong, idShort, idTagWeighted}
	wantScores := []float64{6, 5, 4}
	rawTags := map[string]string{
		idLong:        `["tag"]`,
		idShort:       `["tag"]`,
		idTagWeighted: `["猫","猫","猫","猫"]`,
	}
	terms := strings.Fields("猫 奶茶")
	for i, item := range res.Items {
		if item.ID != wantIDs[i] || item.Score != wantScores[i] {
			t.Fatalf("mixed-term result[%d] = id:%s score:%v, want id:%s score:%v",
				i, item.ID, item.Score, wantIDs[i], wantScores[i])
		}
		if got := scoreLikeMemory(item.Content, rawTags[item.ID], terms); item.Score != got {
			t.Fatalf("SQL/Go mixed-term score mismatch for %s: SQL=%v Go=%v", item.ID, item.Score, got)
		}
	}
}

func TestSearchMemoryItemsLikeASCIICaseAndRawTagsParity(t *testing.T) {
	st := openTestStore(t)
	scope := "qq:group:like-ascii-case"
	idTagHeavy := saveMemoryFixture(t, st, MemoryItemRecord{
		Scope: scope, Kind: MemoryKindFact, Content: "AB CD",
		Tags: []string{"ab", "CD", "ab"}, Strength: 1, Status: MemoryStatusActive,
	})
	idContentHeavy := saveMemoryFixture(t, st, MemoryItemRecord{
		Scope: scope, Kind: MemoryKindFact, Content: "ab ab cd",
		Tags: []string{"tag"}, Strength: 1, Status: MemoryStatusActive,
	})

	res, err := st.SearchMemoryItems(MemorySearchOptions{
		Scope: scope, Query: "ab cd", Status: MemoryStatusActive, Limit: 2,
	})
	if err != nil || len(res.Items) != 2 {
		t.Fatalf("ASCII case LIKE search = %+v err=%v", memoryResultIDs(res.Items), err)
	}
	wantIDs := []string{idTagHeavy, idContentHeavy}
	wantScores := []float64{3.5, 3}
	rawTags := map[string]string{
		idTagHeavy:     `["ab","CD","ab"]`,
		idContentHeavy: `["tag"]`,
	}
	terms := strings.Fields("ab cd")
	for i, item := range res.Items {
		if item.ID != wantIDs[i] || item.Score != wantScores[i] {
			t.Fatalf("ASCII case result[%d] = id:%s score:%v, want id:%s score:%v",
				i, item.ID, item.Score, wantIDs[i], wantScores[i])
		}
		if got := scoreLikeMemory(item.Content, rawTags[item.ID], terms); item.Score != got {
			t.Fatalf("SQL/Go ASCII score mismatch for %s: SQL=%v Go=%v", item.ID, item.Score, got)
		}
	}
}

func TestSearchMemoryItemsLikeUsesSQLiteASCIIOnlyCaseFoldLikeGoScore(t *testing.T) {
	st := openTestStore(t)
	scope := "qq:group:like-unicode-case"
	idUpperPair := saveMemoryFixture(t, st, MemoryItemRecord{
		Scope: scope, Kind: MemoryKindFact, Content: "É É",
		Tags: []string{}, Strength: 1, Status: MemoryStatusActive,
	})
	idLowerHeavy := saveMemoryFixture(t, st, MemoryItemRecord{
		Scope: scope, Kind: MemoryKindFact, Content: "É é é é é é",
		Tags: []string{}, Strength: 1, Status: MemoryStatusActive,
	})

	res, err := st.SearchMemoryItems(MemorySearchOptions{
		Scope: scope, Query: "É", Status: MemoryStatusActive, Limit: 2,
	})
	if err != nil || len(res.Items) != 2 {
		t.Fatalf("Unicode-case LIKE search = %+v err=%v", memoryResultIDs(res.Items), err)
	}
	if res.Items[0].ID != idUpperPair || res.Items[0].Score != 2 ||
		res.Items[1].ID != idLowerHeavy || res.Items[1].Score != 1 {
		t.Fatalf("Unicode-case ranking = %+v, want upper-pair score 2 then lower-heavy score 1", res.Items)
	}
	terms := strings.Fields("É")
	for _, item := range res.Items {
		if got := scoreLikeMemory(item.Content, `[]`, terms); item.Score != got {
			t.Fatalf("SQL/Go Unicode-case score mismatch for %s: SQL=%v Go=%v", item.ID, item.Score, got)
		}
	}
}
