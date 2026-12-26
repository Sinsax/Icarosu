# Icarosu 极简大脑 + 全插件化 + 子 Agent 架构计划

> 修订：2026-12-26，根据代码库现状评审修订（见文末「评审修订记录」）。

## Context

Icarosu 的新 runtime（`cmd/icarosu`）当前存在三类"内核知道太多"的问题：

1. 内核内置人格（`PersonaProvider`）与情绪/工作集/学习（`EmotionProvider`/`WorkingSetProvider`/`LearningProvider`），`Turn` 带 `Persona/Emotion/Working/Learning` 字段。
2. 插件身份依赖 YAML 清单（`manifest.yaml` + `Provides/Requires` + `Permissions` + capability 注册表 + 拓扑排序）和 `Host` 服务定位器（`host.Config/LLM/Members/Vision/Memes`）。
3. 插件启停/热重载、WebUI 插件管理、plan 中的 `linttest` 清单校验都围绕上述机制（`internal/linttest` 当前尚未落地）。

目标：收成一个**极简 chatbox 大脑**——

- 内核只做：收事件 → 组织上下文 → 决策 → LLM（含工具循环）→ 治理 → 渲染 → 发动作 + Trace/调度/插件生命周期。
- **人格、行为、额外输入、额外输出全部是插件**：插件即 Go 类型，实现哪个接口就挂到回路哪个节点；没有 persona 插件时，大脑就是只有上下文的一问一答 chatbox。
- 旧 runtime（`cmd/bot`、`internal/app`、`core`、`plugin`、`webui` 等）**不删除、保持可编译**；它们只依赖 `sdk.Event/Actor/Conversation/Part` 纯类型，不受接口改动影响。
- 大脑支持**子 Agent**：并行计算、串行状态、对外输出统一走回合回投，实现"快答拖延 + 后台深想"和"情绪在途影响行为"。

已确认的决策：

1. 人格彻底移出内核（删除 `Turn.Persona` / `PersonaProvider`）。
2. 情绪 / 工作集 / 学习的 Provider 接口与 `Turn` 认知字段移出内核。
3. LLM 工具调用循环由**内核**负责。
4. 记忆 = Observer 自动归档 + 显式 `memory_recall` / `memory_save` 工具。
5. 用**构造器注入**取代 `Host` + `Init`（方案 B）。
6. 官方能力全部是**编译期 builtin 插件**，不集成进内核；关闭 = 启动时不注册，不做运行时开关。
7. 隔离靠接口与代码层（archtest、窄接口、构造器注入），不做进程/WASM 隔离。

> 工作区现状（2026-12-26，commit `e7345b5`）：`internal/sdk` 与 `internal/kernel` 仍是旧形态（`Plugin` 要求 `Manifest/Init/Start/Stop/Health`，`Host`/`Bus`/`Memory`/`Storage` 仍在，`LLM` 仍是 `Chat + ChatWithTools`）；`internal/plugins` 有 17 个插件；`manifest/` 仍在；`internal/golden/`、`internal/linttest/`、`memory.tiered`、`drive.emotion`、`reflection.learning` **尚不存在**。计划中原先对它们的引用已改为"新增"并在 §5.1 列出。

---

## 一、方案选择

| 方案 | 形态 | 结论 |
|---|---|---|
| A：保留 `Host` + `Init` | 插件通过 `host.Config/LLM/Members...` 取依赖 | 可行但不够彻底：Host 仍是服务定位器，插件依赖隐式 |
| **B：构造器注入（采用）** | 去掉 `Host` 与 `Init`；`main`/bundle 显式把配置与依赖传给插件构造器；内核只认 `ID()` + 可选 `Start/Stop/Health` + 行为接口 | 依赖编译期可见；内核 Options 只剩 LLM/Clock/Logger/调度/Trace；插件测试直接 new |
| C：统一 Stage/Middleware 管线 | 只有一个 `Stage{Name,Order,Run}` 接口 | 类型安全弱，决策/渲染的强契约被抹平，不采用 |
| D：事件溯源/状态机内核 | 内核是纯 reducer | 复杂度远超收益，不采用 |

"空大脑基线"：内核 + 一个 adapter 即可启动；没有 persona/decider/renderer/policy/context/tool 时，**私聊与被 @ 的 `message.created`** 直接调用 LLM 回复（`defaultDecision`：私聊 / 被 @ → reply，其余 → observe；无 Renderer 时默认纯文本 Action），上下文里只有用户消息本身。群聊中未被 @ 的消息不会被默认回复——保持与现有 `defaultDecision` 一致，避免空内核刷屏；如需"全量回复"由 `drive.attention` 或显式配置实现。

---

## 二、内核边界

### 2.1 内核保留（`internal/kernel`）

| 职责 | 现有代码 |
|---|---|
| 事件接入、去重、同会话串行调度 | `Scheduler`、`Kernel.HandleEvent`、`markSeen` |
| 固定回合回路 | `TurnEngine.Run`（`internal/kernel/turn.go`） |
| 上下文组装与 token 预算 | `Run` 中 ContextProvider 循环 |
| 工具注册与执行 | `toolRegistry`（`internal/kernel/tools.go`） |
| 工具选择 | `ToolSelector` 收集与调用（见 §2.4、§3.2） |
| LLM 单轮调用 + 工具循环 | 新增 `runToolLoop`，见 §三 |
| 治理 / 渲染 / 动作路由 | `Policy` / `OutputPolicy` / `Renderer` / `actionRouter` |
| 子 Agent 执行器与事件回投 | 新增 `Runner` / `Emitter`，见 §四 |
| Trace / metrics / health | `sdk.Trace`、`Metrics`、`Kernel.Health` |
| 插件注册与生命周期 | `sdk.Plugin{ID}` + 可选 `Start/Stop/Health` |

### 2.2 内核不包含

