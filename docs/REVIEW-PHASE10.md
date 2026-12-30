# Phase 10 阶段审查记录：认知调试与脱敏诊断

> 配套计划：[PLAN-NEXT.md](PLAN-NEXT.md)。本记录仅覆盖 Phase 10；Phase 11 尚未完成，不构成本计划的总交付结论。

## 改动范围

- `internal/sdk/trace.go`、`diagnostics.go`：为 `Trace` 增加可选 `MemoryRecall`，定义 `TraceMemoryRecall`/`TraceMemoryCandidate`（查询摘要、过滤条件、降级/零结果/错误、候选 ID/状态/来源/事件引用/分数/分数类型/是否选中/过滤原因/截断）；新增 `DiagnosticView`、`DiagnosticRequest`、`DiagnosticSnapshot`、`DiagnosticTrace`、`SummaryHealthView`。旧 Trace/旧插件无需实现新接口。
- `internal/store/memory_item_search.go`：`MemorySearchOptions.Diagnostic` 返回有界候选诊断；同 scope 诊断扫描最多 200 行、候选最多 100，原始 tags JSON 与 `asciiLower` 口径与 SQL LIKE 保持一致；过滤原因覆盖 status/kind/time/query/rank-limit，预算裁剪由插件标 `filtered_budget`；提供 bm25/term_frequency/store_score/none 分数类型；FTS 降级且 LIKE 回退失败时仍保留 `Degraded`/原因。
- `internal/store/cognitive_audit.go`：新增 `CognitiveAuditMetrics` 聚合审计总数与 correction/forget/restore/teach/review/save/extract、domain、cross-scope 计数，供 `/metrics` 合并。
- `internal/plugins/memory/tiered/plugin.go`：`memory_recall` 传递 `Diagnostic`、记录成功/降级/零结果/参数/scope/时间/回退失败的诊断与稳定错误 code；最终 `Trace.MemoryRecall` 保留同 Turn 最近一次诊断、`RecalledMemoryIDs` 累积；失败回合也消费诊断并清理 pending recall，但不写记忆反馈；`SummaryHealth` 只读视图不触发摘要 LLM/归档/DB 写入。
- `internal/runtime/diagnostics.go`、`admin.go`：`DiagnosticSnapshot` 选择最近匹配 Trace、只读 SummaryHealth 与审计摘要，默认不含聊天/记忆正文、工具/日志/prompt 原文、凭证、自由文本原因或完整标识；所有关联记录 ID 与 scope/event/actor 统一短摘要，枚举字段白名单，Omitted/Missing/Truncated/AuditsTruncated 明确标记；`Metrics` 聚合摘要失败、FTS 降级、召回零结果/错误、attention defer/预算/冷却/shadow 与认知治理计数。
- `internal/plugins/interface/webui/plugin.go`、`index.html`：新增只读 `GET/HEAD /api/cognition/diagnostics?conversation_id=&audit_limit=`，无诊断视图 501、非法参数 400、内部错误泛化 500；Trace 卡片展示 Attention/MemoryRecall 诊断字段；诊断区使用 `showJSONResult`/`textContent`，不新增写入端点。
- `internal/plugins/interface/attention`、`memory.tiered`、`webui` 与 admin MANUAL、`docs/BRAIN.md`、`README.md` 同步诊断字段、指标、只读边界和 memory recall 诊断语义。
- 测试：`internal/sdk/diagnostics_test.go`；`internal/store/{memory_search_diagnostic_phase10_test.go,memory_search_diagnostic_consistency_test.go}`；`internal/plugins/memory/tiered/{plugin_phase10_diagnostic_test.go,plugin_phase10_failure_test.go,plugin_phase10_readonly_test.go,plugin_phase10_degraded_failure_test.go}`；`internal/runtime/{diagnostics_internal_test.go,admin_diagnostics_test.go}`；WebUI 诊断/Trace/XSS/安全边界回归。

## 关键决策

1. **只读诊断而非新写入面**
   - `GET /api/cognition/diagnostics` 只读导出脱敏快照；WebUI 认知端点继续是 GET/HEAD、token/loopback/same-origin/安全响应头与泛化错误边界。
   - 诊断快照不调用 `WorkingSet`（其会触发摘要任务）；memory.tiered 提供无副作用的 `SummaryHealthView`，只读取/加载内存投影，不调用摘要 LLM、不归档、不写 conversation_states。
   - `memory_recall` 诊断由实际 recall 工具产生；同 Turn 多次调用时 Trace 保留最近一次诊断，ID 列表继续累积。

2. **脱敏快照默认最小暴露**
   - Snapshot 只保留稳定代码/枚举/数值与不可逆短引用；Turn/Conversation/Actor/候选 ID/recall IDs/审计目标与关联/事件 ID 全部 hash，actor_ref 保留既有 12 hex 以便审计关联。
   - Kind/Status/Source/WriteSource/FilterReason/ScoreKind/Mode/Signal/BudgetResult/Decision/Reason/Error/FailureCode/Domain/Action 采用白名单；unknown 输出 unknown/other/redacted_reason，避免 `qq:user:`、token 形式或自由正文经由枚举字段泄漏。
   - Summary 原始失败原因、MemoryRecall 降级详情、Audit 自由文本原因与 ToolSelection 排序理由默认剔除并写入 `Omitted`；`Missing` 标记缺失段，`Truncated`/`AuditsTruncated` 标记截断/脱敏。
   - 任何诊断输出不包含聊天正文、记忆正文、工具输出、prompt、日志正文、密钥或完整用户/会话标识。

