# Icarosu 极简大脑（Brain）规格

> 配套：[docs/PLAN-BRAIN.md](PLAN-BRAIN.md) 是实施计划；本文记录**落地后的内核边界与契约**。

## 1. 一句话

内核只做：收事件 → 组织上下文 → 决策 → LLM（含工具循环）→ 治理 → 渲染 → 发动作 + Trace/调度/插件生命周期。
人格、行为、额外输入、额外输出全部是插件；插件即 Go 类型，实现哪个接口就挂到回路哪个节点。

## 2. 内核边界（`internal/kernel`）

保留：

- 事件接入、去重、同会话串行调度（`Scheduler`）
- 固定回合回路（`TurnEngine.Run`）
- 上下文组装与 token 预算（`context.max_tokens` 接入 `Kernel.Options.MaxContextTokens`；超预算按块截断，耗尽后省略）
- 工具注册、执行、选择（`toolRegistry`、`ToolSelector`）
- LLM 单轮调用 + 工具循环（`runToolLoopWith`）
- 治理 / 渲染 / 动作路由（`Policy`、`OutputPolicy`、`Renderer`、`actionRouter`）
- 通用后台任务执行器（`Runner`）、子 Agent（`Agent`）与事件回投（`Emit`、`EmitAfter`）
- Trace / metrics / health
- 插件注册与生命周期（`Register`、`Start`、`Stop`）

不包含：人格/情绪/工作集/学习的策略实现（仅保留通用快照与 Provider 契约）、`Host` 服务定位器、YAML 清单与 capability 注册表、权限声明、插件启停/热重载、平台概念（QQ、group_id、CQ 码）。

## 3. 回合回路（固定顺序）

```
Adapter ──event──▶ Scheduler（同会话保序）
   └─▶ Kernel.HandleEvent
         ├─ 去重 / metrics
         ├─ Observers（旁路输入：记录、成员同步、偷图、记忆归档、学习采样、情绪触发）
         └─ TurnEngine.Run:
              1. TurnHooks.BeforeTurn
              2. 认知快照（WorkingSet / Emotion / Learning Provider，失败 fail-open）
              3. ContextProviders（Priority 降序，token 预算）→ Turn.Blocks
              4. Policies（准入拦截：filter / safety）
              5. Decider（attention；缺省=私聊/@ reply，其余 observe；defer 通过 Emitter.EmitAfter 延迟重投）
              6. 若 reply → generate：Responder 或默认 LLM.Complete + 统一 ToolSelector + 内核工具循环
              7. OutputPolicies（safety；命中后先 OutputSanitizer 改写，再 LLM 重写一次，仍失败才静默）
              8. Renderer → []Action（缺省=纯文本 Action）
              9. ActionSink → Adapter.Send
             10. TurnHooks.AfterTurn
             11. Trace 入环形缓冲
```

`Turn`：`ID`、`Event`、`Blocks`、`Tools`、`Decision`、`Actions`、`Trace`，以及回合级只读认知快照 `Working`、`Emotion`、`Learning`。`Turn.Tools` 记录最终交给 LLM 的工具集。

## 4. 插件契约（`internal/sdk`）

```go
type Plugin interface { ID() string }
type Starter interface { Start(ctx context.Context) error }
type Stopper interface { Stop(ctx context.Context) error }
type HealthChecker interface { Health(ctx context.Context) Health }
```

行为接口：`AdapterProvider`、`Observer`、`TurnHook`、`ContextProvider`、`Policy`、`OutputPolicy`、`Decider`、`Renderer`、`ToolProvider`、`ToolSelector`、`Responder`。

