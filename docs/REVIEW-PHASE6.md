# Phase 6 阶段审查记录：结构化上下文压缩与摘要可观测性

> 配套计划：[PLAN-NEXT.md](PLAN-NEXT.md)。本记录仅覆盖 Phase 6；Phase 7–11 尚未完成，不构成本计划的总交付结论。

## 改动范围

- `internal/plugins/memory/tiered/summary.go`：版本化结构化摘要协议、严格 JSON/schema 校验、不可信数据编码、输入预算与截断、稳定失败分类。
- `internal/plugins/memory/tiered/plugin.go`：summary v1 持久化与旧版纯文本兼容、摘要输入按最终 JSON 编码成本计费、失败保留旧摘要与 pending、有界退避重试、归档重放过滤与序号回填、倒序回填重排、连续安全前缀水位、健康度快照与模块报告。
- `internal/plugins/memory/tiered/summary_phase6_test.go`、`summary_test.go`、`plugin_test.go`：覆盖结构化输出、异常输出、提示注入编码、预算上限、并发归档、重启重建、归档失败重放、倒序回填水位保护、`SaveAll` 切换、Store/LLM 失败与退避、`batch_stale` 和旧配置兼容。
- `internal/sdk/cognitive.go`、`trace.go`：新增可选 `WorkingSet.SummaryHealth` 与 `Trace.Summary` 调试快照；保持旧 Trace 与旧调用方零改动可编译、可反序列化。
- `internal/kernel/turn.go`、`cognition_test.go`：回合级复制摘要健康度并写入 Trace，确认 Provider 返回值不会被回合内修改反向污染。
- `internal/plugins/interface/webui/index.html`、`index_test.go`：只读展示最近一次压缩的 schema、水位、失败 code/reason、压缩比、耗时、pending、inflight、retry 与 next-retry；动态字段继续走 `textContent`/转义。
- 文档：`internal/plugins/memory/tiered/MANUAL.md`、`README.md`、`docs/BRAIN.md` 同步摘要协议、水位、失败模式、持久化边界与 WebUI/Trace 观测语义。

## 关键决策

1. **摘要协议严格且版本化**
   - `conversation_states.summary` 使用 schema v1 JSON，固定字段为 `goal`、`facts`、`preferences`、`conclusions`、`open_questions`、`tool_state`，并记录 `version`。
   - 输出必须是单个 JSON 对象，未知字段、尾随文本、缺失字段、显式 `null`、错误类型、全空内容、列表超过 20 项或超过 profile 字符上限均拒绝。
   - 摘要只描述对话背景，不承载 system、权限或工具指令；注入上下文时作为 `user` 角色的不可信历史数据包装。

2. **输入边界按真实编码成本计算**
   - system prompt 固定；上一份摘要与新增消息整体 JSON 编码后放入 `<untrusted_conversation_data>`，正文中的标签/指令样式文本不能逃逸数据边界。
   - speaker、role、正文与上一份摘要均有 UTF-8 字符限幅；最终编码后的输入 token 估算超过预算时以 `input_budget` 硬失败并保留 pending，不做静默截断后伪造成功。
   - 旧版纯文本摘要不丢弃，按 legacy 数据有限幅地进入请求，并在下一次成功摘要后升级为 v1。

3. **失败可恢复且不污染既有状态**
   - LLM 超时/取消/错误、空输出、非法 JSON、schema/长度失败、批次漂移和 Store 保存失败时，不覆盖旧摘要、不推进 `summary_upto`、不移除待摘要原始消息。
   - 失败使用稳定脱敏 code/reason；provider 原始错误、聊天正文和密钥不进入公开报告。
   - 连续失败采用有上限的退避（1 秒起，最高 5 分钟），新消息仍可触发后续重试；关闭时取消在途摘要并等待退出，避免 Store 关闭后写入。

4. **水位属于持久化归档序号空间，且必须是安全连续前缀**
   - 内存本地 `seq` 只用于投影顺序与批次匹配，不进入持久化水位；持久化水位只使用 SQLite 返回的 `archiveSeq`。
   - 摘要完成后在 `p.mu` 内重新匹配 pending 前缀，并确认批次内 `archiveSeq` 严格递增、pending 剩余项及 `recent` 中不存在 `currentUpTo < archiveSeq <= candidate` 的未摘要条目，才允许提交水位。
   - 归档失败条目在重放成功时回填 `archiveSeq`；若回填形成倒序，先按 `archiveSeq` 稳定重排 `pending + recent` 的非零槽位并重编号本地 `seq`，使旧 inflight 批次必然 stale，避免水位跳过更低序号的未摘要消息。
   - `archiveSeq=0` 的未归档条目保持原槽位，不推进 SQLite 水位；受保护压缩也保留它们。

5. **可观测性不改变认知策略**
   - `SummaryHealth` 同时进入模块 `Report` 与回合 `Trace`，包含 schema、水位、尝试/成功/失败、连续失败、脱敏失败原因、输入/输出 token、压缩比、耗时、pending/inflight/retry/next-retry。
   - 运行期计数与最近耗时在进程重启后归零；已保存摘要、schema、水位以及由 `conversation_states.updated_at` 恢复的 `LastCompressedAt` 可恢复。
   - WebUI 继续只读，不新增写入端点；Trace/WebUI 只展示观测信息，不参与回复或权限决策。