- 人格、情绪、工作集、学习——无 `Turn` 字段、无 Provider 接口、无 `Trace.Emotion`。
- `Host` 服务定位器、`Host.Bus/Memory/Storage`、`Options.Vision/Memes/Memory/Storage/Config`。
- YAML 清单、`Provides/Requires`、capability 注册表、权限声明、插件启停/热重载。
- 平台概念（QQ、group_id、CQ 码）——只在 adapter 插件里。

### 2.3 回合回路（固定顺序）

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

`Turn` 精简为：

```go
type Turn struct {
    ID       TurnID
    Event    Event
    Blocks   []ContextBlock   // 上下文唯一入口（人格/记忆/情绪/成员都从这里进）
    Tools    []ToolSpec       // 本轮选中的工具（由 ToolSelector 产出，见 §2.4）
    Decision Decision
    Actions  []Action
    Trace    *Trace
}
```

### 2.4 SDK 契约（`internal/sdk`）

> 这是**目标形态**，Phase 0.5 一次性落地签名，后续阶段只做插件适配。

```go
type Plugin interface { ID() string }
type Starter interface { Start(ctx context.Context) error }
type Stopper interface { Stop(ctx context.Context) error }
type HealthChecker interface { Health(ctx context.Context) Health }
```

行为接口保持"实现即挂载"：
`AdapterProvider`、`Observer`、`TurnHook`、`ContextProvider`、`Policy`、`OutputPolicy`、`Decider`、`Renderer`、`ToolProvider`、`ToolSelector`、`Responder`。

工具选择（与 `docs/PLAN-LEARNING-EMOTION.md` §10 对齐，新增到 `sdk`）：

```go
type ToolSelector interface {
    SelectTools(ctx context.Context, turn *Turn, all []ToolSpec) ([]ToolSpec, error)
}
```

- `ToolSpec` 改为运行期描述（`Name/Summary/Schema/Manual/AdminOnly/Timeout/Tags`），不再是 manifest 类型；`Tool` 增 `AdminOnly bool` 与 `Tags []string`。
- 内核调用顺序：全量注册工具 → `ToolSelector.SelectTools`（失败则回退全量并记 Trace）→ 按 `Options.MaxSelectedTools`（默认 16）截断 → `DefinitionsFor`。
- `ToolSelector` 单例由 `buildEngine` 收集，重复注册报错。

其他 sdk 变更：
- `LLM` 改 `Chat + Complete`（见 §3.2），新增 `Response`。
- `Tool.AdminOnly` 取代 `Tool.Permissions`（`ValidateToolName` 保留）；`ToolSpec.Permissions` 删除。
- 删除：`Manifest`、`Kind`、`Host`、`Identified`/`legacyManifest`/`PluginID`、`PluginSpec`（改为直接注册实例）、`PluginController`、`ManualProvider`（保留 `Manual() string` 作为普通方法即可）、`sdk.Memory`/`Bus`/`Storage`（无插件使用）、`Persona`/`PersonaProvider`、`WorkingSetProvider`/`EmotionProvider`/`LearningProvider`、`Trace.Emotion`（注：当前 `sdk.Trace` 实际并无 `Emotion` 字段，仅确认无引用即可）。
- 保留纯数据类型：`EmotionState`、`LearningItem`、`MessageSummary`、`WorkingSet`、`Vision`、`MemeStore`、`MemberDirectory`（无接口，直接作为构造器参数类型）。

### 2.5 插件注册与启动语义

- `Kernel.Register(plugins ...sdk.Plugin)` 接收**实例**；注册阶段校验：
  - `ID()` 非空且唯一；
  - 同类型单例接口（`Decider`、`Renderer`、`Responder`、`ToolSelector`）重复 → 立即返回错误；
  - 注册后不得再 `Register`（`started` 后拒绝）。
- 去掉 `Init`：插件在构造器里完成配置读取与依赖注入；`Start` 仅启动端口/协程（实现 `Starter` 才调用），`Stop` 逆序停止（实现 `Stopper` 才调用）。
- `buildEngine` 在 `Start` 内、适配器启动前执行；`Start` 失败时按逆序回滚已启动插件并取消已注册 adapter。
- `ToolProvider.Tools()` 在 `buildEngine` 时调用一次（不再有热重载）；工具名冲突 → 启动失败。
- `manual`/`schema`/`config.schema.json` 作为插件目录资产保留（内嵌或运行期读取由插件自己决定），但**不再有 `manifest.yaml` 与清单校验**。

---

## 三、人格、工具与记忆

### 3.1 人格是 ContextProvider

- `persona.default` 实现 `ContextProvider`：`ID()` = `"persona.default"`，`Priority()` = 100，`Budget()` = 500，`Provide()` 返回 `ContextBlock{Source:"persona", Role:"system", Content: buildPrompt(cfg)}`。
- 没有 persona 插件 → 没有 system prompt → 只有上下文块 + 用户消息，即纯 chatbox。
- `generate` 消息构造：`blocks`（按顺序，`Role` 缺省 `system`）→ 最后追加 `Message{Role:"user", Content:eventText(ev)}`。
- 认知插件改为自持状态：`drive.emotion` 的 `Provide`/`SelectTools` 用 `p.current(convID)`；`memory.tiered`/`reflection.learning` **为新增插件**（按 `docs/PLAN-LEARNING-EMOTION.md` 设计），构造器直接注入 `TieredStore`/`LLM`/`Logger`，不再有 Provider 断言与 `WorkingSet()`/`ActiveItems()`/`MatchSkills()` 特殊接口。

### 3.2 LLM 单轮契约 + 内核工具循环

```go
type Response struct {
    Content   string
    Reasoning string
    ToolCalls []LLMToolCall
}
type LLM interface {
    Chat(ctx context.Context, messages []Message) (string, error)          // 后台摘要/抽取用
    Complete(ctx context.Context, messages []Message, tools []ToolDefinition) (Response, error)
}
```

