package store

import (
	"fmt"
	"strings"
	"sync"
	"testing"

	"icarosu/internal/config"
)

func phase8FTSFixture(t *testing.T) (*Store, string, string) {
	t.Helper()
	st := openTestStore(t)
	const (
		scope   = "qq:group:phase8-fts"
		content = "数据库索引降级验证条目"
		query   = "索引降级验证"
	)
	id := saveMemoryFixture(t, st, MemoryItemRecord{
		Scope:   scope,
		Kind:    MemoryKindFact,
		Content: content,
		Status:  MemoryStatusActive,
	})
	return st, id, query
}

func assertPhase8FTSSearch(t *testing.T, st *Store, scope, query, wantID string, wantDegraded bool) {
	t.Helper()
	res, err := st.SearchMemoryItems(MemorySearchOptions{
		Scope:  scope,
		Query:  query,
		Status: MemoryStatusActive,
		Limit:  5,
	})
	if err != nil {
		t.Fatalf("SearchMemoryItems: %v", err)
	}
	if res.Degraded != wantDegraded {
		t.Fatalf("Degraded = %v, want %v (reason %q)", res.Degraded, wantDegraded, res.DegradedReason)
	}
	if wantDegraded && strings.TrimSpace(res.DegradedReason) == "" {
		t.Fatal("degraded search must expose a non-empty reason")
	}
	if !wantDegraded && strings.TrimSpace(res.DegradedReason) != "" {
		t.Fatalf("healthy search exposed degraded reason %q", res.DegradedReason)
	}
	if len(res.Items) != 1 || res.Items[0].ID != wantID {
		t.Fatalf("search results = %+v, want [%s]", memoryResultIDs(res.Items), wantID)
	}
	if res.Items[0].Score <= 0 || strings.TrimSpace(res.Items[0].Snippet) == "" {
		t.Fatalf("search result missing score/snippet: %+v", res.Items[0])
	}
}

func TestSearchMemoryItemsDegradesOnIncompatibleFTSObjectsAndRebuilds(t *testing.T) {
	cases := []struct {
		name   string
		break_ func(t *testing.T, st *Store)
	}{
		{
			name: "plain table replaces virtual table",
			break_: func(t *testing.T, st *Store) {
				t.Helper()
				for _, trigger := range []string{"memory_items_fts_ai", "memory_items_fts_ad", "memory_items_fts_au"} {
					mustExecPhase8(t, st, "DROP TRIGGER IF EXISTS "+trigger)
				}
				mustExecPhase8(t, st, "DROP TABLE IF EXISTS memory_items_fts")
				mustExecPhase8(t, st, `CREATE TABLE memory_items_fts (rowid INTEGER PRIMARY KEY, content TEXT, tags TEXT)`)
			},
		},
		{
			name: "wrong FTS columns",
			break_: func(t *testing.T, st *Store) {
				t.Helper()
				for _, trigger := range []string{"memory_items_fts_ai", "memory_items_fts_ad", "memory_items_fts_au"} {
					mustExecPhase8(t, st, "DROP TRIGGER IF EXISTS "+trigger)
				}
				mustExecPhase8(t, st, "DROP TABLE IF EXISTS memory_items_fts")
				mustExecPhase8(t, st, `CREATE VIRTUAL TABLE memory_items_fts USING fts5(content, tokenize='trigram')`)
			},
		},
		{
			name: "wrong FTS tokenizer",
			break_: func(t *testing.T, st *Store) {
				t.Helper()
				for _, trigger := range []string{"memory_items_fts_ai", "memory_items_fts_ad", "memory_items_fts_au"} {
					mustExecPhase8(t, st, "DROP TRIGGER IF EXISTS "+trigger)
				}
				mustExecPhase8(t, st, "DROP TABLE IF EXISTS memory_items_fts")
				mustExecPhase8(t, st, `CREATE VIRTUAL TABLE memory_items_fts USING fts5(content, tags, tokenize='porter')`)
			},
		},
		{
			name: "insert trigger missing",
			break_: func(t *testing.T, st *Store) {
				t.Helper()
				mustExecPhase8(t, st, "DROP TRIGGER memory_items_fts_ai")
			},
		},
		{
			name: "delete trigger missing",
			break_: func(t *testing.T, st *Store) {
				t.Helper()
				mustExecPhase8(t, st, "DROP TRIGGER memory_items_fts_ad")
			},
		},
		{
			name: "update trigger missing",
			break_: func(t *testing.T, st *Store) {
				t.Helper()
				mustExecPhase8(t, st, "DROP TRIGGER memory_items_fts_au")
			},
		},
		{
			name: "insert trigger is noop",
			break_: func(t *testing.T, st *Store) {
				t.Helper()
				mustExecPhase8(t, st, "DROP TRIGGER memory_items_fts_ai")
				mustExecPhase8(t, st, `CREATE TRIGGER memory_items_fts_ai AFTER INSERT ON memory_items BEGIN
					SELECT 1;
				END`)
			},
		},
		{
			name: "update trigger drops index entry",
			break_: func(t *testing.T, st *Store) {
				t.Helper()
				mustExecPhase8(t, st, "DROP TRIGGER memory_items_fts_au")
				mustExecPhase8(t, st, `CREATE TRIGGER memory_items_fts_au AFTER UPDATE OF content, tags ON memory_items BEGIN
					DELETE FROM memory_items_fts WHERE rowid = old.rowid;
				END`)
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			st, id, query := phase8FTSFixture(t)
			tc.break_(t, st)

			assertPhase8FTSSearch(t, st, "qq:group:phase8-fts", query, id, true)
			if err := st.RebuildMemoryItemFTS(); err != nil {
				t.Fatalf("RebuildMemoryItemFTS: %v", err)
			}
			assertPhase8FTSSearch(t, st, "qq:group:phase8-fts", query, id, false)
		})
	}
}

