# 分层记忆（memory.tiered）

## 定位

`memory.tiered` 负责当前会话的短期工作区、原始消息归档、滚动摘要和长期记忆的显式召回。它不再每回合自动把长期记忆塞进上下文。

- **短期工作区（WorkingSet）**：最近原文 `recent`、滚动摘要 `summary`/`summary_upto`、场景 `scene`、热工具、热记忆。
- **原始归档（conversation_messages）**：用户与助手消息按会话持久化，重启后可重建工作区；原始消息不会自动变成 `memory_items`。
- **滚动摘要（conversation_states）**：摘要与 `summary_upto` 原子保存；`summary_upto` 单调前进，摘要只覆盖已经进入压缩批次的原文。
- **长期记忆（memory_items）**：来自显式 `memory_save`、摘要/抽取流程或后续学习功能；默认保存全部原始消息，但默认不向模型自动注入 LongTerm。

## 窗口与摘要语义

`profiles` 按 `Conversation.Kind` 或 `chat_mode` 选择（`group` / `private` / `local` 以及自定义 profile），同时用消息数和估算 token 数限制窗口：

- `recent_max` / `recent_tokens`：WorkingSet 中保留的最近原文上限；始终至少保留最新一条。
- `compress_after_messages` / `compress_after_tokens`：进入 pending 的消息数或 token 数达到任一水位后触发后台摘要。
- `summary_tokens`：单次滚动摘要的目标长度，写入前按约 3 字符/token 截断。
- `pending_max`：未摘要缓冲的硬上限；达到时优先压缩最旧一段。

`pending` 是内部缓冲，不进入当前上下文。当前上下文只包含 `summary + recent`；当 pending 未达到压缩水位时，其原文仍在 `conversation_messages` 中受保护，等待下一次压缩或重启后继续。摘要是异步的，失败时保留 pending 并释放 inflight，下一次 `BeforeTurn`、`Provide`、`Observe` 或 `WorkingSet` 会重试。

摘要成功时：

1. 把已有摘要与新增 pending 合并成新的滚动摘要；
2. 保存 `summary` 与 `summary_upto`；
3. 只从 pending 移除本次批次，不删除尚未摘要的原始消息；
4. 继续检查是否仍有后续积压触发下一批摘要。

重启时从 `conversation_states` 恢复摘要水位，再从 `conversation_messages` 读取水位之后的原文并重建 recent/pending；摘要与 recent 不重叠。

## 配置示例

```yaml
memory.tiered:
  profiles:
    group:
      recent_max: 20
      recent_tokens: 1200
      compress_after_messages: 40
      compress_after_tokens: 1600
      summary_tokens: 400
      pending_max: 80
    private:
      recent_max: 30
      recent_tokens: 1600
      compress_after_messages: 60
      compress_after_tokens: 2400
      summary_tokens: 400
      pending_max: 80
  longterm:
    save_all: true
    recall_limit: 5
    recall_budget_tokens: 600
  hot:
    max_memories: 8
    max_tools: 6
    max_skills: 4
    max_expressions: 6
    ttl_minutes: 30
```

- `longterm.save_all`：是否把原始用户/助手消息写入 `conversation_messages`；默认 `true`。
- `longterm.recall_limit`：默认显式召回条数；显式传入的 `limit` 受默认值的 2 倍硬上限约束。
- `longterm.recall_budget_tokens`：一次召回返回内容的 token 预算。
- `hot.max_*`：进入 WorkingSet 的热项上限；`hot.ttl_minutes` 同时控制热工具和热记忆的无活动 TTL。

## LongTerm 召回与反馈

- LongTerm 默认不自动注入；`Provide` 只产生 `memory.summary` 与 `memory.recent` 块。
- 需要回忆事实/偏好/事件时，模型显式调用 `memory_recall`。
- `memory_recall` 只返回条目并记录被召回的 ID，**召回本身不增加 `UseCount`，也不更新强度**。
- `AfterTurn` 只有在检查到“`memory_recall` 成功后，同一回合还有至少一次成功工具调用”时，才对本次召回 ID 调用 `RecordMemoryFeedback(id, true, 0.15, 0.05)`；仅有召回、召回后工具失败或没有下游成功工具时都不强化。
- 被召回 ID 写入 `Trace.RecalledMemoryIDs`，便于调试。
- 热记忆晋升阈值：`UseCount >= 3 && Strength >= 0.65`。热记忆按强度、置信度、使用次数、情绪显著度和最近使用时间综合排序，受 `hot.max_memories` 和 TTL 约束。

## 热工具、话题与 TTL

- 每次回合的 Trace 工具结果写入 `tool_usage`（失败也计数），用于 WorkingSet 的 `HotTools` 排序。
- 热工具权重由成功率、最近使用衰减与调用量组成；超过 `hot.max_tools` 截断，超过 TTL 不再进入工作区。
- 话题摘要/场景由用户消息的 bigram 近似判断。只有真正发生话题切换时才记录 `topicChangedAt`；首次建立 scene 或 TTL 过期不算话题切换。
- 话题切换后，旧热工具按切换时间过滤；旧热记忆只有在与当前话题仍有重叠时才保留，其余等待自然过期。

## 工具

- `memory_recall`：参数 `query`（必填）、`kind`、`limit`、`scope`。检索范围为当前会话或 `global`；非法跨会话 `scope` 明确拒绝，不泄露其它会话数据。无结果时返回“没想起来相关的事。别硬编……”而非编造。
- `memory_save`：参数 `content`（必填）、`kind`（`fact`/`preference`/`relationship`/`event`）、`tags`、`scope`。相同 `scope + content` 去重并返回既有 ID。
- `scope` 只允许省略（当前会话）、当前会话 ID 或 `global`；跨会话 scope 一律报错。

## 归档、导出与压缩

- `ExportConversation` 导出会话状态与当前保留的原始消息，不修改数据。
- `CompactConversation` 只删除 `summary_upto` 覆盖范围内的原始消息。请求水位超过 `summary_upto` 时保护性截断并返回 `Protected=true`；不会删除 `memory_items`。
- 长期记忆不随原始消息压缩而丢失；需要清理时应使用显式 retention/删除策略。

## 失败模式与生命周期

- 未配置 Store 时，显式记忆工具返回错误；窗口、摘要和 WorkingSet 仍可在无持久化的回退模式工作。
- 摘要 LLM 失败、空响应或 Store 保存失败时保留原文/pending，记录错误并等待重试；不会推进 `summary_upto`。
- 插件实现 `sdk.Stopper`：内核停止时取消并等待后台摘要，避免在 Store 关闭后继续写入；`Stop` 可安全重复调用。
- `SaveAll=false` 时仍可生成/保存会话摘要和显式记忆，但不会归档原始消息。