- `internal/llm/sdk.go` 的 `SDKClient.Complete` 调用已有 `llm.Client.Complete`（`internal/llm/client.go:283`）并转换 `llm.Response`；`SDKClient.ChatWithTools` 随 `sdk.LLM` 接口删除，`llm.Client.ChatWithTools` 保留给旧 runtime 不动。
- `sdk/testkit.FakeLLM`：实现 `Complete`；`ToolCalls` 首次返回一次，之后返回 `Reply`，保证工具用例一轮调用后收敛；新增按轮次返回不同 `ToolCalls` 的能力（子 agent 测试用）。

```
messages = blocks + user(eventText)
selected = ToolSelector(全量工具) → 按 MaxSelectedTools 截断
defs = DefinitionsFor(selected)
for round = 1..MaxToolRounds（默认 5，Options.MaxToolRounds 可配）:
    resp = LLM.Complete(ctx, messages, defs)
    记录 Trace.LLM{Round, LatencyMS, Error}
    if len(resp.ToolCalls) == 0: return resp.Content
    messages += assistant(resp.Content, resp.ToolCalls)
    for each tc:
        res, err = tools.Execute(ctx, ToolCall{Name, Arguments, Conversation, Actor, TurnID})
        记录 Trace.Tools{Name, LatencyMS, OK, Error}
        if err is permission denied: 回填固定文本 "tool error: permission denied"
        else: 回填 err ? "tool error: "+err : ResultText(res)
        messages += tool(tc.ID, text)
超过轮数 → 返回错误 "llm tool calling exceeded max rounds"
```

- 复用 `toolRegistry.Execute`（超时、panic 恢复、16KB 截断）、`ResultText`、`selectTools`。
- `Tool.AdminOnly` 取代 `Tool.Permissions`：admin 工具（`admin_*`、`emotion_set`、`learning_teach/review`）标记 `AdminOnly: true`，内核用 `call.Actor.IsAdmin` 门控；**权限拒绝的原因不原样暴露给 LLM**（避免把内部权限结构写进 prompt），统一回填 `"tool error: permission denied"`。
- 工具是插件给大脑"额外输入/输出"的统一方式：`ToolProvider` 返回 `[]Tool`，内核自动并入工具清单与 LLM 定义。

### 3.3 记忆：自动 + 显式工具

- **自动**：`memory.tiered`（新增）的 `Observer` 把消息写入工作集窗口，异步归档到 `memory_items`（`kind=event`）与滚动摘要；`Provide` 注入最近对话/摘要。
- **显式**（由 `memory.tiered` 的 `Tools()` 暴露）：
  - `memory_recall`（设计名，原计划提到的 `tiered_recall` 在代码中不存在）：参数 `{query, kind?, limit?, scope?}`；`scope` 缺省为当前会话，可选 `global`；搜长期记忆，返回条目并强化（强化写库需按会话串行或在 store 事务内完成）。
  - `memory_save`（新增）：参数 `{content, kind?, tags?, scope?}`；`scope = call.Conversation.ID`（`scope=global` 时 `"global"`），`source = "explicit"`，默认 `kind=fact`、`confidence=0.9`；落 `memory_items` 并返回 ID。
  - `Tool.Summary` 写清何时使用（不依赖人格 prompt）。
  - 需要先确认 `store.MemoryItemRecord` 的 `Scope` 字段语义与 `memory_items` 表结构（`internal/store/memory_repo.go`、`schema.go`），再定工具参数；跨群 `global` 召回只读不写。
- 学习类工具 `learning_teach` / `learning_review` 保持管理员工具（随 `reflection.learning` 新增一并实现）。

---

## 四、子 Agent 与并发（多线程大脑）

### 4.1 三条原则

1. **并行计算，串行状态**：子 agent 在独立 goroutine 池里跑，结果通过事件回到会话队列串行处理，不直接改回合可见状态。
2. **所有对外输出都走回合**：子 agent 结果不直接 `ActionSink.Send`，而是 `Emit` 成事件重新进入回合，统一经过 `Policy` / `OutputPolicy` / `Renderer` / `Trace`。
3. **快慢双轨**：同步快更新（关键词/模板/规则），慢更新（LLM 评估/深度思考）交给子 agent，完成后发事件。

**不做**：回合内阶段并行（context/emotion/decision 同时跑）——数据依赖复杂、结果不确定、golden 不可复现。回合保持串行确定，并行性放在「回合之间 / 回合之外」。

### 4.2 sdk 新增接口

```go
type Emitter interface {
    Emit(ctx context.Context, ev Event) error
    EmitAfter(ctx context.Context, delay time.Duration, ev Event) error
}

type Runner interface {
    Go(ctx context.Context, task Task, done func(Result)) (cancel func())
}

type Task struct {
    Name         string        // 子 agent 名，如 "deep_reply"
    Conversation Conversation
    Actor        Actor
    ParentTurn   TurnID
    CancelKey    string        // 同 key 新任务替换旧任务
    Messages     []Message     // 已组装的上下文（system/blocks/user）
    Tools        []string      // 允许的工具名；nil = 全部
    MaxRounds    int           // 0 = 内核默认（5）
    Deadline     time.Duration // 0 = 内核默认
    // NextContext 可选：每轮工具调用前刷新动态上下文（如最新情绪/记忆）
    NextContext func(ctx context.Context) ([]Message, error)
}

type Result struct {
    Text  string
    Trace Trace // 子回合 Trace，ParentTurnID 指向父回合
}

// Responder：可选，替代内核默认“LLM + 工具循环”的生成策略（单例）
type Responder interface {
    ID() string
    Respond(ctx context.Context, turn *Turn) (string, error)
}
```