认知快照接口：`WorkingSetProvider`、`EmotionProvider`、`LearningProvider`；管理调试可选只读接口为 `CognitiveView`（`WorkingSet` / `Emotion` / 按 `scope,status,limit` 列出 `Learning`）、`MemoryRecallView`（按 `scope,query,kind,limit` 只读检索长期记忆）与兼容扩展 `MemoryRecallFilterView`（增加 `status`/`since`/`until` 过滤）、`WorkingSetReadOnlyView`（无摘要副作用的只读工作区投影），以及 Phase 10 的 `DiagnosticView`（`DiagnosticSnapshot` 只读脱敏诊断）；它们与 `AdminView` 分开，避免迫使现有只读视图实现额外方法。旧视图只需实现 `MemoryRecallView`；管理查询出现高级过滤参数时要求 `MemoryRecallFilterView`，否则明确报错。`MemoryRecallView` 的空 scope 可跨会话排查；回合内 `memory_recall` 仍被限制在当前会话或 `global`。

单例接口（`Decider`、`Renderer`、`Responder`、`ToolSelector`、`WorkingSetProvider`、`EmotionProvider`、`LearningProvider`）在 `Register` 阶段检查冲突；插件依赖通过构造器显式注入，没有 `Host` 与 `Init`。

Provider 失败或 panic 时，内核记录 `Trace.Errors`（`provider.working_set` / `provider.emotion` / `provider.learning`）并继续执行，不阻塞主回合。Trace 还会记录 `Tier`、`WorkingSummaryTokens`、`WorkingRecentTokens`、`Summary`（摘要 schema、水位、成功/失败计数、失败 code/reason、压缩比、耗时、pending 与重试状态）、`EmotionBefore`/`EmotionAfter`、`ToolSelection`（`Selector` / `Kept` / `Dropped` / `Reasons` / `RankingReasons` / `Limit` / `Fallback`）与 `RecalledMemoryIDs`；`AfterTurn` 钩子失败不会覆盖回合结果，最终 Trace 和 latency 以钩子执行后的状态为准。

### 4.1 LLM 与工具循环

```go
type Response struct {
    Content   string
    Reasoning string
    ToolCalls []LLMToolCall
}
type LLM interface {
    Chat(ctx context.Context, messages []Message) (string, error)
    Complete(ctx context.Context, messages []Message, tools []ToolDefinition) (Response, error)
}
```

工具循环由内核负责：`messages = blocks + user(eventText)` → 统一 `ToolSelector` → 全局 `MaxSelectedTools`（默认 16）截断 → 最多 `MaxToolRounds`（默认 5）轮；工具错误回填 `"tool error: ..."`，权限拒绝统一回填 `"tool error: permission denied"`，不中断回合。

工具选择的内核边界：按注册顺序保持稳定；`Tags` 含 `critical` 的工具永不被 cap 或 selector 移除，若 selector 输出漏掉 critical 工具则按注册顺序补回；非 critical 工具受全局 cap 约束。selector 出错或 panic 时 fail-open 回退全量（仍保留 critical/cap 边界）。Trace 的 `ToolSelection` 记录 `Selector`、`Kept`、`Dropped`、`Reasons`、`RankingReasons`、`Limit`、`Fallback`：`Reasons` 保存 critical/cap/fallback/not_selected 等执行语义，`RankingReasons` 保存排序依据（critical、emotion tag/亲和度、learning 置信度、hot 权重或 neutral）。

`Tool.AdminOnly` 取代 `Tool.Permissions`，内核用 `call.Actor.IsAdmin` 门控。

### 4.2 记忆与认知插件