func TestSearchMemoryItemsCorruptedFTSIndexFallsBackAndRecovers(t *testing.T) {
	st, id, query := phase8FTSFixture(t)
	assertPhase8FTSSearch(t, st, "qq:group:phase8-fts", query, id, false)

	// 删除 FTS5 的 shadow data 会保留定义完整但破坏倒排索引；MATCH 必须报告错误并自动降级。
	mustExecPhase8(t, st, "DELETE FROM memory_items_fts_data")
	assertPhase8FTSSearch(t, st, "qq:group:phase8-fts", query, id, true)

	if err := st.RebuildMemoryItemFTS(); err != nil {
		t.Fatalf("RebuildMemoryItemFTS after corruption: %v", err)
	}
	assertPhase8FTSSearch(t, st, "qq:group:phase8-fts", query, id, false)

	// 恢复后的同步触发器必须继续维护索引，不能只恢复一次查询。
	updatedID := saveMemoryFixture(t, st, MemoryItemRecord{
		Scope:   "qq:group:phase8-fts",
		Kind:    MemoryKindFact,
		Content: "重建后新增的索引同步验证条目",
		Status:  MemoryStatusActive,
	})
	assertPhase8FTSSearch(t, st, "qq:group:phase8-fts", "索引同步验证", updatedID, false)
	if err := st.DeleteMemoryItem(updatedID); err != nil {
		t.Fatalf("DeleteMemoryItem: %v", err)
	}
	res, err := st.SearchMemoryItems(MemorySearchOptions{
		Scope:  "qq:group:phase8-fts",
		Query:  "索引同步验证",
		Status: MemoryStatusActive,
		Limit:  5,
	})
	if err != nil {
		t.Fatalf("search after delete: %v", err)
	}
	if res.Degraded || len(res.Items) != 0 {
		t.Fatalf("delete trigger did not stay healthy: %+v", res)
	}
}

func TestSearchMemoryItemsConcurrentRebuildDegradesSafelyAndRecovers(t *testing.T) {
	st, err := Open(config.StoreConfig{
		Driver: "sqlite",
		DSN:    t.TempDir() + "/concurrent-rebuild.db",
	})
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })

	const (
		scope   = "qq:group:phase8-concurrent"
		query   = "唯一目标"
		wantID  = "m_concurrent_00"
		workers = 4
		rounds  = 40
	)
	for i := 0; i < 20; i++ {
		content := fmt.Sprintf("并发重建完整性验证填充条目 %02d", i)
		if i == 0 {
			content = "并发重建完整性验证唯一目标"
		}
		_, err := st.SaveMemoryItem(MemoryItemRecord{
			ID:      fmt.Sprintf("m_concurrent_%02d", i),
			Scope:   scope,
			Kind:    MemoryKindFact,
			Content: content,
			Status:  MemoryStatusActive,
		})
		if err != nil {
			t.Fatalf("seed memory %d: %v", i, err)
		}
	}
	// 从已知的不健康状态开始，确保并发期间实际覆盖“降级 -> 重建 -> 恢复”的转换。
	mustExecPhase8(t, st, "DROP TRIGGER memory_items_fts_au")

	start := make(chan struct{})
	errCh := make(chan error, workers*rounds+rounds+workers*rounds)
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		<-start
		for i := 0; i < rounds; i++ {
			if err := st.RebuildMemoryItemFTS(); err != nil {
				errCh <- fmt.Errorf("rebuild round %d: %w", i, err)
				return
			}
		}
	}()

	for worker := 0; worker < workers; worker++ {
		wg.Add(1)
		go func(worker int) {
			defer wg.Done()
			<-start
			for i := 0; i < rounds; i++ {
				res, err := st.SearchMemoryItems(MemorySearchOptions{
					Scope:  scope,
					Query:  query,
					Status: MemoryStatusActive,
					Limit:  5,
				})
				if err != nil {
					errCh <- fmt.Errorf("search worker %d round %d: %w", worker, i, err)
					return
				}
				if len(res.Items) != 1 || res.Items[0].ID != wantID {
					errCh <- fmt.Errorf("search worker %d round %d lost result: %v degraded=%v reason=%q", worker, i, memoryResultIDs(res.Items), res.Degraded, res.DegradedReason)
					return
				}
				if res.Degraded && strings.TrimSpace(res.DegradedReason) == "" {
					errCh <- fmt.Errorf("search worker %d round %d degraded without reason", worker, i)
					return
				}
			}
		}(worker)
	}
	close(start)
	wg.Wait()
	close(errCh)
	for err := range errCh {
		t.Error(err)
	}

	assertPhase8FTSSearch(t, st, scope, query, wantID, false)
}

func mustExecPhase8(t *testing.T, st *Store, statement string) {
	t.Helper()
	if _, err := st.db.Exec(statement); err != nil {
		t.Fatalf("exec %q: %v", statement, err)
	}
}
