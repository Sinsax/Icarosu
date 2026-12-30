# Phase 11 阶段审查记录：集成、迁移与发布收口

> 配套计划：[PLAN-NEXT.md](PLAN-NEXT.md)。本记录覆盖 Phase 11，并汇总 Phase 6–11 全部完成后的发布收口；各阶段独立记录见 `REVIEW-PHASE6.md` 至 `REVIEW-PHASE10.md`。

## 最终范围与交付

- **Phase 6 – Phase 10 契约整合**：上下文摘要健康度、群聊 attention v2、类型化 LongTerm 与 FTS5/BM25、记忆/学习纠偏与治理审计、只读脱敏诊断快照，均在 Go 微内核、编译期第一方插件和单二进制边界内完成；未引入 embedding、向量库、图数据库、MCP、外部 Agent Runner、进程外插件或多 Bot Host。
- **连续迁移与备份恢复**：新增 `internal/store/phase11_migration_recovery_test.go`，验证 v7→v9、覆盖迁移前备份后再次迁移、当前 schema 重开幂等、旧 memory/learning 数据与来源/时间保留；既有 `v7→v8`、`v7→v9`、`v8→v9`、部分 v9 列/表迁移与重启测试继续通过。
- **长会话与重启集成**：新增 `internal/plugins/memory/tiered/plugin_phase11_long_session_test.go`，验证长会话摘要持久化、摘要水位恢复、focused restart 后 WorkingSet/SummaryHealth 恢复、FTS 重建后的长期记忆召回；既有摘要失败/重试、归档失败回填、重启尾消息重建、并发保存/FTS 回归均保持通过。
- **注入与隐私安全**：
  - `memory_save` 阻断 JSON/引号键值、环境变量前缀、`password`/`token`/API key、Authorization/Bearer、`github_pat`/`glpat`/AKIA/sk/ghp/xox、EC/OpenSSH 私钥与中文口令等；历史污染条目在 `memory_recall` 输出前过滤并标 `filtered_unsafe`；高排名污染不会挤掉安全记忆（有界预取补足 limit）。
  - `reflection.learning` 的敏感/污染检测与 memory/audit 同口径；LLM 前预检、LLM 输出 `normalizeCandidate`、`LearningProvider`/`ContextProvider` 注入前均阻断；`learning_teach` 同样拒绝凭证条目。
  - 检索查询注入按字面量处理，FTS 运算符、引号、`%`、`_`、LIKE 通配符和跨 scope 隔离均有回归；HTML/XSS、反向代理 Host/Origin、未授权访问与诊断信息泄露测试保持通过。
- **只读边界**：新增 `sdk.WorkingSetReadOnlyView`，memory.tiered 以 `ensureLoadedReadOnly` 提供无摘要副作用的只读投影；`adminView.WorkingSet` 优先使用只读接口，因此 `/api/memory/working`（GET/HEAD）和 Admin 只读调试不触发摘要 LLM/归档/`conversation_states` 写入。内核回合仍使用 `WorkingSetProvider` 的原行为。
- **延迟定时器生命周期**：Kernel 非 keyed lifecycle timer 改为活跃 map，触发或取消后移除；`internal/kernel/timer_cleanup_test.go` 验证多次触发后活跃条目归零，避免 off 模式 legacy defer 长运行无界增长。
- **审计/诊断隐私**：
  - 审计新增 `github_pat`/`glpat`/`AKIA`/`gh[pousr]`/sk/xox 等大小写不敏感检测，原始 DB 行与读取路径回归覆盖。
  - 脱敏诊断快照继续对 Turn/Conversation/Actor、候选 ID、召回 ID、审计目标/关联/事件 ID 统一短摘要，枚举字段白名单，自由文本原因与工具排序理由默认剔除，携带 `Omitted`/`Missing`/`Truncated`/`AuditsTruncated`；纯数字 12 位 ActorID 在读取与诊断路径重新哈希。
- **性能基准**：新增 `phase11_benchmark_test.go`（store/memory/attention）与 [BENCHMARKS-PHASE11.md](BENCHMARKS-PHASE11.md)，记录复现命令、环境、3 轮中位数、绝对上限与相对退化阈值。
- **文档同步**：`README.md`、`docs/BRAIN.md`、`docs/PLAN-NEXT.md`、`docs/BENCHMARKS-PHASE11.md`、各插件 `MANUAL.md`、`configs/core.example.yaml`（Phase 7 attention 配置）、`docs/REVIEW-PHASE6.md` 至 `REVIEW-PHASE11.md` 已同步最终实现与边界。

## 定向回归证据

