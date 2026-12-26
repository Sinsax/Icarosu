# Icarosu 极简大脑（Brain）规格

> 配套：[docs/PLAN-BRAIN.md](PLAN-BRAIN.md) 是实施计划；本文记录**落地后的内核边界与契约**。

## 1. 一句话

内核只做：收事件 → 组织上下文 → 决策 → LLM（含工具循环）→ 治理 → 渲染 → 发动作 + Trace/调度/插件生命周期。
人格、行为、额外输入、额外输出全部是插件；插件即 Go 类型，实现哪个接口就挂到回路哪个节点。

## 2. 内核边界（`internal/kernel`）

保留：

- 事件接入、去重、同会话串行调度（`Scheduler`）
- 固定回合回路（`TurnEngine.Run`）
- 上下文组装与 token 预算
- 工具注册、执行、选择（`toolRegistry`、`ToolSelector`）
- LLM 单轮调用 + 工具循环（`runToolLoopWith`）
- 治理 / 渲染 / 动作路由（`Policy`、`OutputPolicy`、`Renderer`、`actionRouter`）
- 通用后台任务执行器（`Runner`）、子 Agent（`Agent`）与事件回投（`Emit`、`EmitAfter`）
- Trace / metrics / health
- 插件注册与生命周期（`Register`、`Start`、`Stop`）

不包含：人格/情绪/工作集/学习字段与 Provider、`Host` 服务定位器、YAML 清单与 capability 注册表、权限声明、插件启停/热重载、平台概念（QQ、group_id、CQ 码）。

## 3. 回合回路（固定顺序）

```
Adapter ──event──▶ Scheduler（同会话保序）
   └─▶ Kernel.HandleEvent
         ├─ 去重 / metrics
         ├─ Observers（旁路输入：记录、成员同步、偷图、记忆归档、学习采样、情绪触发）
         └─ TurnEngine.Run:
              1. TurnHooks.BeforeTurn
              2. ContextProviders（Priority 降序，token 预算）→ Turn.Blocks
              3. Policies（准入拦截：filter / safety）
              4. Decider（attention；缺省=私聊/@ reply，其余 observe）
              5. 若 reply → generate：Responder 或默认 LLM.Complete + 内核工具循环
              6. OutputPolicies（safety）
              7. Renderer → []Action（缺省=纯文本 Action）
              8. ActionSink → Adapter.Send
              9. TurnHooks.AfterTurn
             10. Trace 入环形缓冲
```

`Turn`：`ID`、`Event`、`Blocks`、`Tools`、`Decision`、`Actions`、`Trace`。

## 4. 插件契约（`internal/sdk`）

```go
type Plugin interface { ID() string }
type Starter interface { Start(ctx context.Context) error }
type Stopper interface { Stop(ctx context.Context) error }
type HealthChecker interface { Health(ctx context.Context) Health }
```

行为接口：`AdapterProvider`、`Observer`、`TurnHook`、`ContextProvider`、`Policy`、`OutputPolicy`、`Decider`、`Renderer`、`ToolProvider`、`ToolSelector`、`Responder`。

单例接口（`Decider`、`Renderer`、`Responder`、`ToolSelector`）在 `Register` 阶段检查冲突；插件依赖通过构造器显式注入，没有 `Host` 与 `Init`。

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

工具循环由内核负责：`messages = blocks + user(eventText)` → `ToolSelector`（失败回退全量）→ `MaxSelectedTools` 截断 → 最多 `MaxToolRounds`（默认 5）轮；工具错误回填 `"tool error: ..."`，权限拒绝统一回填 `"tool error: permission denied"`，不中断回合。

`Tool.AdminOnly` 取代 `Tool.Permissions`，内核用 `call.Actor.IsAdmin` 门控。

### 4.2 记忆工具

- `memory_recall`：`{query, kind?, limit?, scope?}`，按 scope 检索并强化。
- `memory_save`：`{content, kind?, tags?, scope?}`，`source=explicit`、默认 `confidence=0.9`。