- `memory_recall`：`{query, kind?, status?, since?, until?, limit?, scope?}`，按 scope 检索；`kind` 使用规范类型（历史别名读取归一），`status` 默认 `active`，`since`/`until` 为 RFC3339 并按 `observed_at` 过滤。召回只记录 ID，不更新使用次数/强度；只有 `memory_recall` 成功后同回合又出现成功下游工具时，`AfterTurn` 才写入正反馈；`Trace.RecalledMemoryIDs` 记录召回 ID。
- `memory_save`：`{content, kind?, tags?, scope?}`，`kind` 默认 `fact`，`source=explicit`、默认 `confidence=0.9`，并写入来源事件 ID/消息序号、写入来源、观察与更新时间；写入边界与召回输出均阻断/过滤提示词注入、凭证与敏感标记，历史污染条目以 `filtered_unsafe` 诊断原因排除且不进入模型工具结果。真实 Store 走 `SaveMemoryItemAudited`，在业务写入同一事务记录脱敏 `save` 审计；重复保存 active 内容保留既有 ID 并留下 no-op 审计，protected 内容返回错误且不写审计。它是当前会话的显式模型保存工具，保留 Phase 8 的非 AdminOnly 兼容例外：非管理员只能写当前会话，`global` 写入仅管理员允许；破坏性治理及跨 scope 治理仍一律走 AdminOnly 工具。
- `memory_recall`/`memory_save` 的 `scope` 仅允许当前会话或 `global`；`memory_items` 对 `(scope, content)` 唯一去重，`learning_items` 对 `(scope, kind, content)` 唯一去重。
- `memory_items` 最小类型集为 `fact`/`preference`/`episode`/`profile`，生命周期状态为 `active`/`superseded`/`archived`/`deleted`。新写入只接受规范类型并拒绝旧别名；读取过滤兼容历史别名，`hotMemories` 只投影 `active`。
- LongTerm 检索先做 scope/status/kind/observed_at 硬过滤，再走 FTS5/BM25（`memory_items_fts(content, tags)`，trigram 分词）；3 rune 以上词项转义为受控短语，1–2 rune 短词用参数化 `LIKE`，SQL 先在 `LIMIT` 前按词频/tag 权重排序。LIKE 词频通过字符差除以词长计算真实出现次数（tags 命中权重 0.5），SQL 与 Go 的 `Score`/`Snippet` 统一采用 SQLite 默认 ASCII-only `lower()` 口径，Go 直接对数据库原始 tags JSON 计数，保证 SQL top-N 与返回分数排序一致。健康检查会校验虚拟表的实际定义（列与 `tokenize='trigram'`）以及 insert/delete/update 三个同步触发器的真实 SQL，而非只检查对象名；健康检查或 `MATCH` 查询失败时显式降级为参数化 `LIKE`，通过 `Degraded`/`recall_degraded`、日志、模块计数器和 `ToolResult.Meta` 暴露，零结果分支同样保留降级 Meta。`RebuildMemoryItemFTS()` 是显式恢复路径，可重建索引与触发器并恢复 BM25。
- 显式 `memory_recall` 的 `recall_budget_tokens` 是软预算：至少返回第一条，第一条即使超预算也保留；当前仅按 `Content` 估算 token，不计 `[kind] ` 前缀与换行等完整输出成本。
- schema v8 为 `memory_items` 增加状态与追溯字段、FTS 与召回索引，并执行 memory/learning 双向迁移与冲突合并。迁移先归一已有 learning 的历史 kind 别名，按 `(scope, 规范 kind, content)` 合并重复项并写入 `direction=learning_kind_normalization` 审计（源/目标均为 `learning_items`）；learning 的普通读取与反馈路径同样归一旧别名，未知 kind 不伪装成规范类型而仅规范为小写。双向内容冲突时合并 tags（以及 learning 的 tool_hints）并集，取 confidence、strength、使用/成功/失败计数和情绪显著度的最大值；created_at/observed_at 取最早，updated_at/last_used_at 取最新，已有目标的来源优先，同时保持更严格状态。源行只在复制/合并与审计成功后删除；完整 source/target/merged payload 与固定 ID 碰撞写入 `memory_v8_migration_conflicts`，ID 碰撞追加 `_v8_N` 后缀，审计写入失败会回滚整个 v8 迁移。learning `active`/`pinned` 分别映射为 memory `active` strength 1.0/1.5，`candidate`/`archived`/`deleted`/未知状态映射为 `archived`；反向只把 memory `active` 迁为 learning `active`，其余归档。未知 memory kind 归档为 `archived episode`；`created_at`/`observed_at`/`updated_at`/`last_used_at` 与 `write_source` 统一归一为 UTC 定宽格式。