- 内核实现 `Emitter`（走 `submitEvent`；延迟事件定时投递，定时器由 `Stop` 统一取消）与 `Runner`（worker 池：并发上限默认 4、每会话上限、`CancelKey` 替换、失败只记 Trace）。
- `Runner.Go` 复用 §3.2 工具循环（同一 `toolRegistry`）；子 trace 带 `ParentTurnID` / `AgentName`（`sdk.Trace` 新增）；`RecentTraces` 可区分展示。
- `Runner.Go` 的任务上下文以调度器/内核生命周期为父 ctx 派生 `context.WithTimeout`：`Stop` 时**先取消 runner 并等待所有 worker 退出，再 `Close` 调度器、再停插件**；避免排空阶段被长任务卡住。`Stop` 后 `Emit` 返回 `ErrSchedulerClosed`，子 agent 丢弃即可。
- `Responder` 在 `buildEngine` 单例收集；缺省时内核用默认工具循环生成（chatbox 基线）。
- 指标：`agents_started_total`、`agents_failed_total`、`agents_dropped_total`。
- 构造顺序：`k := kernel.New(...)` → `runner, emitter := k.Runner(), k.Emitter()` → 构造需要它们的插件 → `k.Register(...)`。`Kernel` 在 `New` 后即可提供 `Runner/Emitter` 句柄（`Start` 前 `Go`/`Emit` 返回未就绪错误或排队，实现时二选一并写测试）。
- **generation/丢弃由插件负责**：内核不解析 `Meta`；`CancelKey` 只用于取消旧任务。

### 4.3 三个场景的落地

**A. 上下文影响情感，情感影响说话，也同时影响正在做的事**

- 快轨（每个回合）：`drive.emotion` 在 `Observer` 同步关键词打分更新 PAD；`Provide` 注入风格块；`SelectTools` 按情绪排序。
- 慢轨（子 agent）：`Runner.Go` 跑 `appraisal` 子任务（LLM 判断情绪），完成后 `Emit(Event{Kind:"emotion.appraised", ...})`，由会话队列串行更新 PAD。
- 在途感知：子 agent 的 `Task.NextContext` 每轮读最新情绪/工作集，再喂给下一轮工具调用。

**B. 快速回答拖延时间，同时后台疯狂思考**

- `drive.respond` 实现 `Responder`：
  - 普通消息：走内核默认工具循环返回答案。
  - 难消息（长问句/被 @/关键词/显式开关）：先返回一句短的拖延或反应（模板或快速 LLM `Chat`），同时 `Runner.Go` 深度思考；完成后 `Emit("agent.result")`。
- `agent.result` 事件走完整回合：`drive.attention` 对 `agent.result` 返回 reply；`drive.respond` 遇到 `agent.result` 直接透传结果文本，不递归调用 LLM；治理/渲染/Trace 全部生效。
- 防过时：插件维护每会话 generation；深度结果完成时若 generation 已变（来了新消息）则丢弃；`CancelKey` 用于新消息取消旧任务。

**C. 其他异步反思**

- `memory.tiered` 摘要、`reflection.learning` 抽取当前在插件内起 goroutine；需要工具/统一 Trace/预算时再迁到 `Runner.Go`。

### 4.4 事件约定

- 内部事件 kind 仍是普通字符串，内核不特殊识别：`agent.result`、`emotion.appraised`、`timer.fired` 等由插件约定。
- **子 agent 结果的 Event 自包含**：插件 `Emit` 时必须填好 `Conversation`、`Actor`（原触发者）、`Self`（原 bot 身份）、`Parts`，否则 `actionRouter` 无法路由；`Meta` 至少带 `parent_turn`、`agent`、`gen`，仅用于 Trace 串联与展示，内核不读取（除 `Event` 标准字段外）。
- 延迟事件（`EmitAfter`）走同一会话队列，与普通事件保序；`Stop` 时定时器取消。
- `Responder` 在 `decide` 之后调用，不能改变决策；`drive.respond` 仅对 `DecisionReply` 生效，否则按普通文本处理。
- `drive.attention` 缺省策略与内核 `defaultDecision` 一致：私聊/@ → reply，其余 observe；`agent.result` 与关键词/随机触发由 `drive.attention` 显式处理。

---

## 五、插件映射与内置策略

### 5.1 现有插件处置表

现有 `internal/plugins` 共 17 个插件（commit `e7345b5`）；其中 `memory.recent`、`reflection.stylelearn`、`reflection.jargonlearn`、`reflection.summarizer`、`reflection.membersync` 已各自带 `ID()` 方法，迁移时保留并删除旧 `Manifest()`。

| 类别 | 插件 | 现名 → 目标 | 实现接口 | 处置 |
|---|---|---|---|---|
| 输入 | `adapter.onebot` | 保留 | `AdapterProvider` + `Start/Stop` | 去掉 yaml 清单依赖，构造器保留现有参数 |
| 旁路输入 | `reflection.membersync` | 保留 | `Observer` + `ContextProvider` | 构造器注入 `MemberDirectory`（adapter 或 nil） |
| 旁路输入 | `reflection.steal` | 保留 | `Observer` | 构造器注入 `Vision`/`MemeStore`（nil 时 no-op） |
| 上下文 | `persona.default` | 保留 | `ContextProvider`（Priority 100） | 改自持状态，构造器注入 `Config` |
| 上下文 | `memory.recent` | 保留（或并入 `memory.tiered`，二选一） | `ContextProvider` + `Observer` | 先保留，tiered 落地后再决定 |
| 上下文 | `reflection.summarizer` | 保留（可由 `memory.tiered` 取代） | `Observer` | 先保留，构造器注入 `LLM`/`Logger` |
| 上下文 | `reflection.stylelearn` / `reflection.jargonlearn` | 保留（可由 `reflection.learning` 取代） | `Observer` | 先保留，后续迁移到 learning |
| 上下文 | `drive.emotion` | **新增** | `ContextProvider` + `Observer` + `TurnHook` + `ToolSelector` + `ToolProvider` | 按 `PLAN-LEARNING-EMOTION.md` 实现 |
| 上下文 | `memory.tiered` | **新增** | `ContextProvider` + `Observer` + `TurnHook` + `ToolProvider` | 按 `PLAN-LEARNING-EMOTION.md` 实现 |
| 上下文 | `reflection.learning` | **新增** | `ContextProvider` + `Observer` + `TurnHook` + `ToolProvider` | 按 `PLAN-LEARNING-EMOTION.md` 实现 |
| 行为 | `drive.attention` | 保留 | `Decider` | 构造器注入 `Config`；增加 `agent.result` → reply |
| 行为 | `drive.respond` | **新增** | `Responder` | §4.3 B |
| 治理 | `governance.filter` | 保留 | `Policy` | 构造器注入 `Config` |
| 治理 | `governance.safety` | 保留 | `Policy` + `OutputPolicy` | 构造器注入 `Config` |
| 输出 | `renderer.default` | 保留 | `Renderer` | 无配置 |
| 输出（工具） | `tool.time`、`tool.system` | 保留 | `ToolProvider` | `time` 构造器注入 `Clock` |
| 管理界面 | `interface.admin` | 保留 | `ToolProvider`（只读状态，无热重载） | 当前只有 `admin_status/admin_plugins/read_manual/admin_traces`（无 `admin_reload`）；`admin_*` 标 `AdminOnly:true` |
| 观测界面 | `interface.webui` | 保留 | `Start/Stop` + `Health`（只读观测） | 去 controller、插件管理端点 |