| 发布验收点 | 证据 |
|---|---|
| 连续迁移/备份恢复/部分迁移/当前库 | `TestPhase11BackupRestoreAndRepeatedV9Migration`、`TestV9MigrationCompletesOldSchemaAndIsIdempotent`、`TestMigrationV7ToV9GovernanceSchemaAndRestart`、`TestMigrationV8ToV9PreservesV8Data`、Phase 8 v7→v8 全套 |
| 长会话/重启/摘要失败/FTS 重建 | `TestPhase11LongSessionSummaryAndMemorySurviveRestart`、`TestPhase6RestartRebuildsUnsummarizedTailWithoutSkipping`、摘要失败/退避/归档重放/Phase8 FTS 降级与重建测试 |
| 并发纠偏/跨 scope 隔离 | `TestCorrectMemoryConcurrentTargetOnlyOneSucceeds`、`TestGovernanceCrossScopeRequiresAdminAndAudits`、Phase 8/9 scope/FTS 隔离测试 |
| 延迟重投上限 | `TestKernelAttentionDefersReplayIsBoundedAndReportMatchesTerminalDecision`、`TestKernelAttentionHardTriggerCancelsPendingDeferredReplay`、keyed/legacy timer 生命周期测试 |
| 注入与污染 | `TestMemorySaveBlocksPromptInjectionAndCredentialPollution`、`TestMemoryRecallFiltersLegacyPoisonAndTreatsInjectionQueryAsLiteral`、`TestMemoryRecallPrefetchesPastHigherRankedUnsafeResult`、Learning 新凭证矩阵/LLM 输出/Provider 过滤测试、Phase 8 FTS/LIKE 查询注入测试 |
| HTML/XSS/诊断泄露 | WebUI 审计/诊断 200/400/501/405、GET/HEAD、token/loopback/same-origin/安全头、XSS 转义与诊断原始 JSON canary 测试 |
| 性能基线 | `docs/BENCHMARKS-PHASE11.md` + `BenchmarkPhase11*` 可复测命令与阈值 |

## 最终验证门禁

最终工作区已执行并通过：

```text
gofmt -l .                                                        -> 无输出
git diff --check                                                  -> 通过
GOCACHE=/tmp/icarosu-gocache go vet ./...                         -> 通过
GOCACHE=/tmp/icarosu-gocache go build ./...                       -> 通过
GOCACHE=/tmp/icarosu-gocache go test -race -count=1 ./...         -> 全绿
```

性能基准（本机 AMD Ryzen 7 9700X / linux/amd64 / Go 1.27.5 / modernc sqlite v1.56.0）3 轮中位数约：

```text
BenchmarkPhase11FTSRecallCore            ~34.7–36.7 ms/op  (阈值 <=100 ms)
BenchmarkPhase11FTSRecallDiagnostic      ~37.7–40.2 ms/op  (阈值 <=120 ms)
BenchmarkPhase11SummaryQueue             ~0.36 ms/op       (阈值 <=2 ms)
BenchmarkPhase11RecallTokenTruncation    ~1.0–1.1 µs/op     (阈值 <=50 µs)
BenchmarkPhase11AttentionShadowDecision  ~1.17 µs/op       (阈值 <=20 µs)
BenchmarkPhase11AttentionActiveDecision  ~0.99–1.01 µs/op  (阈值 <=20 µs)
```

差分超过同主机基线的 2×/3× 应调查（详见 `BENCHMARKS-PHASE11.md`）。

## 独立代码审查

Phase 11 独立审查由 Linnaeus 完成，共两轮。首轮关闭 High 2 项、Medium 3 项、Low 1 项；复核轮确认 learning 敏感信息检测已与 memory/audit 同口径，所有阻塞项关闭，未发现新的 Critical/High/Medium 问题。最终结论：**Phase 11 review 通过**。

Phase 6、7、8、9、10 均分别保留独立 review 记录并通过阶段门禁；未在未通过 review 前进入下一阶段。

## 已知残余与未执行的外部 smoke

- **12 位 ActorRef 兼容边界（非阻塞）**：历史无前缀 12 位 hex 摘要与“恰好只含数字的合法 SHA-256 摘要”无法完全区分；当前对纯数字原始 ActorID 在读取/诊断路径重新哈希，新写入路径统一哈希，后续可引入显式版本前缀彻底消除歧义。
- **真实外部环境未执行**：未连接真实 QQ/OneBot 服务器、真实外部 LLM Provider、真实长期生产群聊和跨机器负载；已执行的是本地可注入 Store、fake/HTTP LLM stub、httptest WebUI、race/故障注入/并发/性能基准。真实部署前应保留一次真实外部 smoke 与容量观察。
- **范围边界**：P2（防抖批处理、静默到期再唤醒、轮次欠债、embedding/rerank）未排期；P3（Skills/MCP、外部 Runner、进程外插件、多 Bot Host、插件市场、桌面宠物、全模态产品线）明确不做。

## 阶段结论

**Phase 11 完成，独立 review 通过；Phase 6–11 全部阶段实现、自动化测试、race、`vet`、`build` 门禁、独立 review 与文档同步完成。** 计划边界内没有剩余必需实现项；未执行的真实外部 smoke 仅作为部署前运维验证事项保留。
