# 管理工具

`interface.admin` 提供 15 个 `AdminOnly` 工具：包含只读状态/认知调试、手册读取，以及 4 个显式治理写入工具。

- 情绪调试写入：`drive.emotion` 的 `emotion_set`
- 学习普通写入/审核：`reflection.learning` 的 `learning_teach` / `learning_review`（带审计、restore/delete/supersede 治理语义）
- 长期记忆/学习纠偏与恢复：本插件的 `memory_correct`、`memory_forget`、`memory_restore`、`learning_correct`

## 状态与运行查询

- `admin_status`：健康、插件、模块与 Trace 概况
- `admin_plugins`：插件状态
- `admin_modules`：模块运行上报（状态、计数器、最近活动与错误、详情）
- `admin_logs`：最近结构化日志（`limit` / `level` / `module` / `search`，`limit` 默认 50、上限 500）
- `admin_adapters`：适配器状态、统计与脱敏配置
- `admin_traces`：最近回合 Trace（`limit`，默认 5），包含可选 `Summary`、`Attention` 与 `MemoryRecall` 诊断字段
- `read_manual`：读取插件或工具手册，`target` 形如 `plugin:persona.default` / `tool:time_now`

## 认知调试（只读）

- `admin_emotion`：`{conversation_id}`，查询指定会话当前 PAD 情绪快照。
- `admin_working_set`：`{conversation_id}`，查询指定会话 WorkingSet（最近窗口、摘要、scene、热工具/热记忆、情绪）。
- `admin_learning`：`{scope?, status?, limit?}`，查看学习条目审核列表；`scope` 省略时跨会话列出，`status` 允许 `candidate` / `active` / `pinned` / `archived` / `superseded` / `deleted`，`limit` 默认 50、上限 200。
- `admin_memory_recall`：`{query, scope?, kind?, status?, since?, until?, limit?}`，只读调试长期记忆召回；`scope` 为空时跨会话查看，`kind` 使用规范类型（历史别名读取归一），`status` 仅允许 `active`/`superseded`/`archived`/`deleted`（省略时不限制状态），`since`/`until` 为 RFC3339 并按 `observed_at` 闭区间过滤，`limit` 默认 10、上限 100。结果包含状态、来源事件 ID/消息序号、写入来源、观察/更新时间以及检索分数/片段。
  它使用独立 `MemoryRecallView`；未提供高级过滤参数时保持对旧 `MemoryRecallView` 的兼容，出现 `status`/`since`/`until` 时要求视图实现 `MemoryRecallFilterView`，否则明确报错。它不改变回合内 `memory_recall` 仅限当前会话/`global` 与默认 `active` 的约束，也不会写入召回或使用计数。

## 认知治理（AdminOnly 写入）

所有治理工具都默认以 `call.Conversation.ID` 为 scope；scope 与当前会话不同时必须由管理员显式设置 `cross_scope=true`。非 dry-run 必须设置 `confirm=true`，`dry_run=true` 只校验并返回预览，不写业务表也不写审计表。`target_id` 可兼容别名 `id`，两者同时出现必须一致。治理审计不保存完整正文、完整 ActorID、密码、令牌、Bearer 凭证或私钥；原因截断到约 200 runes 并脱敏，操作者只保存不可逆短摘要。

- `memory_correct`：`{target_id|id, content, scope?, kind?, tags?, source?, confidence?, strength?, frozen?, reason?, cross_scope?, source_event_id?, source_message_seq?, dry_run?, confirm?}`。单事务创建新 active 记忆并通过 `supersedes_id` 指向旧条目，旧条目转 `superseded`；内容与其他条目冲突时拒绝。默认继承旧条目的 kind/tags/source/confidence/strength 与来源信息；新内容必须与旧内容不同。
- `memory_forget`：`{target_id|id, scope?, reason?, cross_scope?, dry_run?, confirm?}`。只把条目改为 `deleted` tombstone，行与纠偏链保留；默认召回/FTS 不再返回，管理查询可用显式 `status=deleted` 查看。
- `memory_restore`：`{target_id|id, scope?, reason?, cross_scope?, dry_run?, confirm?}`。恢复 `archived`/`superseded`/`deleted` 条目为 active；若同一纠偏链的祖先或传递后继仍为 active，或内容冲突，则拒绝恢复以避免双活。
- `learning_correct`：`{target_id|id, scope?, kind?, title?, content?, trigger?, tool_hints?, tags?, confidence?, status?, frozen?, reason?, cross_scope?, source_event_id?, source_message_seq?, dry_run?, confirm?}`。单事务创建新学习条目并把旧条目转 `superseded`；省略的 `kind`/`title`/`content`/`trigger`/`tool_hints`/`tags`/`confidence` 继承旧条目，`status` 省略时默认 `active`，但 kind/content 不能同时与旧条目相同。冲突检查按 `scope + kind + content` 执行，且只允许扩展纠偏链尾，不能在已有后继或 active/pinned 连通分量上分叉。

WebUI 不提供这些写入端点；管理员可通过只读 `/api/cognition/audits` 查看脱敏后的纠偏链与审计摘要。