- schema v9 为 `memory_items`/`learning_items` 增加 `frozen` 与 `supersedes_id`，为 learning 补充 `source_event_id`/`source_message_seq`/`write_source`/`observed_at`/`updated_at`，并新增 `cognitive_governance_audits` 集中审计表。v9 迁移在事务内探测并补齐缺失列、审计表与治理索引，旧 learning 时间统一为 UTC 定宽格式、空写入来源回填 `legacy`；重复打开部分迁移库保持幂等，`schema_version` 最终推进到 9。
- 认知治理以“新条目引用旧条目、旧条目转 `superseded`”为最小纠偏模型：`memory_correct`/`learning_correct` 在单事务中创建新 active 条目并把旧条目条件更新为 `superseded`；`memory_forget` 只写 `deleted` tombstone，不物理删除；`memory_restore` 与 `learning_review` 的 restore 路径可恢复保护态，并在整条 supersede 连通分量（祖先、传递后继与兄弟分支）存在 active/pinned 条目时拒绝双活；`frozen`、`pinned`、`superseded`、`deleted` 不会被普通 upsert、反馈、自动归档或合并触碰。普通 `SaveMemoryItem`/`SaveLearningItem`（含审计版本）拒绝调用方直接设置 `supersedes_id`，纠偏链只能由治理纠偏方法在事务内创建；所有治理写入支持 `dry_run` 预览，非 dry-run 必须显式 `confirm=true`；默认限制当前会话 scope，只有管理员显式 `cross_scope=true` 才能跨 scope，且审计记录 `cross_scope=1`。
- 审计在业务变更同一事务内写入，审计失败会回滚业务；审计仅保存域、动作、scope、目标/关联/被替代 ID、前后状态、来源事件/消息序号、操作者短摘要、脱敏原因与时间。完整 ActorID 只保存 SHA-256 前 12 位 hex；原因限制约 200 runes，过滤密码/API key/access/refresh token/`Bearer`/常见 token 前缀/私钥材料，并替换审计上下文中出现的条目正文。读取审计路径再次做同样脱敏，不返回原始正文或凭证。

`memory.tiered` 已实现分层工作区：用户/助手消息写入 `conversation_messages`，版本化结构化摘要（schema v1：goal/facts/preferences/conclusions/open_questions/tool_state）与单调 `summary_upto` 写入 `conversation_states`，重启时按水位重建 recent/pending。`pending` 是不注入上下文的内部缓冲；当前上下文只包含摘要和 recent，二者分别以 `user` role 的 `<untrusted_summary>` / `<untrusted_recent>` JSON 数据注入，当前事件不会在 recent 中重复。摘要输出必须包含全部固定字段，缺失字段与显式 `null` 都会被拒绝；输出再经严格 JSON、数组与长度校验。摘要输入按最终 JSON 编码成本选批，计入 `<> &` 转义膨胀，并限制 speaker（80 rune）、role（16 rune）、正文和上一份摘要；无法在不丢消息的前提下满足预算时失败并保留 pending。摘要失败保留旧摘要与 pending，公开失败原因使用稳定脱敏 code，并按 1 秒起步、5 分钟封顶退避重试；`batch_stale` 会释放 inflight 且不覆盖旧摘要。`summary_upto` 只由成功持久化且构成安全连续前缀的 `archiveSeq` 推进，不混入本地投影顺序或未归档条目；推进前会同时检查 pending 剩余项与 recent，批次外的更低序号未摘要条目会阻止水位越过。归档失败后的同事件重放可回填既有条目的 `archiveSeq`；若回填形成倒序，会按 `archiveSeq` 重排已归档投影并重编号本地 `seq`，已摘要水位的 `AfterTurn` 重放不会重新进入 recent。LongTerm 默认不自动注入；`memory_recall` 显式检索，召回不等于使用。热工具来自 `tool_usage`，热记忆按使用次数、强度、情绪显著度、recency 和 `hot.ttl_minutes` 排序，话题切换后过滤无关热项。插件实现 `Stop` 取消并等待后台摘要。`memory.recent` 插件仍是无 Store 时的轻量回退；有 Store 时 `reflection.summarizer` 不注册。