3. **召回诊断与实际搜索同口径**
   - 过滤诊断扫描使用与 SQL 相同的 scope 隔离、原始 tags JSON 与 SQLite ASCII-only lower 语义；避免 JSON 标点/Unicode 大小写导致过滤原因与真实结果矛盾。
   - 候选 ScoreKind 明确区分 `bm25`、`term_frequency`、`store_score`、`none`；过滤候选使用与 LIKE 路径一致的 `scoreLikeMemory`，不与 FTS BM25 混作可比较分数。
   - FTS 降级且 LIKE 回退失败时，错误路径仍保留 Degraded/Reason 与结构化 Trace；recall 参数/scope/时间/store/回退失败均进入稳定错误 code 和 `recall_errors`/`recall_degraded` 指标。

4. **健康指标与可解释性**
   - `/metrics` 在原有内核/LLM/VLM 指标外聚合：摘要尝试/成功/失败、召回调用/降级/零结果/错误、attention 决策/defer/预算拒绝/冷却拒绝/shadow 分歧、认知治理审计与各动作计数。
   - Trace 的 Attention/MemoryRecall 字段保持可选指针，旧 Trace JSON 与旧插件反序列化/运行兼容；WebUI 以 `textContent` 显示候选与诊断结果，避免 DOM XSS。

## 验证结果

已执行并通过：

```text
gofmt -l .                                                        -> 无输出
git diff --check                                                  -> 通过
GOCACHE=/tmp/icarosu-gocache go vet ./...                         -> 通过
GOCACHE=/tmp/icarosu-gocache go build ./...                       -> 通过
GOCACHE=/tmp/icarosu-gocache go test -race -count=1 ./...         -> 全绿
```

定向覆盖重点：

- 诊断快照原始 JSON 扫描：完整 Session/Actor/用户 ID、`sk-`/`AKIA` token、聊天/记忆正文、审计自由文本与工具/日志 canary 均不出现；ID 统一 hash，ActorRef 与 Trace 保持同源摘要关联；Omitted/Missing/Truncated/AuditsTruncated 正确。
- memory_recall 诊断：selected/filtered_status/filtered_kind/filtered_time/filtered_query/filtered_rank_or_limit/filtered_budget；长词 FTS BM25 与短词 LIKE ScoreKind；JSON 标点 tags、`Ä/ä` ASCII-only 大小写；零结果、FTS 降级成功回退、FTS+LIKE 同时失败、失败回合、重复 Turn 消费、legacy fake Store 错误兼容。
- SummaryHealthView 只读：pending 达到摘要阈值时无 LLM 调用、无 summarize_attempts、无 conversation_states 写入；Runtime 诊断快照不调用 WorkingSet。
- WebUI：诊断端点 200/400/501/405/GET-HEAD、认证/回环/安全头/XSS/无写入/泛化错误；Trace Attention/MemoryRecall 字段与候选以 textContent 渲染；旧 Trace/旧插件兼容。
- 指标聚合：摘要失败、召回降级/零结果/错误、attention defer/预算/冷却/shadow、cognitive audit/corrections/forgets 等计数与并发安全。

## 独立代码审查

独立审查由 Newton 完成，共两轮。首轮发现并推动关闭 2 个 High、4 个 Medium、2 个 Low：

- High 1 诊断快照仍可能经枚举字段/自由文本/记录 ID 泄漏完整标识、token 或正文；
- High 2 诊断 GET 调用 WorkingSet 会触发摘要 LLM/持久化副作用；
- Medium 1 失败回合丢失 recall 诊断并遗留 pending recall；
- Medium 2 过滤原因/分数与真实 SQL/FTS 语义不一致；
- Medium 3 FTS+LIKE 双失败丢失 Degraded 状态；
- Medium 4 Audit ActorRef 被重复哈希；
- Low 1 audit_limit 截断无标记；
- Low 2 召回输入/错误分类未进入 recall_errors；
- Low 3 多次 recall 文档与最近一次 Trace 行为不一致。

全部修复后复核确认：脱敏策略、只读 SummaryHealth、失败回合诊断、搜索同口径、降级保留、ActorRef 关联、截断标记和错误指标均关闭，未发现新的 Critical/High/Medium 阻塞项。最终结论：**Phase 10 review 通过**。

## 已知风险与残余

- 诊断快照会主动剔除自由文本原因与工具排序理由，只保留稳定 code/排名事实；需要完整原始原因时应使用受认证的管理日志或原始 Trace，而非导出诊断快照。
- 诊断候选扫描按 scope 取最近有界 200 行、输出有界 100 候选；极大 scope 的诊断只覆盖有界窗口并明确 `CandidatesTruncated`，不保证全量解释。
- 诊断与 `/metrics` 均为单机 SQLite/进程内视图；真实外部负载与大 scope 性能、FTS 重建和长期迁移收口留待 Phase 11 统一验证。

## 阶段结论

**Phase 10 完成，独立 review 通过。** 实现、自动化测试、race 验证、代码审查与文档同步均已完成；按阶段推进规则可以进入 Phase 11。Phase 11 尚未完成，本记录不构成最终交付汇报。
