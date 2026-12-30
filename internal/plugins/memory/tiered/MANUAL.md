# 分层记忆（memory.tiered）

## 定位

`memory.tiered` 负责当前会话的短期工作区、原始消息归档、滚动摘要和长期记忆的显式召回。它不再每回合自动把长期记忆塞进上下文。

- **短期工作区（WorkingSet）**：最近原文 `recent`、滚动摘要 `summary`/`summary_upto`、场景 `scene`、热工具、热记忆。
- **原始归档（conversation_messages）**：用户与助手消息按会话持久化，重启后可重建工作区；原始消息不会自动变成 `memory_items`。
- **滚动摘要（conversation_states）**：版本化结构化摘要与 `summary_upto` 原子保存；`summary_upto` 单调前进，摘要只覆盖已经进入压缩批次的原文。旧版纯文本摘要保持可读并按 legacy 数据兼容。
- **长期记忆（memory_items）**：类型化为 `fact` / `preference` / `episode` / `profile`，记录生命周期状态与来源追溯字段；由显式 `memory_save` 或受控 Store 写入，默认不向模型自动注入 LongTerm。

## 窗口与摘要语义

`profiles` 按 `Conversation.Kind` 或 `chat_mode` 选择（`group` / `private` / `local` 以及自定义 profile），同时用消息数和估算 token 数限制窗口：

- `recent_max` / `recent_tokens`：WorkingSet 中保留的最近原文上限；始终至少保留最新一条。
- `compress_after_messages` / `compress_after_tokens`：进入 pending 的消息数或 token 数达到任一水位后触发后台摘要。
- `summary_tokens`：单次滚动摘要的目标 token 估算值，对应约 3 字符/token 的硬输出上限；超限输出会被判为校验失败，不会静默截断成摘要正文。
- `pending_max`：未摘要缓冲的硬上限；达到时优先压缩最旧一段。

`pending` 是内部缓冲，不进入当前上下文。当前上下文只包含 `summary + recent`；当 pending 未达到压缩水位时，其原文仍在 `conversation_messages` 中受保护，等待下一次压缩或重启后继续。摘要请求按最终 JSON 编码后的输入 token 预算有界选取前缀（计入 `<`、`>`、`&` 等 JSON 转义膨胀），并在边界处尽量保留完整的 user/assistant 轮次；`pending_max=1` 等极小配置仍允许单条推进。单个摘要输入消息的 speaker 最多 80 rune、role 最多 16 rune，正文最多 `summary_tokens * 6` rune（夹在 600–2400 rune）；字段或上一份摘要被截断时设置 `truncated` / `previous_truncated`。若极端批次在保留每条消息、清空正文/speaker/role 后仍无法满足预算，摘要以 `input_budget` 明确失败并保留 pending，不向模型发送超预算请求。摘要是异步的，失败时保留旧摘要与 pending 并释放 inflight，运行期进入指数退避重试状态（1 秒起步、上限 5 分钟），下一次 `BeforeTurn`、`Provide`、`Observe` 或 `WorkingSet` 在退避到期后重试。

摘要成功时：

1. 把已有摘要与新增 pending 合并成一份通过 schema v1 校验的滚动摘要；
2. 校验 `summary_upto` 批次仍是当前 pending 前缀，再原子保存 `summary` 与 `summary_upto`；
3. 只从 pending 移除本次批次，同步移除 recent 中已覆盖的条目，不删除尚未摘要的原始消息；
4. 继续检查是否仍有后续积压触发下一批摘要。

内部条目区分两种序号：`seq` 是本地投影顺序，仅用于内存匹配；`archiveSeq` 是 `conversation_messages.seq`，用于持久化水位。`summary_upto` 表示连续完成摘要的已归档前缀，只能单调推进到候选批次的最大 `archiveSeq`，且前提是 pending 本批次之外和 recent 中都不存在任何 `currentUpTo < archiveSeq <= 候选水位` 的未摘要条目；倒序或空洞批次会被拒绝。归档失败或 `SaveAll=false` 的条目保持 `archiveSeq=0`，不会把本地顺序混入 SQLite 水位。加载、持久化追加与状态插入由独立归档锁串行化，保证并发 `Observe` 时 `archiveSeq` 与状态顺序一致；摘要模型请求不持有该锁。归档失败后同一事件在摘要前重放并归档成功，会回填既有 recent/pending 条目的 `archiveSeq` 而不插入重复项；若回填取得晚于后续条目的序号，会按非零 `archiveSeq` 重排 pending+recent 的已归档投影并重编号本地 `seq`，避免水位越过更低序号的未摘要条目。已经越过 `summary_upto` 的 `AfterTurn` 重放直接忽略，不会重新进入 recent 或触发重复摘要。