`reflection.learning` 已实现统一学习闭环：按 `sample_every` 采样并在模型调用前后阻断敏感信息/提示词污染；条目按 `candidate`/`active`/`pinned`/`archived`/`superseded`/`deleted` 生命周期管理，支持成功/失败 confidence 强化、自动归档和 `learning_teach`/`learning_review` 人工审核。自动抽取与技能抽取复制并保存事件 ID、ActorID 的短摘要、OccurredAt、原始消息序号与 `write_source=auto_extract|skill_extract`；教学写入 `write_source=manual_teach`。真实 Store 优先走 `SaveLearningItemAudited`/`SetLearningStatusAudited` 审计路径，旧式最小 fake 保持回退。新写入只接受 `expression`/`jargon`/`skill`（`learning_teach` 默认 `expression`），memory 类型及旧别名明确拒绝；历史类别只保留迁移/读取兼容。candidate 技能通过真实成功工具链的 `ToolHints` 验证，达到 `promote_after_success` 后晋升 active；`LearningProvider` 返回当前会话 active/pinned 条目供回合快照与统一工具选择，`ContextProvider` 按 trigger 注入技能并保持参考边界。标准包有统一学习 Store 时只注册本插件，仅在无 Store 的回退路径保留 `stylelearn`/`jargonlearn`。

`drive.emotion` 已实现持久化 PAD 情绪：关键词快轨与异步 LLM 慢轨共同更新每会话状态，状态懒加载并写入 `emotion_states`；每次读取/更新前按 `decay_minutes` 衰减，更新受 gain、`max_delta` 和范围 clamp 约束，`debug_volatile` 仅影响缺省数值参数（默认大波动、生产可显式收敛）。`BeforeTurn` 提交时间衰减，`EmotionProvider` 在回合快照中返回同一状态；`AfterTurn` 根据工具成功/失败更新 PAD 并写入 Trace `EmotionAfter`，慢轨取消、Stop 与晚到回调均有边界保护。`ContextProvider` 以 Priority 90 注入高优先级情绪风格块，只影响表达，不改变 safety/filter/governance 或工具权限。`SelectTools` 与 `ToolSelectionReasons` 按 critical、情绪 tag/显式亲和度、`Learning.ToolHints`、热工具统一排序；selector 返回完整排序，由内核统一执行 cap 与 fail-open。memory 召回反馈保持固定 strength 增量，salience 按情绪强度与 arousal 提升并设上限，非法浮点按中性处理。`emotion_set` 为 AdminOnly 调试工具。

### 4.3 管理调试面（Admin / WebUI）

`interface.webui` 在既有管理 API 外提供只读认知端点：`GET /api/emotion?conversation_id=`（当前 PAD 快照）、`GET /api/memory/working?conversation_id=`（WorkingSet）、`GET /api/learning?scope=&status=&limit=`（学习审核列表，status 允许 `candidate/active/pinned/archived/superseded/deleted`，limit 上限 200）、`GET /api/cognition/audits?domain=&scope=&target_id=&cross_scope=&limit=`（脱敏治理审计，domain 为空或 `memory`/`learning`，limit 默认 50 上限 200；缺少可选 `CognitiveAuditView` 返回 501）。未知 conversation 的情绪查询可能返回中性初态或触发懒加载，不构成额外权限边界。所有只读认知端点（以及 `/healthz`、`/metrics` 等只读路由）只接受 `GET`/`HEAD`，其它方法返回 `405` 与 `Allow: GET, HEAD`；适配器启停/配置等既有写端点继续按 `POST`/`PUT`/`PATCH` 处理。内部错误只记录服务端日志，响应统一为泛化 JSON 错误。页面用结构化卡片展示 Trace，并对动态字段使用 `textContent` / `esc()`，日志级别 class 使用白名单，避免 DOM XSS。

