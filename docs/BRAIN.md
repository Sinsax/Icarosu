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

认知快照接口：`WorkingSetProvider`、`EmotionProvider`、`LearningProvider`；管理调试可选只读接口为 `CognitiveView`（`WorkingSet` / `Emotion` / 按 `scope,status,limit` 列出 `Learning`）与 `MemoryRecallView`（按 `scope,query,kind,limit` 只读检索长期记忆），二者与 `AdminView` 分开，避免迫使现有只读视图实现额外方法。`MemoryRecallView` 的空 scope 可跨会话排查；回合内 `memory_recall` 仍被限制在当前会话或 `global`。

单例接口（`Decider`、`Renderer`、`Responder`、`ToolSelector`、`WorkingSetProvider`、`EmotionProvider`、`LearningProvider`）在 `Register` 阶段检查冲突；插件依赖通过构造器显式注入，没有 `Host` 与 `Init`。

Provider 失败或 panic 时，内核记录 `Trace.Errors`（`provider.working_set` / `provider.emotion` / `provider.learning`）并继续执行，不阻塞主回合。Trace 还会记录 `Tier`、`WorkingSummaryTokens`、`WorkingRecentTokens`、`EmotionBefore`/`EmotionAfter`、`ToolSelection`（`Selector` / `Kept` / `Dropped` / `Reasons` / `RankingReasons` / `Limit` / `Fallback`）与 `RecalledMemoryIDs`；`AfterTurn` 钩子失败不会覆盖回合结果，最终 Trace 和 latency 以钩子执行后的状态为准。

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

- `memory_recall`：`{query, kind?, limit?, scope?}`，按 scope 检索；召回只记录 ID，不更新使用次数/强度。只有 `memory_recall` 成功后同回合又出现成功下游工具时，`AfterTurn` 才写入正反馈；`Trace.RecalledMemoryIDs` 记录召回 ID。
- `memory_save`：`{content, kind?, tags?, scope?}`，`source=explicit`、默认 `confidence=0.9`。
- `memory_recall`/`memory_save` 的 `scope` 仅允许当前会话或 `global`，`memory_items` 对 `(scope, content)` 唯一去重，`learning_items` 对 `(scope, kind, content)` 唯一去重。

`memory.tiered` 已实现分层工作区：用户/助手消息写入 `conversation_messages`，滚动摘要与单调 `summary_upto` 写入 `conversation_states`，重启时按水位重建 recent/pending。`pending` 是不注入上下文的内部缓冲；当前上下文只包含摘要和 recent。LLM 摘要失败保留 pending 并异步重试。LongTerm 默认不自动注入；`memory_recall` 显式检索，召回不等于使用。热工具来自 `tool_usage`，热记忆按使用次数、强度、情绪显著度、recency 和 `hot.ttl_minutes` 排序，话题切换后过滤无关热项。插件实现 `Stop` 取消并等待后台摘要。`memory.recent` 仍是无 Store 时的轻量回退；有 Store 时 `reflection.summarizer` 不注册。

`reflection.learning` 已实现统一学习闭环：按 `sample_every` 采样并在模型调用前后阻断敏感信息/提示词污染；条目按 `candidate`/`active`/`pinned`/`archived` 生命周期管理，支持成功/失败 confidence 强化、自动归档和 `learning_teach`/`learning_review` 人工审核。candidate 技能通过真实成功工具链的 `ToolHints` 验证，达到 `promote_after_success` 后晋升 active；`LearningProvider` 返回当前会话 active/pinned 条目供回合快照与统一工具选择，`ContextProvider` 按 trigger 注入技能并保持参考边界。标准包有统一学习 Store 时只注册本插件，仅在无 Store 的回退路径保留 `stylelearn`/`jargonlearn`。

`drive.emotion` 已实现持久化 PAD 情绪：关键词快轨与异步 LLM 慢轨共同更新每会话状态，状态懒加载并写入 `emotion_states`；每次读取/更新前按 `decay_minutes` 衰减，更新受 gain、`max_delta` 和范围 clamp 约束，`debug_volatile` 仅影响缺省数值参数（默认大波动、生产可显式收敛）。`BeforeTurn` 提交时间衰减，`EmotionProvider` 在回合快照中返回同一状态；`AfterTurn` 根据工具成功/失败更新 PAD 并写入 Trace `EmotionAfter`，慢轨取消、Stop 与晚到回调均有边界保护。`ContextProvider` 以 Priority 90 注入高优先级情绪风格块，只影响表达，不改变 safety/filter/governance 或工具权限。`SelectTools` 与 `ToolSelectionReasons` 按 critical、情绪 tag/显式亲和度、`Learning.ToolHints`、热工具统一排序；selector 返回完整排序，由内核统一执行 cap 与 fail-open。memory 召回反馈保持固定 strength 增量，salience 按情绪强度与 arousal 提升并设上限，非法浮点按中性处理。`emotion_set` 为 AdminOnly 调试工具。