`reflection.replylog` 只打一条 debug 日志，收益低，**不保留**。

`internal/golden/`、`internal/linttest/` 当前不存在：原计划里的 golden 回归与 linttest 清单校验不依赖既有包，改为在 `internal/kernel`、`internal/sdk` 新增测试，并在 Phase 1 用一个新的 `internal/linttest`（只做 bundle ID 唯一与 secret-scan）替代。

### 5.2 官方 builtin 策略：编译期插件，启动期组合

**判断标准**：删掉这个能力后，内核是否必须改代码？不需要 → 插件。

- 官方能力全部做成编译期插件，走同一套接口，由官方 bundle 默认装载。
- 关闭方式 = 启动时不注册：
  - `bundles/standard.Build(deps)` 默认产品包；
  - `bundles/minimal.Build(deps)` 只有 adapter（chatbox 基线）；
  - 需要细控时启动装配按 `plugins.disabled` 过滤一次，仅启动期生效。
- 不恢复运行时启停/热重载（重建引擎、并发、半初始化状态，单机 bot 不值得）。
- 插件自带配置开关（`filter.enabled`、`webui.enabled`）可保留，插件内部 no-op 即可，不上升为内核机制。
- 由 `archtest` 守住：`sdk` 不引用项目包；`kernel` 不引用 `plugins`；插件之间不互相引用；插件类型尽量不导出，外部只看到构造器返回的 `sdk.Plugin`。现有 `internal/archtest/arch_test.go` 只硬编码检查了 `tool/time` 一个包，需改为遍历 `internal/plugins/...` 全部包（`go list ./internal/plugins/...`）。
- 构造器注入窄接口（`TieredStore`、`LLM`、`Clock`），插件不拿具体 `*store.Store` 或内核对象。现状 `TieredStore` 引用了 `store.MemoryItemRecord`，后续可让插件自定义记录类型、store 适配；本轮先保留。

### 5.3 构造器注入示例

```go
// adapter 先构造，成员目录能力由它提供（adapter 实现 sdk.MemberDirectory）
onebotPlugin := onebot.NewPluginWithAdmins(onebotClient, cfg.Bot.AdminIDs, log)
var members sdk.MemberDirectory
if d, ok := onebotPlugin.(sdk.MemberDirectory); ok {
    members = d
}
runner, emitter := k.Runner(), k.Emitter()

plugins := []sdk.Plugin{
    filter.NewWithConfig(cfg.Filter),
    safety.NewWithConfig(cfg.Safety),
    persona.NewWithConfig(cfg.Persona),
    attention.NewWithConfig(cfg.Attention),
    renderer.New(),
    memory.NewRecentWithConfig(...),
    summarizer.NewWithConfig(cfg.Summarizer, llm, logger),
    stylelearn.NewWithConfig(cfg.Stylelearn, logger),
    jargonlearn.NewWithConfig(cfg.Jargonlearn, logger),
    membersync.New(members, cfg.Membersync, logger),
    steal.New(vision, memes, cfg.Steal, logger), // vision/memes 可为 nil
    time.New(clock),
    system.New(),
    // 新增插件（Phase 5/6）：
    // tiered.NewWithStore(st, cfg.Tiered, llm, logger),
    // learning.NewWithStore(st, cfg.Learning, llm, logger),
    // emotion.NewWithStore(st, cfg.Emotion, llm, runner, emitter),
    // respond.New(cfg.Respond, llm, runner, emitter),
    // admin.New(kernelView, logger),
    // webui.New(kernelView, cfg.WebUI, st, logBuffer, memesView, logger),
    onebotPlugin,
}
```

- `bundles/standard` 提供 `Build(deps)`，接收 `Config`、`LLM`、`Clock`、`Logger`、`Store`、`Vision`、`Memes`、`Members`、`Runner`、`Emitter` 等；不参与 `onebot`（由 `main` 注入）。
- 依赖为 nil 时的行为：`steal` 的 `Vision`/`Memes` 为 nil → 插件 no-op 但记录 degraded 健康；`membersync` 的 `MemberDirectory` 为 nil → 仅提供本地缓存或 no-op；`summarizer` 的 `LLM` 为 nil → no-op。
- `Kernel` 需要向 `interface.admin`/`interface.webui` 暴露 `sdk.AdminView`；不提供 controller。

---

## 六、配置与界面

### 6.1 单文件配置

