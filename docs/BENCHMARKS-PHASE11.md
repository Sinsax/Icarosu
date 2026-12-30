# Phase 11 性能基准基线

> 目的：为 Phase 6–11 的认知热路径建立可复现基线，并给出绝对上限与相对退化阈值。基准不计入常规 `go test` 门禁；发布前使用下列命令复测并记录主机环境。

## 复测命令

```bash
GOCACHE=/tmp/icarosu-gocache go test \
  ./internal/store ./internal/plugins/memory/tiered ./internal/plugins/drive/attention \
  -run '^$' -bench 'BenchmarkPhase11' -benchmem -count=3
```

## 本轮环境

- CPU：AMD Ryzen 7 9700X 8-Core
- OS/架构：linux/amd64
- Go：go1.27.5-X:nodwarf5
- SQLite：modernc.org/sqlite v1.56.0（纯 Go，无 CGO）
- 数据规模：FTS 基准预置 1,000 条同 scope memory；摘要队列 24 条 pending；召回 token 预算输入 20 条；attention 使用确定性随机种子

## 实测结果（3 轮中位数）

| 基准 | 场景 | 实测中位数 | 内存/分配 | 绝对上限建议 | 相对退化阈值 |
|---|---|---:|---:|---:|---|
| `BenchmarkPhase11FTSRecallCore` | 1,000 条 scope 内 FTS5/BM25 召回（limit 5） | ~34.7 ms/op | ~25 KB / 433 allocs | <= 100 ms | 超过本轮基线 2× 需调查 |
| `BenchmarkPhase11FTSRecallDiagnostic` | 同上 + 有界诊断扫描（最多 200 行/100 候选） | ~37.7 ms/op | ~457 KB / 9,963 allocs | <= 120 ms | 超过本轮基线 2× 需调查 |
| `BenchmarkPhase11SummaryQueue` | 24 条 pending 选批 + 结构化摘要输入编码 | ~0.359 ms/op | ~410 KB / 436 allocs | <= 2 ms | 超过本轮基线 2× 需调查 |
| `BenchmarkPhase11RecallTokenTruncation` | 20 条候选按 recall token 软预算截断 | ~1.02 µs/op | ~8 KB / 1 alloc | <= 50 µs | 超过本轮基线 3× 需调查 |
| `BenchmarkPhase11AttentionShadowDecision` | 群聊软判定 shadow 路径 | ~1.17 µs/op | ~2.2 KB / 31 allocs | <= 20 µs | 超过本轮基线 3× 需调查 |
| `BenchmarkPhase11AttentionActiveDecision` | 群聊软判定 active 策略/预算路径 | ~0.99 µs/op | ~2.1 KB / 26 allocs | <= 20 µs | 超过本轮基线 3× 需调查 |

## 解读与退化边界

- **FTS 主路径**是纯 Go SQLite + trigram FTS 的稀疏基线；本机 1,000 条规模约 35 ms，诊断额外查询约占 3 ms（约 +8.7% 时间），主要分配来自有界诊断候选和 SQLite 驱动对象，候选输出仍硬限制为 100 条。
- **摘要队列**仅做选批与输入 JSON 编码，不包含真实 LLM 网络耗时；0.36 ms/op 表明摘要触发前的本地准备不是瓶颈。真实模型耗时取决于 provider 延迟，受超时/退避/重试上限约束。
- **召回 token 截断与 attention 策略**均在微秒级；attention active 的确定性策略计算不含 LLM/IO，shadow 略高来自虚拟状态与快照字段填充。
- 独立复核复测在同一主机上观察到 FTS core/diagnostic 约 36.7/40.2 ms/op、summary queue 0.36 ms/op、recall token truncation 1.08 µs/op、attention shadow/active 1.17/1.01 µs/op；波动均在记录阈值内。
- **绝对上限**用于防止明显退化；**相对阈值**用于同一主机/同一数据规模下的版本对比。若突破阈值，应先检查候选诊断扫描行数、FTS 健康/降级路径、分配增长与 SQLite 驱动版本，再决定是否调整实现，不引入向量库或图数据库作为替代。
- 以上为单机内存/本地 SQLite 基准；真实外部群聊吞吐、真实 LLM 延迟与跨机器差异尚未执行，发布说明中必须保留这一边界。