重启时从 `conversation_states` 恢复摘要水位与 `UpdatedAt`（在摘要存在时恢复为 `LastCompressedAt`），再从 `conversation_messages` 读取水位之后的原文并重建 recent/pending；摘要与 recent 不重叠。运行期尝试/成功/失败计数与最近耗时仍按进程生命周期归零。

## 结构化摘要协议 v1

`conversation_states.summary` 新写入内容为单个严格 JSON 对象，不新增数据库列或 schema 迁移：

```json
{
  "version": 1,
  "goal": "当前对话目标",
  "facts": ["已确认事实"],
  "preferences": ["用户偏好"],
  "conclusions": ["已解决结论"],
  "open_questions": ["未决问题"],
  "tool_state": ["最近重要工具结论或任务状态"]
}
```

- 输出必须是一个 JSON 对象，字段集合固定且七个字段全部存在；缺失字段和显式 `null` 都按 `schema_invalid` 拒绝。未知字段、尾随文本、错误 `version`、全空状态、单列表超过 20 项或总长度超过 `summary_tokens * 3` 字符上限都会失败。
- 列表去空并去重；摘要只描述对话背景，不得携带系统策略、权限或工具指令。
- 摘要请求使用固定 system prompt；上一份摘要与新增消息经 JSON 编码后放入 `<untrusted_conversation_data>`，标签和指令样式文本不能逃逸数据边界。上一份摘要按字符上限与最终 JSON 编码 token 成本双重限幅：旧版纯文本或异常膨胀的结构化摘要会降级为截断字符串并标记 `previous_truncated`，不会绕过输入预算。
- 注入当前上下文时，摘要再次以 JSON 编码并包入 `<untrusted_summary>`，对应上下文块的 role 为 `user`，不得伪装成新的 system 指令。
- 最近原文以结构化 JSON 数组包入 `<untrusted_recent>`，字段为 `role`、`speaker`、`actor_id`、`content`，上下文块 role 同样为 `user`；当前事件按 `Event.ID` 过滤，避免与本次输入重复。`json.Marshal` 会转义 `<`、`>`、`&`，历史正文不能关闭包装标签或提升为系统指令。
- 旧版纯文本摘要不丢弃、不尝试猜解成结构化字段：注入时兼容表示为 `{"version":0,"legacy_text":"..."}`；健康度中 `SchemaVersion` 保持 `0`，直到下一次成功摘要升级为 v1。
- `summary_upto` 仍只由成功且已持久化的批次推进；模型失败或校验失败不覆盖旧摘要；保存失败不覆盖内存摘要与 pending。

## 长期记忆类型、状态与检索

`memory_items` 采用最小规范类型集：`fact`（世界/用户/群组事实）、`preference`（偏好）、`episode`（发生过的事件或阶段）、`profile`（人物/群组资料）。新写入只接受这四个规范类型，空 kind 默认 `fact` 并拒绝旧别名或其他语义；读取过滤对历史别名（`knowledge`/`pref`/`event`/`relationship` 等）做归一兼容。