- `config.Config` 新增 `Plugins map[string]yaml.Node`（顶层 `plugins:`，键为插件 ID）。
- `internal/config/canonical.go`：`topLevelOrder` 增加 `plugins`，`isCanonical`/`canonicalize` 兼容新键；确保 `config.Load` 不会因新增 `plugins:` 段触发 `writeWithBackup` 回写（当前 `load.go:55` 在非 canonical 时会写盘）。同时确认 `provider.go`/`split.go`/`defaults.go` 不复制/覆盖 `Plugins`，并补 `config_test.go` 用例。
- `main` 的 `loadPluginConfig(cfg, id, dst)`：优先读 `cfg.Plugins[id]`，缺失时回退到现有 `persona.default/drive.attention/governance.*/interface.webui` 映射（兼容旧 `config.yaml` v12）。
- 删除新 runtime 的 `kernel.yaml`、`plugins.enabled`、`-migrate-config`（`cmd/icarosu/kernel_config.go`、`writePluginConfigs`、`loadPluginConfigFile`）；旧 `config.Load` 迁移逻辑保留给 `cmd/bot`。

### 6.2 WebUI / Admin 精简

- 删除 `sdk.PluginController`、`Kernel.SetPluginEnabled`、`Kernel.ReloadPlugin`、`validateManifestTools`、`registerPluginCapabilities` 的清单校验。
- 删除 WebUI `/api/plugins/toggle`、`/api/plugins/reload`、`/api/plugins/config`、`/api/plugins/manual`、`/api/tools/manual` 及 `index.html` 对应按钮/弹窗/详情字段；插件页只展示 `ID/Name/Health/Enabled`。
- `index.html` 无 `t.Emotion` 引用（当前代码已确认不存在），只需在删除 `Trace.Emotion` 时全局 grep 确认；认知层页面直接读 store。
- `interface.admin` 当前只有 `admin_status/admin_plugins/read_manual/admin_traces`（无 `admin_reload`）；`admin_plugins` 返回精简状态（仅 `ID/Name/Health/Enabled`），所有 `admin_*` 工具标 `AdminOnly: true`。

---

## 七、实施步骤

### Phase 0：收口半成品（让 `go build ./...` 通过）
- 确认工具链可用（当前环境 PATH 无 `go`；`go.mod` 要求 `go 1.26.5`），在本地/CI 确认 `go build ./...` 与 `go vet ./...` 可执行。
- 修正测试与插件对 `Manifest/Provides/Critical/Permissions` 的引用（`internal/kernel/*_test.go`、`internal/sdk/plugin_test.go`、`internal/plugins/**/*_test.go`、`bundles/standard/bundle_test.go`）。
- `internal/plugins/{interface/admin,...}/plugin.go`：`Permissions: []string{"admin"}` → `AdminOnly: true`；`tool/system/plugin.go` 删空 `Permissions`。
- 先确认 `internal/bridge/legacy.go` 只依赖 `sdk.Event/Actor/Part` 等纯类型（已确认），旧 runtime 不受影响。

### Phase 0.5：落地 SDK 最终形态
- `internal/sdk` 一次性新增/修改：`Plugin{ID}` + `Starter/Stopper/HealthChecker`；`LLM{Chat, Complete}` + `Response`；`ToolSelector` + `ToolSpec`（运行期）；`Tool.AdminOnly`/`Tags`；`Trace.ParentTurnID`/`AgentName`；删除 §2.4 列出的旧契约。
- `internal/llm/sdk.go` 实现 `Complete`；`internal/sdk/testkit.FakeLLM` 实现 `Complete`（含按轮次返回）。
- `internal/kernel` 先用 `sdk.LLM.Complete` 单轮调用跑通现有测试，作为工具循环的前置。

### Phase 1：插件身份 `ID()` 化与去清单
- 17 个现有插件：删 `manifest` import/embed/`parsedManifest`/`Manifest()`，补 `func (p *Plugin) ID() string { return "<id>" }`；已带 `ID()` 的 5 个保留并去掉 `Manifest()`。
- 删除 `internal/manifest/`；新增 `internal/linttest/lint_test.go`（bundle 插件 ID 非空且唯一 + secret-scan），替代原计划中不存在的校验。
- `bundles/standard/bundle.go`、`bundles/standard/bundle_test.go`、`cmd/icarosu/main.go` 去掉 `Critical` 与 `Manifest().ID`。
- 同步更新 `docs/RULES.md`（R6 等 manifest 条款）、`docs/PLUGIN_DEV.md`、`docs/KERNEL.md` 中与新决策冲突的描述（本步骤完成，不拖到 Phase 8）。
- `internal/archtest/arch_test.go` 改为遍历全部插件包。

### Phase 2：构造器注入取代 Host / Init
- `internal/sdk/host.go`：删除 `Host`、`Bus`、`Memory`、`Storage`、`MemberHost`/`VisionHost`/`MemeHost`；保留 `LLM`、`Message` 等数据契约。
- `internal/kernel/kernel.go`：`Options` 删 `Bus/Memory/Vision/Memes/Storage/Config`；`registry.register` 接收 `sdk.Plugin` 实例；删 `initOne`、`registerPluginCapabilities` 的清单校验；`Start`/`Stop` 对实现 `Starter`/`Stopper` 的插件调用；`Register` 期校验唯一 ID 与单例接口（§2.5）。
- `internal/kernel/host.go`：删除；`realClock` 移入 kernel/插件各自实现，`memberDirectory` 由 adapter 实现 `sdk.MemberDirectory`。
- 各插件 `New`/`NewWithConfig`/`NewWithStore` 接收所需依赖（cfg/store/llm/logger/members/vision/memes/clock），删 `Init` 中的 `host.Config`；依赖为 nil 时的 no-op/degraded 行为按 §5.3。
- `cmd/icarosu/main.go` 与 `bundles/standard`：装配改为 §5.3，`Build(deps)`。
- `internal/sdk/testkit/testkit.go`：删 `FakeHost`（当前有 9 个文件引用，随插件迁移一起改）。

