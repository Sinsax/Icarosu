# Phase 7 阶段审查记录：群聊参与策略 v2 与决策可解释性

> 配套计划：[PLAN-NEXT.md](PLAN-NEXT.md)。本记录仅覆盖 Phase 7；Phase 8–11 尚未完成，不构成本计划的总交付结论。

## 改动范围

- `internal/plugins/drive/attention/plugin.go`、`config.schema.json`、`MANUAL.md`：冻结纯策略输入/输出与硬触发优先级，新增 `off / shadow / active` 模式、回复准入概率、冷却、连续主动回复上限、滑动窗口预算、可注入时钟/随机源、有界延迟重投及 Trace/Report 快照。
- `internal/sdk/decision.go`、`internal/sdk/trace.go`、`internal/sdk/cognitive.go`、`internal/sdk/agent.go`：增加 `Decision.CancelDeferrals`、可选 `Trace.Attention`、`Trace.Summary` 等向后兼容观测字段。
- `internal/kernel/kernel.go`、`internal/kernel/turn.go`：增加 `KeyedEmitter`/`CancelDeferred` 能力、keyed timer 生命周期与 generation 校验；内核将延迟重投上界和治理后的最终决策同步到 `Trace.Decision` 与 `Trace.Attention.Final*`。
- `internal/plugins/drive/attention/plugin_phase7_test.go`、`plugin_phase7_kernel_test.go`、`internal/kernel/keyed_timer_test.go`、`internal/kernel/runtime_test.go`、`internal/kernel/cognition_test.go`：覆盖策略确定性、硬/软触发优先级、shadow 动作不变、预算与冷却、延迟取消/上界、OutputPolicy、真实 Kernel/Attention 集成及 timer 生命周期并发。
- `internal/plugins/interface/webui/index.html`、`index_test.go`：只读展示注意力决策与摘要健康度，动态字段继续转义。
- 文档：`README.md`、`docs/BRAIN.md`、`internal/plugins/drive/attention/MANUAL.md` 同步新策略、配置字段、模式语义、延迟与边界。

## 关键决策

1. **硬触发优先，软策略只做准入**
   - `agent.result`、私聊、本地、`@` 机器人和配置关键词直接回复；硬触发不采样、不受概率/冷却/连续上限/窗口预算影响，也不占主动回复预算。
   - 非消息事件除 `agent.result` 外均 observe；未点名群消息才进入软判定。
   - 所有决策仍先经过既有 filter/safety 与内核治理，注意力策略不能绕过权限或输出策略。

2. **模式升级默认保守**
   - `off` 是默认值并保持 v1 行为；`shadow` 维护独立虚拟 v2 状态，只计算并记录假设决策，不改变实际动作；`active` 才执行 v2 预算。
   - 概率采用直接、显式、可记录的“回复准入概率”，不使用隐式平方公式；随机源与时钟可注入，同配置同序列可复现。

3. **延迟重投可取消且有硬上界**
   - active 延迟使用不含完整会话 ID 的不透明 `CancelKey`；同一会话的新决策可撤销旧延迟，内核在延迟事件实际被消费后才清理 pending。
   - `MaxAttempts` 是插件与内核双层硬上界；达到上界后转为 observe，同步清理 pending，防止无限延迟风暴。
   - 非 Keyed 与 Keyed timer 统一为可取消的 `lifecycleTimer`，Stop 时关闭注册、停止并取消所有 timer、等待 worker，Stop→Start 后旧 generation 事件不会复活。

4. **可解释但不泄露内容**
   - `Trace.Attention` 记录策略版本、模式、命中信号、概率与采样、冷却剩余、连续/窗口用量、预算结果、假设决策、实际延迟参数及最终决策。
   - 快照不包含聊天正文、完整会话 ID 或用户 ID；模块 `Report` 记录插件原始决策口径，最终治理结果以 `Trace.Decision` 和 `Trace.Attention.Final*` 为准。

5. **本期边界**
   - 不实现防抖批处理、静默到期主动唤醒、轮次欠债/抵扣、LLM 参与策略或 embedding；这些仍为条件性后续观察项，未进入当前计划。