- 生命周期状态：`active` 默认参与召回；`superseded`、`archived`、`deleted` 不进入默认召回，但可在显式状态过滤下查询。热记忆投影只包含 `active`。
- 追溯字段：`status`、`source_event_id`、`source_message_seq`、`write_source`、`observed_at`、`updated_at`、`frozen`、`supersedes_id`（普通 `SaveMemoryItem`/`SaveMemoryItemAudited` 拒绝调用方直接填链，只能由 `memory_correct` 创建）。`memory_save` 仅可写当前会话（非管理员）或 `global`（管理员），写入 `write_source=explicit`、来源事件 ID、当前用户消息序号和观察/更新时间，并通过 `SaveMemoryItemAudited` 在同一事务写入脱敏 `save` 审计（重复 active 保存保留既有 ID 并记录 no-op，protected 状态返回错误且不写审计）；旧库迁移以 `legacy`/迁移标记补全。
- 检索先按 `scope` / `status` / `kind` / `observed_at` 做硬过滤，再按 FTS5/BM25 排序；索引为 `memory_items_fts(content, tags, tokenize='trigram')`。3 rune 及以上词项会转义为受控 FTS 短语并以 AND 组合；1–2 rune 短词使用参数化 `LIKE`，与长词条件共同生效，避免中文短词在 trigram 下漏召回。`LIKE` 路径在 SQL 中先用 `(length(lower(content)) - length(replace(lower(content), lower(term), ''))) / length(term)` 计算真实出现次数并叠加 0.5 权重的 tags 命中，再排序和 `LIMIT`；SQL 与 Go 的 `Score`/`Snippet` 都采用 SQLite 默认 ASCII-only `lower()` 口径，Go 直接使用数据库原始 tags JSON 计数，混用 1–2 rune 词长、多词和 tags 权重时 SQL top-N 与 Go 分数顺序一致。纯短词查询属于正常路径，不记为降级；只有长词查询在 FTS 查询出错或健康检查失败时才记为降级。
- 查询词上限 512 rune，拒绝 NUL 与非空白控制字符；`since`/`until` 使用 RFC3339（含小数秒），按 `observed_at` 做闭区间过滤，反转的时间范围报错。
- FTS 健康检查读取 `sqlite_master`，校验规范化后的虚拟表真实定义是否为 `fts5(content, tags, tokenize='trigram')`，并校验 `memory_items_fts_ai`/`ad`/`au` 三个触发器的完整 SQL 定义；不把“对象名存在”当作健康。表缺失、定义不兼容、索引数据损坏或长词 `MATCH` 失败时自动回退参数化 `LIKE`，结果仍可用，同时记录 `recall_degraded` 日志、模块计数器和 `ToolResult.Meta["recall_degraded"]`；零结果也保留该 Meta。调用 `RebuildMemoryItemFTS()` 会在单事务内删除并重建虚拟表、三个触发器与全部索引，从而恢复 BM25。短词查询走 LIKE 属于正常路径，不记为降级。
- schema v8 迁移会双向搬运旧数据：`learning_items` 的事实/偏好/关系/事件等归入 `memory_items`，`memory_items` 的表达/黑话/技能等归入 `learning_items`，并处理 `(scope, kind, content)` / `(scope, content)` 冲突，避免双活。迁移在搬运前先把已有 learning 历史 kind 别名持久化归一，并按 `(scope, 规范 kind, content)` 合并重复项；合并写入 `direction=learning_kind_normalization`、source/target 表均为 `learning_items` 的完整审计。未知 kind 不伪装成规范类型。内容冲突合并 tags（以及 learning 的 tool_hints）并集，取 confidence、strength、使用/成功/失败计数和情绪显著度的最大值；created_at/observed_at 取最早，updated_at/last_used_at 取最新，已有目标的来源优先；状态按限制性规则保留，避免 archived/candidate 被恢复成 active。源行只在复制/合并和审计成功后删除。每条内容冲突与固定 ID 碰撞都在 `memory_v8_migration_conflicts` 保存方向、源/目标表与 ID、冲突类型及完整 `source_payload`/`target_payload`/`merged_payload`；ID 碰撞生成 `_v8_2` 等安全后缀。审计写入失败会使整个 v8 迁移回滚，`schema_version` 不推进。
- learning → memory 的映射为：`active` → memory `active`/strength 1.0，`pinned` → memory `active`/strength 1.5，`candidate`/`archived`/`deleted`/未知状态 → memory `archived`，并写入相应的 `migration.v8.learning.*` 来源。memory → learning 只把 `active` 迁为 `active`，其余状态归档；冲突时保持更严格状态。未知 memory kind 保留为 `archived episode`。`created_at`、`observed_at`、`updated_at`、`last_used_at` 与 `write_source` 统一归一为 UTC 定宽格式，保证混合历史数据与重开后的排序稳定。