安全边界：非回环 `addr` 必须配置 `token`；设置 token 后除 `/` 与 `/healthz` 外的 API 均需 `Authorization: Bearer`；未设置 token 时写操作返回 403；写请求校验 `Origin` 与请求 `Host` 的 same-origin。响应附带 `Content-Security-Policy`、`X-Content-Type-Options`、`X-Frame-Options`、`Referrer-Policy`，API 响应 `Cache-Control: no-store`。same-origin 依赖请求 `Host`，反向代理部署需明确并保持 Host 边界。

`interface.admin` 共提供 15 个 AdminOnly 工具：`admin_status`、`admin_plugins`、`admin_modules`、`admin_logs`、`admin_adapters`、`admin_traces`、`read_manual`，只读认知调试 `admin_emotion`、`admin_working_set`、`admin_learning`、`admin_memory_recall`，以及认知治理 `memory_correct`、`memory_forget`、`memory_restore`、`learning_correct`。治理工具默认使用当前会话 scope，支持 `dry_run`/`confirm`/`cross_scope`；跨 scope 仅管理员显式允许。情绪状态写入仍由 `emotion_set` 承担，学习普通教学/审核由 `learning_teach`/`learning_review` 承担。`admin_memory_recall` 使用独立 `MemoryRecallView`，支持 `status`/`since`/`until` 高级过滤（要求 `MemoryRecallFilterView`，旧视图在无高级参数时仍兼容），scope 为空时跨会话排查，status 省略时不限制状态；它不改变回合内 `memory_recall` 的 scope 与默认 active 约束。

Phase 10 的只读诊断面由 `sdk.DiagnosticView` 提供：`GET /api/cognition/diagnostics?conversation_id=&audit_limit=` 返回脱敏 `DiagnosticSnapshot`。快照汇总当前/最近 `SummaryHealth`（水位、尝试/成功/失败、稳定失败 code、token/压缩比/耗时/pending；原始失败 reason 文本默认省略）、最新 Trace 的 `Attention`（shadow/active 假设与实际决策、冷却/连续/窗口预算与延迟）、`MemoryRecall`（QueryHash/QueryRunes、过滤条件、降级/零结果/错误、候选 ID/状态/来源/分数/selected/过滤原因）以及 scope 内脱敏审计/纠偏摘要。默认剔除聊天正文、消息内容、工具输出、原始日志、prompt、密钥、完整会话/用户标识、自由文本排序/失败原因和审计原因；需要关联的记录 ID 统一哈希，枚举字段走白名单，稳定 code 保留，并携带 `Omitted` / `Missing` / `Truncated`（含 `AuditsTruncated`）标记。诊断快照只调用只读 `SummaryHealthView`，不会触发摘要 LLM 或数据库写入。`Trace.MemoryRecall` 为可选指针，旧 Trace/旧插件零改动可反序列化。`/metrics` 额外聚合摘要失败、召回降级/零结果/错误、attention defer/预算/冷却拒绝/shadow 分歧、认知纠偏/遗忘/恢复/教学/审核/保存/抽取与跨 scope 审计计数。

### 4.4 通用后台 Runner、子 Agent 与事件

```go
type Job struct {
    Name      string
    CancelKey string        // 同 key 新任务替换旧任务
    Deadline  time.Duration
}
type Runner interface {
    Go(ctx context.Context, job Job, fn func(ctx context.Context) error) (cancel func())
}
type Agent interface {
    Go(ctx context.Context, req AgentRequest, done func(AgentResult)) (cancel func())
}
type Emitter interface {
    Emit(ctx context.Context, ev Event) error
    EmitAfter(ctx context.Context, delay time.Duration, ev Event) error
}
type Responder interface {
    ID() string
    Respond(ctx context.Context, turn *Turn) (string, error)
}
```