### 4.3 管理调试面（Admin / WebUI）

`interface.webui` 在既有管理 API 外提供只读认知端点：`GET /api/emotion?conversation_id=`（当前 PAD 快照）、`GET /api/memory/working?conversation_id=`（WorkingSet）、`GET /api/learning?scope=&status=&limit=`（学习审核列表，status 仅允许 `candidate/active/pinned/archived`，limit 上限 200）。未知 conversation 的情绪查询可能返回中性初态或触发懒加载，不构成额外权限边界。所有只读端点与 `/healthz`、`/api/*`、`/metrics` 一样只接受 `GET`/`HEAD`，其它方法返回 `405` 与 `Allow: GET, HEAD`；内部错误只记录服务端日志，响应统一为泛化 JSON 错误。页面用结构化卡片展示 Trace，并对动态字段使用 `textContent` / `esc()`，日志级别 class 使用白名单，避免 DOM XSS。

安全边界：非回环 `addr` 必须配置 `token`；设置 token 后除 `/` 与 `/healthz` 外的 API 均需 `Authorization: Bearer`；未设置 token 时写操作返回 403；写请求校验 `Origin` 与请求 `Host` 的 same-origin。响应附带 `Content-Security-Policy`、`X-Content-Type-Options`、`X-Frame-Options`、`Referrer-Policy`，API 响应 `Cache-Control: no-store`。same-origin 依赖请求 `Host`，反向代理部署需明确并保持 Host 边界。

`interface.admin` 共提供 11 个 AdminOnly 工具：`admin_status`、`admin_plugins`、`admin_modules`、`admin_logs`、`admin_adapters`、`admin_traces`、`read_manual`，以及只读认知调试 `admin_emotion`、`admin_working_set`、`admin_learning`、`admin_memory_recall`。状态写入与学习审核仍由 `emotion_set`、`learning_teach`、`learning_review` 承担，不重复定义写入工具。`admin_memory_recall` 使用独立 `MemoryRecallView`，scope 为空时跨会话排查。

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
| `memory.tiered` | `ContextProvider` + `Observer` + `TurnHook` + `ToolProvider` | 分层记忆、`memory_recall`/`memory_save` |
| `reflection.learning` | `LearningProvider` + `ContextProvider` + `Observer` + `TurnHook` + `ToolProvider` | 学习条目生命周期、采样抽取、工具链验证、`learning_teach`/`learning_review` |
| `drive.emotion` | `EmotionProvider` + `ContextProvider` + `Observer` + `TurnHook` + `ToolSelector` + `ToolSelectionReasoner` + `ToolProvider` | 持久化 PAD 快慢轨（慢轨用 `Runner.Go`）、衰减/增益、风格块、统一工具排序、`emotion_set`（AdminOnly） |
| `drive.attention` | `Decider` | 私聊/@/关键词/随机/`agent.result`；群聊随机回复带冷却（冷却期内返回 `DecisionDefer`） |
| `drive.respond` | `Responder` | 拖延 + 深度思考（用 `Agent.Go`）+ `agent.result` 透传 + generation 丢弃 |
| `governance.filter` | `Policy` | 群/用户白名单或黑名单 |
| `governance.safety` | `Policy` + `OutputPolicy` + `OutputSanitizer` | 违禁词；出站可替换为 `***` 降级发送 |
| `renderer.default` | `Renderer` | 文本 Action |
| `tool.time` / `tool.system` | `ToolProvider` | 内置工具 |
| `interface.admin` | `ToolProvider` | 11 个 AdminOnly 工具：`admin_*`、`read_manual`，含只读 `admin_emotion` / `admin_working_set` / `admin_learning` / `admin_memory_recall`；写入与审核由 `emotion_set` / `learning_teach` / `learning_review` 承接 |
| `interface.webui` | `Start/Stop` + `Health` + `Reporter` | 内置 Web 管理台与 API：状态/模块/日志/插件/结构化 Trace、适配器启停与配置持久化、`/api/emotion`、`/api/memory/working`、`/api/learning`；只读 GET/HEAD、token/loopback/same-origin/安全响应头边界 |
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