`memory.tiered` 的 Observer 同步记录最近窗口、异步归档到 `memory_items` 并在达到压缩水位时摘要；`memory.recent` 仍保留为轻量窗口实现。

### 4.3 通用后台 Runner、子 Agent 与事件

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
| `reflection.learning` | `ContextProvider` + `Observer` + `ToolProvider` | 学习条目、`learning_teach`/`learning_review` |
| `drive.emotion` | `ContextProvider` + `Observer` + `ToolSelector` + `ToolProvider` | 快慢轨情绪（慢轨用 `Runner.Go`）、`emotion_set` |
| `drive.attention` | `Decider` | 私聊/@/关键词/随机/`agent.result` |
| `drive.respond` | `Responder` | 拖延 + 深度思考（用 `Agent.Go`）+ `agent.result` 透传 + generation 丢弃 |
| `governance.filter` | `Policy` | 群/用户白名单或黑名单 |
| `governance.safety` | `Policy` + `OutputPolicy` | 违禁词 |
| `renderer.default` | `Renderer` | 文本 Action |
| `tool.time` / `tool.system` | `ToolProvider` | 内置工具 |
| `interface.admin` | `ToolProvider` | `admin_*`、`read_manual`（AdminOnly） |
| `interface.webui` | `Start/Stop` + `Health` + `Reporter` | 内置 Web 管理台与 API：状态/模块/日志/插件/Trace、适配器启停与配置持久化 |
| `reflection.membersync` / `steal` / `summarizer` / `stylelearn` / `jargonlearn` / `replylog` | `Observer` 等 | 旁路输入 |

## 6. 配置与启动装配

- 配置拆分为 `configs/core.yaml`（核心 + 内置插件 `plugins.<id>`）与 `configs/providers.yaml`（providers + llm/vlm 选择）；第三方插件配置放 `configs/plugins/<id>.yaml`（文件名即插件 ID）。模板为 `core.example.yaml` / `providers.example.yaml`，`config.Load` 只读，不做迁移、规范化回写或备份。
- `config.Config.Plugin(id, dst)` 先查 core 的 `plugins.<id>`，再查外部插件目录；找不到时返回 `found=false`，由 runtime 使用插件自己的 `DefaultConfig()`。
- 装配顺序：`internal/runtime.New` 解析 providers、创建 LLM/VLM/store/meme、按 `DefaultConfig()` + `cfg.Plugin` 加载内置配置 → `k := kernel.New(...)` → `deps.Runner, deps.Agent, deps.Emitter = k.Runner(), k.Agent(), k.Emitter()` → `standard.Build(deps)` → `k.Register(...)` → `k.Start(ctx)`。
- CLI 入口 `cmd/icarosu` 只调用 `internal/cli`：`chat`、`ask`、`serve`、`config init|validate|show`、`version`、`help`；`internal/runtime` 提供 `New/Start/Stop/HandleEvent/Ask/WebUIAddr/Logs/ModuleReports`，供 CLI 与未来 WebUI/GUI 复用。
- 适配器：`chat`/`ask` 装配 `adapter.local`；`serve` 始终启动 WebUI 并装配 `adapter.onebot`（由 `enabled` 决定启动时是否连接，可在 WebUI 中动态管理）；`standard.Build` 不包含任何 adapter。
- 可观测性：`internal/logger` 的结构化日志（stderr + 内存缓冲）、`internal/observe.Tracker` 的模块上报、内核 `ModuleReports` 与服务/插件 `Report`，由 runtime 的 `adminView` 合并后暴露给 WebUI 与 Admin 工具。
- 关闭插件 = 启动时不注册；不做运行时启停/热重载。
- 本地直接循环：`local.NewWithIO` 从输入流读一行 → `local:main` 会话的 `message.created`（本地用户、管理员）→ 正常回合 → 回复写回输出流；`/clear` 切换到新的会话 ID 以清空上下文，`/exit` 退出；EOF 后进程退出。