- 上下文块按 Priority 降序进入预算：人格提示词、学习/表达记忆、`memory.summary`、`memory.recent`、复读提醒、场景约束与动态情绪等。LongTerm 默认不自动注入，只有显式 `memory_recall` 才会检索长期记忆。
- **`Runner` 是通用的**：只负责有界并发（`RunnerWorkers`，默认 4）、`CancelKey` 替换、`Deadline` 超时、panic 隔离、`Stop` 取消并等待；不关心任务内容。插件用 `Runner.Go(ctx, sdk.Job{...}, fn)` 提交任意后台计算（如情绪慢轨评估）。
- **子 Agent 只是 `Runner` 的一种用途**：`sdk.Agent` 在 `Runner` 之上提供 `AgentRequest{Name, Conversation, Actor, ParentTurn, CancelKey, Messages, Tools, MaxRounds, Deadline, NextContext}`，由内核复用同一套 LLM + 工具循环生成文本；`AgentResult{Text, Trace, Err}` 返回给调用方。
- `Runner` 与 `Agent` 都由内核在 `kernel.New` 后提供（`k.Runner()` / `k.Agent()`），`Stop` 时先取消并等待所有后台任务。
- 并行计算、串行状态；所有对外输出走回合回投。
- 子 Agent 的 `AgentResult.Trace` 带 `ParentTurnID`、`JobName` 并进入 `RecentTraces`。
- 子 agent 结果事件必须自包含 `Conversation/Actor/Self/Parts`；`Meta` 带 `parent_turn`、`agent`、`gen`，内核不解析。
- `Stop` 顺序：取消 Runner 并等待 → 停定时器 → 关闭调度器/适配器 → 逆序停插件。
- 指标：`jobs_started_total`、`jobs_failed_total`、`jobs_dropped_total`。

## 5. 插件接口表

| 插件 | 实现接口 | 说明 |
|---|---|---|
| `adapter.local` | `AdapterProvider`（`Start/Stop`） | **默认**本地直接循环：stdin 每行一条消息，回复写 stdout；支持 `/help`、`/clear`、`/exit` |
| `adapter.onebot` | `AdapterProvider`（`Start/Stop` + `Reporter`） | OneBot v11 接入（`serve` 模式装配，可在 WebUI 中动态启停/重启/修改配置并持久化），提供 `MemberDirectory`，客户端内嵌在 adapter 包内 |
| `persona.default` | `ContextProvider`（Priority 100 / Budget 500） | 人格提示词：`system_prompt` 优先，否则由结构化人格字段拼出 |
| `memory.recent` | `ContextProvider` + `Observer` + `TurnHook` | 最近消息窗口（含助手回复；无 Store 时作为 tiered 的回退） |
| `memory.tiered` | `ContextProvider` + `Observer` + `TurnHook` + `ToolProvider` | 分层记忆、schema v1 摘要、类型化 LongTerm 与 FTS5/BM25 检索、`memory_recall`/`memory_save`；schema v9 治理元数据与脱敏审计由 Store/Admin 治理路径写入 |
| `reflection.learning` | `LearningProvider` + `ContextProvider` + `Observer` + `TurnHook` + `ToolProvider` | 学习条目六态生命周期、来源证据与审计写入、采样抽取、工具链验证、`learning_teach`/`learning_review`（含 restore/delete/supersede 治理动作）；新写仅 `expression`/`jargon`/`skill` |
| `drive.emotion` | `EmotionProvider` + `ContextProvider` + `Observer` + `TurnHook` + `ToolSelector` + `ToolSelectionReasoner` + `ToolProvider` | 持久化 PAD 快慢轨（慢轨用 `Runner.Go`）、衰减/增益、风格块、统一工具排序、`emotion_set`（AdminOnly） |
| `drive.attention` | `Decider` | 私聊/本地/@/关键词/`agent.result` 为硬触发；群聊软判定支持 `off`/`shadow`/`active`、概率、冷却、连续主动上限、滑动窗口预算；拒绝使用带 `CancelKey` 与有界 `MaxAttempts` 的 `DecisionDefer`，Trace/Report 记录决策快照；默认 `off` |
| `drive.respond` | `Responder` | 拖延 + 深度思考（用 `Agent.Go`）+ `agent.result` 透传 + generation 丢弃 |
| `governance.filter` | `Policy` | 群/用户白名单或黑名单 |
| `governance.safety` | `Policy` + `OutputPolicy` + `OutputSanitizer` | 违禁词；出站可替换为 `***` 降级发送 |
| `renderer.default` | `Renderer` | 文本 Action |
| `tool.time` / `tool.system` | `ToolProvider` | 内置工具 |
| `interface.admin` | `ToolProvider` | 15 个 AdminOnly 工具：`admin_*`、`read_manual`、只读认知调试 `admin_emotion`/`admin_working_set`/`admin_learning`/`admin_memory_recall`，以及治理 `memory_correct`/`memory_forget`/`memory_restore`/`learning_correct`；写入工具均为 dry_run/confirm/scope 边界 |
| `interface.webui` | `Start/Stop` + `Health` + `Reporter` | 内置 Web 管理台与 API：状态/模块/日志/插件/结构化 Trace、适配器启停与配置持久化、`/api/emotion`、`/api/memory/working`、`/api/learning`、`/api/cognition/audits`；认知端点只读 GET/HEAD，token/loopback/same-origin/安全响应头边界不变 |
| `reflection.replylog` | `TurnHook` + `ContextProvider` + `Observer` | 记录最近助手回复，检测连续复读口癖并注入风格提醒 |
| `reflection.membersync` / `steal` / `summarizer` / `stylelearn` / `jargonlearn` | `Observer` 等 | 旁路输入 |