### Phase 3：人格/认知移出内核
- `internal/sdk/context.go`、`emotion.go`、`learning.go`、`memory.go`、`trace.go`：删 `Persona/PersonaProvider/Turn.Persona/Turn.Emotion/Turn.Working/Turn.Learning/WorkingSetProvider/EmotionProvider/LearningProvider`。注：当前 `sdk` 中尚无 `emotion.go`/`learning.go`/`memory.go` 的 Provider 接口，`Turn` 也仅带 `Persona`；按目标形态裁剪即可，`Trace.Emotion` 确认无后跳过。
- `internal/kernel/kernel.go`：`buildEngine` 去掉 persona/workingSet/emotion/learning 收集；`TurnOptions` 去掉对应字段；删 `snapshotCognitive`。
- `internal/kernel/turn.go`：`Run` 不填 `Persona`；`generate` 不拼 `Persona.SystemPrompt`；`defaultDecision` 保持私聊/@ reply、其余 observe（见 §2.3）。
- `internal/plugins/persona/default/plugin.go`：改 `ContextProvider`（Priority 100 / Budget 500 / Source "persona"）。
- `drive.emotion`、`memory.tiered`、`reflection.learning` 为新增插件（若不在本轮实现，则 Phase 5/6 中一并新增）；现有 `memory.recent/summarizer/stylelearn/jargonlearn` 仅做接口迁出，自持状态。
- 现有测试 `internal/kernel/runtime_test.go` 等中的 `Persona` 字段改用 ContextProvider 注入；原计划提到的 `internal/golden/persona_gate_test.go` 不存在，改为在 `internal/kernel` 新增 persona 上下文回归用例。

### Phase 4：内核工具循环
- `internal/kernel/turn.go`：`generate` 实现 §3.2 循环；`TurnOptions`/`Options` 增 `MaxToolRounds`（默认 5）与 `MaxSelectedTools`（默认 16）；接入 `ToolSelector`。
- `internal/kernel/kernel.go`：`buildEngine` 收集 `ToolSelector` 单例。
- `internal/llm/sdk.go`、`internal/sdk/testkit/testkit.go`：`Complete` 实现与 `FakeLLM` 多轮支持。
- 文档：`internal/kernel/runtime_test.go` 的 `FakeLLM` 用例改为按 `Complete` 断言。

### Phase 5：记忆工具与新增认知插件
- 新增 `memory.tiered`（按 `docs/PLAN-LEARNING-EMOTION.md`）：`memory_recall`（参数含 `scope`）、`memory_save`；更新 `MANUAL.md`。
- 更新引用 `tiered_recall` 的文档（当前代码中不存在该名，仅 `docs/PLAN-LEARNING-EMOTION.md` 等文档提及）。
- 确认 `store.MemoryItemRecord`/`memory_items` 的 `Scope` 字段与 `memory_repo.go` 查询语义；补 `memory_save` 落库与 `memory_recall` 召回单测。
- 新增 `reflection.learning` 与学习工具 `learning_teach`/`learning_review`（`AdminOnly: true`）。

### Phase 6：子 Agent 与并发
- `internal/sdk/agent.go`：`Emitter`、`Runner`、`Task`、`Result`、`Responder`；`Trace` 增 `ParentTurnID`、`AgentName`。
- `internal/kernel/agent.go`：worker 池实现 `Runner`（并发上限、每会话上限、`CancelKey` 替换、`Stop` 取消等待、失败只记 Trace）；`Options` 增 `AgentWorkers`（默认 4）；`buildEngine` 收集 `Responder`，`generate` 有 `Responder` 则委托。
- `internal/kernel/turn.go`：工具循环抽成 `runToolLoop(ctx, messages, defs, turn, allowedTools, maxRounds, nextContext)`，主回合与子 agent 共用。
- `internal/kernel/scheduler.go` / `kernel.go`：`EmitAfter` 定时投递；`submitEvent` 作为 `Emitter`；`Stop` 顺序为「取消 runner 并等待 → `Close` 调度器 → 停 adapter/插件」（§4.2）。
- `internal/plugins/drive/respond`（新增）：`Responder` 实现拖延 + 深度思考 + `agent.result` 透传 + generation 丢弃；`Emit` 填全 Event 字段（§4.4）。
- `drive.emotion`（新增）：`appraisal` 子任务 + `emotion.appraised` 事件；`Provide` 读最新状态。
- `internal/kernel/agent_test.go`（新增）：工具循环多轮/错误回填/超轮数、子 agent 结果回投、generation 丢弃、`CancelKey` 替换、`Stop` 取消等待、Trace 带 `ParentTurnID`/`AgentName`。
- `internal/sdk/testkit`：FakeLLM 支持按轮次返回不同 ToolCalls。

### Phase 7：配置与 WebUI/Admin
- `internal/config/types.go` + `canonical.go`（`plugins:` 的顺序与不写盘保证）+ `cmd/icarosu/main.go`：`plugins:` 段与 `loadPluginConfig` 回退；删 `kernel_config.go`、`-migrate-config`、`enabled` 过滤。
- `internal/plugins/interface/webui/plugin.go` + `index.html`：去 controller/插件管理端点/详情字段；确认无 `t.Emotion` 引用。
- `internal/plugins/interface/admin/plugin.go`：精简 `admin_plugins` 状态输出，所有 `admin_*` 工具标 `AdminOnly: true`。

### Phase 8：测试与文档
- `internal/kernel/kernel_test.go`：生命周期顺序改按注册顺序；删依赖解析/重复 capability 用例，加重复 ID 与单例冲突用例；启动失败回滚用例。
- `internal/kernel/permission_test.go` → 改为 `AdminOnly` 工具门控测试；删 Host 权限测试。
- `internal/kernel/cognitive_test.go`：保留 `ToolSelector` 用例，删 Provider 快照用例。
- `internal/kernel/race_test.go`：去掉 toggle，改为并发读 `Health/PluginStatuses/RecentTraces/Metrics`。
- 原 `internal/golden/golden_test.go`、`persona_gate_test.go`、`benchmark_test.go` **不存在**，改为在 `internal/kernel` 增加等效用例（决策、工具 trace、情绪风格块、安全拦截不回归），不新建 golden 包。
- `docs/BRAIN.md`（新增）：记录内核边界、回合回路、插件接口表、工具循环、记忆工具、子 agent 与事件约定、SDK 最终契约；`README.md` 架构段指向它。同步更新 `docs/RULES.md`/`PLUGIN_DEV.md`/`KERNEL.md`（若 Phase 1 未完成）。