## 验证结果

已执行并通过：

```text
gofmt -l .                                                        -> 无输出
git diff --check                                                  -> 通过
GOCACHE=/tmp/icarosu-gocache go vet ./...                         -> 通过
GOCACHE=/tmp/icarosu-gocache go build ./...                       -> 通过
/usr/bin/bash -c 'GOCACHE=/tmp/icarosu-gocache go test -race -count=1 ./...' -> 全绿
```

定向覆盖重点：

- 私聊、本地、`@`、关键词、`agent.result` 硬触发不受概率/预算影响；治理策略仍具最终优先权；
- 同配置、固定时钟/随机源及同事件序列的决策确定性；
- 冷却、连续主动上限、滑动窗口预算拒绝、有界延迟重投与延迟取消；
- shadow 模式不改变原决策、回复数或动作序列；
- OutputPolicy 阻断、`defer_max_attempts` 与内核终态对 Trace/Attention 的同步；
- 长延迟 timer 后 Stop 不阻塞、并发 EmitAfter+Stop、Stop→Start 旧 timer 不复活、默认 `off` 延迟经真实 Kernel 关闭；
- WebUI 只读展示和动态内容转义。

## 独立代码审查

独立审查由 Wegener 完成，共三轮。所有阻塞项均已修复并回归：

1. **H-1（已关闭）**：keyed timer 生命周期未与 Kernel Stop 封闭。现 Keyed/非 Keyed 统一使用 `lifecycleTimer`，Stop 关闭注册、推进 generation、停止并取消 timer 后等待 `timerWG`；旧 generation 延迟事件不会在 Stop→Start 后复活。
2. **M-1（已关闭）**：OutputPolicy 最终阻断后 `Trace.Attention.Final*` 未同步。现内核通过 `setTraceDecision` 同时更新 `Trace.Decision` 与注意力终态。
3. **L-1（已关闭）**：模块 Report 曾记录插件原始 defer，与内核最终 observe 口径混淆。现文档和报告明确职责，最终结果以 Trace 为准。
4. **L-2（已关闭）**：达到 `MaxAttempts` 后插件 pending 未清理。现达到上界即转 observe 并清理 pending。
5. **H-1 二次复核（最终关闭）**：非 Keyed `EmitAfter` 曾使用 `time.AfterFunc`，Stop 成功取消后回调不执行会导致 `timerWG.Done()` 永不调用、Stop 永久阻塞。现改为可取消 `time.NewTimer` + context cancel + goroutine select，触发与取消路径均执行 `defer timerWG.Done()`；并新增长延迟 Stop、并发 EmitAfter+Stop、Stop→Start 后旧 timer 不复活及真实默认 `off` 延迟关闭测试。

第三轮独立复核未发现 Critical/High/Medium 阻塞项，明确结论：**Phase 7 review 通过**。审查同时确认此前关闭项未回归，`timersMu` 锁序无死锁环，Kernel 与 attention 定向 `-race` 通过。

## 已知风险与残余

- **现状状态为进程内**：冷却、连续计数、窗口预算、pending 与模块报告计数重启后归零；持久化历史消息不受影响。这是当前无状态事件模型下的明确边界。
- **已触发非 Keyed timer 元数据**：触发后的 timer 对象会保留到下一次 Stop；不影响正确性、取消、投递或 Stop 返回，后续若真实负载显示需要再做触发后清理。
- **shadow 数据尚未形成真实负载评估**：当前只提供可观测基础，不据此自动启用 active；Phase 7.1 仍不排期。
- **Token 预算示例**：无新增配置迁移；`mode` 默认 `off`，旧配置保持有效。
- **人工测试限制**：本阶段未执行真实外部群聊负载 smoke；策略正确性由可注入时钟/随机源、模拟 Kernel 与 race 测试覆盖，外部联调留待最终集成收口。

## 阶段结论

**Phase 7 完成，独立 review 通过。** 实现、自动化测试、race 验证、代码审查与文档同步均已完成；按阶段推进规则可以进入 Phase 8。Phase 8–11 尚未完成，本记录不构成最终交付汇报。