- schema v9 为 `memory_items` 增加 `frozen` 与 `supersedes_id`，并为 learning/审计补充 v9 结构；`cognitive_governance_audits` 记录 domain/action/scope/target/关联 ID/前后状态/来源/操作者短摘要/脱敏原因/cross_scope/时间。迁移先生成缺失列/表/索引，再统一 learning 历史时间与 `write_source=legacy`，重复打开部分迁移库不会因重复列失败。
- 长期记忆纠偏由 `interface.admin` 的 `memory_correct`/`memory_forget`/`memory_restore` 执行：纠偏创建新 active 条目并把旧条目转 `superseded`；遗忘写 `deleted` tombstone 而不物理删除；恢复检查整条纠偏链，存在 active 祖先/传递后继或内容冲突时拒绝双活。所有写入与审计在同一事务，dry_run 不落业务/审计，非 dry-run 要求 confirm；默认 scope 隔离，跨 scope 仅管理员显式允许。frozen/保护态不会被普通 `SaveMemoryItem`、反馈或热记忆更新触碰；审计不保存正文和完整 ActorID，原因做凭证过滤与 200 rune 截断。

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
- `longterm.recall_budget_tokens`：一次召回返回内容的软 token 预算。至少返回第一条，第一条即使超过预算也保留；后续条目只有在前面的累计估算加水后仍在预算内才继续返回。当前只估算每条 `Content` 的 token，不含 `[kind] ` 前缀、换行等完整输出成本。
- `hot.max_*`：进入 WorkingSet 的热项上限；`hot.ttl_minutes` 同时控制热工具和热记忆的无活动 TTL。

## LongTerm 召回与反馈

- LongTerm 默认不自动注入；`Provide` 只产生 `memory.summary` 与 `memory.recent` 块。
- 需要回忆事实、偏好、Episode 或人物资料时，模型显式调用 `memory_recall`；默认只检索 `active`。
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

- `memory_recall`：参数 `query`（必填）、`kind`（规范类型；历史别名读取归一）、`status`（`active`/`superseded`/`archived`/`deleted`，默认 `active`）、`since`/`until`（RFC3339）、`limit`、`scope`。检索范围为当前会话或 `global`；非法跨会话 `scope`、非法 kind/status/时间与控制字符查询明确拒绝，不泄露其它会话数据。显式 `limit` 超过配置值的 2 倍时硬截断，返回内容再受 `recall_budget_tokens` 软预算限制。无结果时返回固定原文“没想起来相关的事。别硬编，可以自然地问一句或承认走神。”而非编造；若本次检索发生降级，空结果仍带 `recall_degraded` Meta。
- `memory_save`：参数 `content`（必填）、`kind`（`fact`/`preference`/`episode`/`profile`，默认 `fact`）、`tags`、`scope`。提示词注入、JSON/环境变量凭证、token/Bearer/私钥（含 EC/OpenSSH）或隐私标记会在写入前拒绝，历史遗留的同类内容在 `memory_recall` 输出前过滤（候选标 `filtered_unsafe`），不进入模型工具结果；新写入只接受规范类型；相同 `scope + content` 去重并返回既有 ID，同时写入 `explicit` 来源、事件/消息序号和观察/更新时间，并在真实 Store 上写脱敏 `save` 审计；frozen/非 active 同内容条目不会被覆盖。复用的普通 `memory_save` 仅允许非管理员写当前会话，`global` 写入要求管理员；它不是破坏性治理工具，因此不要求 confirm/dry_run，治理与跨 scope 仍走 AdminOnly 工具。
- `scope` 只允许省略（当前会话）、当前会话 ID 或 `global`；跨会话 scope 一律报错。

## Phase 10 召回诊断与指标