## 6. 配置与启动装配

- 配置拆分为 `configs/core.yaml`（核心 + 内置插件 `plugins.<id>`）与 `configs/providers.yaml`（providers + llm/vlm 选择）；第三方插件配置放 `configs/plugins/<id>.yaml`（文件名即插件 ID）。模板为 `core.example.yaml` / `providers.example.yaml`，`config.Load` 只读，不做迁移、规范化回写或备份。
- `config.Config.Plugin(id, dst)` 先查 core 的 `plugins.<id>`，再查外部插件目录；找不到时返回 `found=false`，由 runtime 使用插件自己的 `DefaultConfig()`。
- 装配顺序：`internal/runtime.New` 解析 providers、创建 LLM/VLM/store/meme、按 `DefaultConfig()` + `cfg.Plugin` 加载内置配置 → `k := kernel.New(...)` → `deps.Runner, deps.Agent, deps.Emitter = k.Runner(), k.Agent(), k.Emitter()` → `standard.Build(deps)` → `k.Register(...)` → `k.Start(ctx)`。
- CLI 入口 `cmd/icarosu` 只调用 `internal/cli`：`chat`、`ask`、`serve`、`config init|validate|show`、`version`、`help`；`internal/runtime` 提供 `New/Start/Stop/HandleEvent/Ask/WebUIAddr/Logs/ModuleReports`，供 CLI 与未来 WebUI/GUI 复用。
- 适配器：`chat`/`ask` 装配 `adapter.local`；`serve` 始终启动 WebUI 并装配 `adapter.onebot`（由 `enabled` 决定启动时是否连接，可在 WebUI 中动态管理）；`standard.Build` 不包含任何 adapter。
- 可观测性：`internal/logger` 的结构化日志（stderr + 内存缓冲）、`internal/observe.Tracker` 的模块上报、内核 `ModuleReports` 与服务/插件 `Report`，由 runtime 的 `adminView` 合并后暴露给 WebUI 与 Admin 工具。
- 关闭插件 = 启动时不注册；不做运行时启停/热重载。
- 本地直接循环：`local.NewWithIO` 从输入流读一行 → `local:main` 会话的 `message.created`（本地用户、管理员）→ 正常回合 → 回复写回输出流；`/clear` 切换到新的会话 ID 以清空上下文，`/exit` 退出；EOF 后进程退出。
