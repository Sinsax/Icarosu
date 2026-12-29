# 管理工具

`interface.admin` 提供 11 个 `AdminOnly` 工具，全部为只读查询或手册读取；写入与审核操作不由本插件重复定义：

- 情绪调试写入：`drive.emotion` 的 `emotion_set`
- 学习人工写入/审核：`reflection.learning` 的 `learning_teach` / `learning_review`

## 状态与运行查询

- `admin_status`：健康、插件、模块与 Trace 概况
- `admin_plugins`：插件状态
- `admin_modules`：模块运行上报（状态、计数器、最近活动与错误、详情）
- `admin_logs`：最近结构化日志（`limit` / `level` / `module` / `search`，`limit` 默认 50、上限 500）
- `admin_adapters`：适配器状态、统计与脱敏配置
- `admin_traces`：最近回合 Trace（`limit`，默认 5）
- `read_manual`：读取插件或工具手册，`target` 形如 `plugin:persona.default` / `tool:time_now`

## 认知调试（只读）

- `admin_emotion`：`{conversation_id}`，查询指定会话当前 PAD 情绪快照。
- `admin_working_set`：`{conversation_id}`，查询指定会话 WorkingSet（最近窗口、摘要、scene、热工具/热记忆、情绪）。
- `admin_learning`：`{scope?, status?, limit?}`，查看学习条目审核列表；`scope` 省略时跨会话列出，`status` 仅允许 `candidate` / `active` / `pinned` / `archived`，`limit` 默认 50、上限 200。
- `admin_memory_recall`：`{query, scope?, kind?, limit?}`，只读调试长期记忆召回；`scope` 为空时跨会话查看，`limit` 默认 10、上限 100。它使用独立 `MemoryRecallView`，不改变回合内 `memory_recall` 仅限当前会话/`global` 的作用域约束，也不会写入召回或使用计数。