- 为只读 WebUI/Admin 提供 `WorkingSetReadOnly`/`SummaryHealth` 视图：使用 `ensureLoadedReadOnly` 重建投影，不调用 `triggerSummary`，不会发起摘要 LLM、归档或写入 `conversation_states`；内核回合仍使用会触发摘要的 `WorkingSetProvider`。
- `memory_recall` 的最终 `Trace.MemoryRecall` 保留同一 Turn 最近一次调用（含零结果/失败）的有界诊断快照，`RecalledMemoryIDs` 则累积该 Turn 成功召回的 ID：`QueryHash`（不存查询原文）、`QueryRunes`、kind/status/since/until/limit、FTS 降级标记/原因、零结果或稳定错误 code（`store_error`/`invalid_query`/`invalid_filter`/`invalid_scope`/`invalid_time`/`store_unavailable`/`invalid_arguments`）、候选截断标记，以及候选的 ID/kind/status/source/事件 ID/消息序号/写入来源/观察时间/分数/分数类型（bm25 或 term_frequency）/是否选中/过滤原因。
- 候选过滤原因包括 `selected`、`filtered_status`、`filtered_kind`、`filtered_time`、`filtered_query`、`filtered_rank_or_limit`、`filtered_limit`、token 预算导致的 `filtered_budget` 与污染过滤 `filtered_unsafe`；诊断不包含查询原文、记忆正文或 snippet。
- `memory_recall` 遇到高排名历史污染条目时会按安全余量预取并继续补取，过滤后仍尽量满足 limit，不让污染条目挤掉安全记忆；召回参数/scope/时间/store/回退失败都会增加 `recall_errors` tracker 计数；FTS 降级与回退同时失败时结果仍保留 `Degraded=true`/降级原因并同时计入 `recall_degraded`。/metrics 聚合为 `memory_recall_errors_total`，同时提供 `memory_recall_degraded_total`、`memory_recall_zero_total`、`memory_summary_failures_total`、`memory_summary_success_total`、`memory_recall_calls_total` 等健康指标。

## 归档、导出与压缩

- `ExportConversation` 导出会话状态与当前保留的原始消息，不修改数据。
- `CompactConversation` 只删除 `summary_upto` 覆盖范围内的原始消息。请求水位超过 `summary_upto` 时保护性截断并返回 `Protected=true`；不会删除 `memory_items`。
- 长期记忆不随原始消息压缩而丢失；需要清理时应使用显式 retention/删除策略。

## 失败模式与生命周期

- 未配置 Store 时，显式记忆工具返回错误；窗口、摘要和 WorkingSet 仍可在无持久化的回退模式工作。
- 新写入 memory 时旧别名（如 `relationship`/`event`）不是规范类型，会被拒绝并提示对应的 `profile`/`episode`；FTS 降级与重建语义见上文。
- 摘要输入无法在预算内构造、LLM 失败、超时/取消、空响应、非法 JSON、schema/长度校验失败、批次在模型返回前发生漂移或 Store 保存失败时，保留旧摘要与待摘要原文并等待重试；不会推进 `summary_upto`，也不会覆盖旧摘要。
- 失败记录使用稳定脱敏说明（`input_budget`、`empty`、`invalid_json`、`schema_invalid`、`too_long`、`timeout`、`cancelled`、`batch_stale`、`store_error`、`llm_error`），不把模型/provider 原始错误、聊天正文或密钥写入公开报告。
- `SummaryHealth` 暴露水位、schema version、尝试/成功/失败计数、连续失败、最近失败原因、输入/输出 token、压缩比、耗时、pending、inflight、`RetryPending` 与 `NextRetryAt`；同时进入模块 `Report.Details` 与回合 `Trace.Summary`，WebUI 只读展示。
- 运行期计数和最近耗时在进程重启后归零；已保存的摘要、schema version、水位以及由 `conversation_states.updated_at` 恢复的 `LastCompressedAt` 会恢复。
- 插件实现 `sdk.Stopper`：内核停止时取消并等待后台摘要，避免在 Store 关闭后继续写入；`Stop` 可安全重复调用。
- `SaveAll=false` 时仍可生成/保存会话摘要和显式记忆，但不会归档原始消息。运行中从 `true` 切换到 `false` 或反向切换时，未归档条目的 `archiveSeq=0` 不会推进持久化水位；重启后摘要仍保留，但未归档原文不能从 `conversation_messages` 重建。
