package tiered

import (
	"fmt"
	"strings"
	"testing"

	"icarosu/internal/store"
)

func BenchmarkPhase11SummaryQueue(b *testing.B) {
	prof := Profile{
		RecentMax: 20, RecentTokens: 4000, CompressAfterMessages: 20, CompressAfterTokens: 4000,
		SummaryTokens: 400, PendingMax: 100,
	}
	pending := make([]entry, 0, 24)
	for i := 0; i < 24; i++ {
		pending = append(pending, entry{
			seq: uint64(i + 1), archiveSeq: uint64(i + 1), role: "user", actor: "测试用户",
			text: fmt.Sprintf("第 %d 条摘要队列基准消息：%s", i, strings.Repeat("上下文压缩输入", 6)),
		})
	}
	previous := `{"version":1,"goal":"基准目标","facts":[],"preferences":[],"conclusions":[],"open_questions":[],"tool_state":[]}`
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		batch := selectSummaryBatch(pending, previous, "group", prof)
		_, _, err := buildSummaryMessages(previous, batch, "group", prof)
		if err != nil {
			b.Fatalf("build summary messages: %v", err)
		}
	}
}

func BenchmarkPhase11RecallTokenTruncation(b *testing.B) {
	p := &Plugin{cfg: DefaultConfig()}
	p.cfg.LongTerm.RecallBudgetTokens = 120
	items := make([]store.MemoryItemRecord, 20)
	for i := range items {
		items[i] = store.MemoryItemRecord{
			ID: fmt.Sprintf("mem-%d", i), Kind: store.MemoryKindFact,
			Content: strings.Repeat("记忆", 90) + fmt.Sprintf("-%d", i),
		}
	}
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		out := p.capRecallItemsByBudget(items)
		if len(out) == 0 {
			b.Fatal("token budget dropped every item")
		}
	}
}