6. **向后兼容**
   - 不新增 schema 迁移；沿用既有摘要与状态列，旧版纯文本摘要可读取并兼容渲染。
   - 现有 `memory.tiered` 配置字段保持有效；原摘要触发阈值、窗口与水位的配置语义不回退。

## 验证结果

已执行并通过：

```text
gofmt -l .                                                        -> 无输出
git diff --check                                                  -> 通过
GOCACHE=/tmp/icarosu-gocache go vet ./...                         -> 通过
GOCACHE=/tmp/icarosu-gocache go build ./...                       -> 通过
GOCACHE=/tmp/icarosu-gocache go test -race ./... -count=1         -> 全绿（允许回环监听权限）
GOCACHE=/tmp/icarosu-gocache go test -race -count=5 \
  ./internal/plugins/memory/tiered \
  -run 'TestPhase6BackfillReorderedBeforeRetryCannotSkipLowerUnsummarizedEntry|TestSummaryBatchAndWatermarkHelpers|TestPhase6FailedArchiveReplayBackfillsArchiveSeqAndSurvivesRestart' \
  -> 通过
```

定向覆盖重点：

- v1 摘要字段生成、严格校验、旧版纯文本兼容、不可信标签/角色逃逸与当前事件去重；
- 超过最终 JSON 编码预算的输入硬失败、previous summary 限幅、长列表/超长输出拒绝；
- 摘要失败、Provider 原始错误脱敏、Store 保存失败、退避与并发恢复；
- 重启重建未摘要尾部、归档失败重放回填、倒序回填后旧批次 stale、重启与 compaction 不跳过未摘要消息；
- `AfterTurn` 已摘要水位重放过滤、`SaveAll` 运行期切换不把本地序号写入持久化水位；
- Kernel 回合复制与 Trace 摘要健康度写入、WebUI 只读渲染与转义。

## 独立代码审查

独立审查由 Wegener 完成，共四轮。此前各轮发现均已修复并回归：

1. 已修复：`AfterTurn` 已摘要水位重放会重新进入 `recent` 并重复摘要。
2. 已修复：摘要输入原先未按最终 JSON 编码成本计价，speaker/正文/previous summary 缺少限幅；现超预算硬失败并保留 pending。
3. 已修复：归档失败后重放未回填持久化序号，可能混用本地序号与归档水位；现仅以归档空间推进水位。
4. 已修复：schema v1 缺失字段、显式 `null`、顶层非法 JSON 的校验不够严格；现按固定字段逐项严格校验。
5. 已修复（最终 High H-1）：归档失败重放取得更晚 `archiveSeq` 后形成倒序时，仅取批次最大序号可能跳过更低序号的未摘要消息。现通过回填重排 + 连续安全前缀校验保证不会越序推进，且增加完整端到端回归。

第四轮复审明确结论：**Phase 6 review 通过**。审查确认 H-1 与 `MANUAL.md` 水位语义均已关闭；修复未引入新的 correctness、并发、持久化一致性、文档或测试阻塞项。复审同时确认：

- `archiveMu -> p.mu` 锁序唯一，摘要模型请求不持有状态锁，批次匹配与水位提交处于同一临界区；
- 本地 `seq` 重编号不会误匹配旧 inflight 批次，`sameEntry` 同时比较序号、归档序号、事件、角色和正文；
- `archiveSeq=0` 不进入持久化水位，压缩不会误删未归档条目；
- 重排后的非零投影在运行期与重启重建路径上的顺序语义一致。

## 已知风险与残余

- **摘要后重放边界**：回填保证明确限定为“摘要前重放”。若 `archiveSeq=0` 条目已摘要并从 `pending/recent` 移除，之后同一 `EventID` 重放并归档成功，当前会重新进入 recent；这不构成本阶段阻塞，后续可按真实故障模式决定是否引入已摘要零归档 tombstone。
- **SQLite 序号空洞**：安全水位要求候选范围内不存在未摘要低序号条目，并不假设 SQLite 全局序号逐列连续；跨会话或删除场景允许序号空洞。
- **重启指标归零**：尝试/成功/失败计数与最近耗时是进程内观测值，重启后只恢复持久化摘要状态与有限时间戳，不伪装为持久化指标。
- **`SaveAll=false` 取舍**：未归档原文无法从 `conversation_messages` 重建；摘要仍可运行，但运行期切换会明确不推进持久化水位。
- **人工测试限制**：本阶段未执行真实外部 LLM smoke；Phase 6 的协议正确性由可注入 LLM/Store 的自动化测试覆盖，外部联调留待最终集成收口阶段统一记录。

## 阶段结论

**Phase 6 完成，独立 review 通过。** 实现、自动化测试、race 验证、代码审查与文档同步均已完成；按阶段推进规则可以进入 Phase 7。Phase 7–11 尚未完成，本记录不构成最终交付汇报。
