# 注意力决策（Policy v2）

`drive.attention` 决定一条事件是否值得触发一次回复。策略层不调用 LLM，也不绕过 `governance.filter`、`governance.safety` 或其他治理策略。

## 触发优先级

1. **非消息事件**：除 `agent.result` 外均返回 `observe`（原因 `non_message`），不采样随机数。
2. **硬触发**：`agent.result`、私聊、本地、`@` 机器人、命中配置关键词均直接 `reply`。硬触发不受随机概率、冷却、连续上限或窗口预算影响，也不消耗随机数。
3. **群聊软判定**：未命中的 `message.created` 才按回复准入概率、冷却、连续主动回复上限和滑动窗口预算决策。

## 模式

- `off`（默认）：保持 v1 行为。群聊软命中后在冷却期内返回 `DecisionDefer`（`MaxAttempts=1`、无 `CancelKey`）；没有新增预算限制。
- `shadow`：实际动作完全沿用 `off`，另外维护独立的虚拟 v2 状态并计算“若启用 active 会怎么决策”，写入 Trace 和模块报告。shadow 不额外发送动作，也不改变实际延迟重投。
- `active`：启用 v2 软判定。按顺序评估概率、冷却、连续主动回复上限、滑动窗口预算；命中拒绝时返回带 `CancelKey` 和有界 `MaxAttempts` 的 `DecisionDefer`。

升级后默认仍为 `off`，避免静默改变既有群聊行为。建议先以 `shadow` 收集数据，再显式切换到 `active`。

## 配置字段

未列出的插件配置在运行期从 `DefaultConfig()` 起步再解码 YAML；因此旧配置缺失新字段时会保留安全默认值。直接调用 `NewWithConfig(Config{})` 是显式零配置，不代表 `DefaultConfig()`。

| 字段 | 默认 | 语义 |
|---|---:|---|
| `keywords` | `["伊卡洛斯", "icarosu"]` | 硬触发关键词 |
| `mode` | `off` | `off` / `shadow` / `active`；非法值记录告警并回退 `off` |
| `random_probability` | `0.02` | 群聊软判定回复准入概率，限制在 `[0,1]` |
| `random_cooldown_seconds` | `60` | 最近一次群聊回复后的冷却；`0` 关闭 |
| `max_consecutive_proactive_replies` | `2` | 连续主动回复上限；硬触发重置连续计数，`0` 关闭 |
| `proactive_streak_reset_seconds` | `600` | 连续计数无主动回复后的重置窗口；`0` 时依次回退 `proactive_window_seconds`、600 秒 |
| `proactive_window_seconds` | `300` | 主动回复滑动窗口；`0` 关闭窗口统计 |
| `proactive_window_budget` | `5` | 窗口内主动回复预算；`0` 关闭 |
| `max_defer_attempts` | `3` | active 模式延迟重投上限；`<=0` 时回退为 3 |
| `random_seed` | `0` | 非零时固定随机序列便于复现；`0` 使用进程内非确定性种子 |

`NewWithOptions` 可注入 `sdk.Clock` 与 `Random`。测试使用固定时钟与序列随机源即可保证同配置、同事件序列得到相同决策；注入随机源时 `random_seed` 被忽略。

## 软预算与延迟

- **冷却**：软命中且距最近回复不足冷却时间时，`DecisionDefer` 的 `After` 为剩余冷却，原因 `random_cooldown`。
- **连续主动回复**：达到上限时等待连续计数窗口结束，原因 `proactive_streak`。硬触发会打断连续主动回复链，但不会清除滑动窗口里已经消耗的主动回复预算。
- **滑动窗口预算**：窗口内主动回复达到预算时等待最早记录过期，原因 `proactive_window_budget`。只统计软判定的主动回复，硬触发不占用预算。
- **有界重投**：active 延迟使用不透明的 `CancelKey`：

  ```text
  attention:<sha256(conversation_id) 前 16 字节 hex>:<generation>
  ```

  Key 不包含完整会话 ID。内核按同一 `CancelKey` 替换旧延迟；延迟事件真正回投并被消费后才清除 pending。硬触发或新的直接主动回复通过 `Decision.CancelDeferrals` 撤销旧延迟并推进 generation；过期或跨会话的延迟键会返回 `observe` / `defer_cancelled`，且不再采样随机数。
- `MaxAttempts` 是有界重投硬上界。active 插件在最后一次回投时返回 `observe`（原因 `defer_max_attempts`）并清理 pending；内核仍会对任意 Decider 返回的 `Defer` 执行同一上界检查，并把终态同步到 Trace 与注意力快照。

## Trace 与模块报告

每次 `Decide` 写入 `Trace.Attention` 快照，字段使用固定观测值，不包含聊天正文、完整会话 ID 或用户 ID：

- 策略版本、模式、命中信号（`private` / `local` / `at_bot` / `keyword` / `agent.result` / `random` / `none` / `non_message`）；
- 概率、采样值、是否采样；
- 冷却剩余毫秒、连续主动回复数与上限、窗口用量/上限/时长；
- 预算结果：`within_budget`、`probability_miss`、`cooldown`、`consecutive_limit`、`window_budget`、`hard_trigger`、`not_applicable`、`legacy_random`、`defer_cancelled`；
- `WouldDecision` / `WouldReason`（shadow 或 active 的 v2 假设结果）、`PolicyApplied`、延迟 attempt/after/max-attempts；
- 内核最终确认的 `FinalDecision` / `FinalReason`。

模块报告包含按插件返回决策、原因、延迟类型计数的指标，以及 shadow 的假设决策、差异计数和最近状态摘要；/metrics 进一步导出 `attention_defer_total`、`attention_budget_reject_total`、`attention_cooldown_reject_total`、`attention_shadow_divergence_total` 等聚合健康指标，WebUI Trace 卡片按字段只读展示 `Attention.*`。模块报告记录的是插件原始决策口径；若后续治理策略或内核终态覆盖了决策，最终值以 `Trace.Decision` 和 `Trace.Attention.Final*` 为准。运行期状态只在进程内保存，重启后归零。

## 本期不包含

不实现防抖批处理、静默到期主动唤醒、轮次欠债/抵扣、LLM 参与策略或 embedding 排序。这些内容需要 shadow 数据证明需求后再单独设计调度契约。