---

## 八、验证

1. `go build ./...`（新旧两条链路都编译通过；需先确认 `go 1.26.5` 工具链可用）。
2. `go vet ./...`。
3. `go test ./...`（重点：`internal/kernel`、`internal/sdk`、`internal/plugins/...`、`internal/config`、`internal/archtest`、`internal/linttest`）。
4. 新增单测：
   - 内核工具循环：多轮工具调用、错误回填、权限拒绝固定文本、超轮数、`ToolSelector` 失败回退全量。
   - 记忆：`memory_save` 落库与 `memory_recall` 召回（含 `scope`）。
   - 无 persona 插件时纯 chatbox（无 system 消息仍可回复）；空内核（仅 adapter）可启动且**私聊/@ 回复、群聊未 @ observe**。
   - 子 agent：拖延回复先行 + 深度结果回投（FakeLLM 第一次短句、第二次长答案）、generation 变化丢弃旧结果、`CancelKey` 替换、`Stop` 取消并等待、Trace 带 `ParentTurnID`/`AgentName`。
   - 配置：含 `plugins:` 段的 `config.yaml` 加载不触发回写；`loadPluginConfig` 回退旧字段。
   - 决策/工具 trace/情绪风格块/安全拦截的等价回归用例（替代不存在的 golden 包）。
5. 并发：`go test -race ./internal/kernel ./internal/plugins/drive/...`。
6. 可选：`go run ./cmd/icarosu -config configs/config.yaml -dry-run` 冒烟（需本地 OneBot/LLM 配置）。

---

## 九、评审修订记录（2026-12-26）

- 计划原先引用的 `memory.tiered`、`drive.emotion`、`reflection.learning`、`drive.respond`、`internal/golden`、`internal/linttest` 均不在仓库中；已把这 5 个插件标为**新增**并在 §5.1 给出处置表，golden 改为 `internal/kernel` 内的等价测试，linttest 改为新建。
- 补充了 `ToolSelector`/`ToolSpec` 定义（复用 `PLAN-LEARNING-EMOTION.md` §10）与 `MaxSelectedTools`；明确 `Turn.Tools` 的产出。
- 明确空大脑基线的 `defaultDecision` 为“私聊/@ reply，其余 observe”，避免群聊刷屏。
- 明确 `membersync`/`steal` 构造器依赖与 adapter 的装配顺序、nil 依赖行为。
- 明确 `Stop` 顺序（先取消 runner 并等待，再关闭调度器与插件）与 `EmitAfter` 定时器取消。
- 明确子 agent 结果的 Event 自包含字段要求，以及 generation 丢弃由插件负责、内核不解析 `Meta`。
- 明确 `Tool.AdminOnly` 权限拒绝不把内部原因回填给 LLM。
- 补充 `config.Load` 的 canonical/写盘副作用与 `canonical.go` 改动、`Provider`/`Split` 兼容。
- 指出 `Trace.Emotion`/`index.html t.Emotion` 实际不存在，改为确认性检查。
- 把 `docs/RULES.md`/`docs/PLUGIN_DEV.md` 同步前移到 Phase 1，并扩展 `archtest` 覆盖全部插件包。

---

## 十、二次修订（2026-12-26）：删除旧 runtime、通用 Runner、本地优先

根据使用反馈追加：

1. **删除旧 runtime**：移除 `cmd/bot`、`internal/app`、`internal/core`、`internal/plugin`、`internal/handler`、`internal/webui`、`internal/qq`、`internal/obs` 等旧链路包；旧 runtime 时期的 `docs/ARCHITECTURE.md`/`KERNEL.md`/`PLAN.md` 仅作历史参考。`internal/llm` 去掉旧 runtime 的 `ChatWithTools`/`Provider`/`obs` 指标钩子；`internal/config` 去掉热重载 `Manager`、`Redact`/`PreserveSecrets`/`WriteSplit`/`RestoreSecretsYAML`/`ValidateProviderPath`。
2. **通用 Runner + 子 Agent 分层**：`sdk.Runner` 改为通用后台任务接口 `Go(ctx, Job{Name, CancelKey, Deadline}, fn(ctx) error)`；原 `Runner/Task/Result` 拆为 `sdk.Agent`/`AgentRequest`/`AgentResult`，内核 `Agent()` 在 `Runner` 之上复用 LLM + 工具循环。`sdk.Trace.AgentName` 改为 `JobName`，指标改为 `jobs_started_total`/`jobs_failed_total`/`jobs_dropped_total`；`Options.AgentWorkers` 改为 `RunnerWorkers`。
3. **`TurnEngine` 解耦工具表**：新增 `sdk.ToolInvoker{ListTools, Invoke}`，`TurnOptions.Tools` 接收 `ToolInvoker`（`*toolRegistry` 实现），便于本地直接循环/嵌入方复用同一回合引擎与工具循环。
4. **降低 OneBot 优先级、完善本地直接循环**：
   - 新增 `adapter.local`（`internal/plugins/adapter/local`）：stdin 每行一条消息 → `local:main` 事件 → 正常回合 → stdout 回复；`-local` 默认开启，`-onebot` 显式切到 OneBot。
   - `cmd/icarosu` 默认装配 `adapter.local`，只有 `-onebot` 才创建 `onebot.Client`；`config.Load` 不再强制 `qq.onebot.ws_url`。
   - `internal/qq` 移入 `internal/plugins/adapter/onebot/internal/qq`，仓库其他位置不再引用；`onebot.NewClient` 作为唯一构造入口。
   - `Dockerfile`/`docker-compose.yml`/`Makefile` 改用 `cmd/icarosu`，compose 显式 `-onebot`。
