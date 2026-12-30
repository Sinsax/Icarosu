# Icarosu

Go 编写的 AI 聊天机器人 CLI：微内核 + 编译期插件。默认在本地直接对话，也支持单次 `ask` 调用、常驻 `serve`、OneBot v11 接入，以及供未来 WebUI/GUI 复用的可嵌入运行时。

## 特性

- **本地优先**：`chat` 通过 stdin/stdout 直接对话，无需 OneBot 或 QQ 配置。
- **完整 CLI**：`chat` / `ask` / `serve` / `config init|validate|show` / `version` / `help`。
- **可观测性**：结构化日志同时写 stderr 与内存缓冲（WebUI 可筛选查看）；内核、服务、适配器与全部插件上报状态、计数器、最近活动、最近错误与详情。
- **WebUI 管理**：`serve` 始终启动 WebUI，可查看状态/模块/日志/结构化 Trace，只读调试会话情绪、WorkingSet/Learning、脱敏认知审计与诊断快照，并在页面内启停、重启、修改 OneBot 适配器配置（持久化到 `core.yaml`）。
- **配置拆分**：核心与内置插件配置在 `core.yaml`，Provider 与密钥在 `providers.yaml`，第三方插件配置在 `plugins/<id>.yaml`。
- **可嵌入运行时**：`internal/runtime` 提供 `New` / `Start` / `Stop` / `HandleEvent` / `Ask`，CLI 与未来 WebUI/GUI 共用同一套装配逻辑。
- **微内核插件**：事件去重、同会话串行调度、固定回合回路、上下文预算、工具循环、治理/渲染/动作路由、后台 Runner 与子 Agent、Trace/metrics/health。
- **认知与记忆**：Phase 6–11 已收口——结构化滚动摘要与健康度、可解释群聊准入策略、类型化 LongTerm 与 FTS5/BM25 稀疏检索、记忆/学习纠偏与脱敏审计、只读脱敏诊断快照、学习闭环与注入/污染阻断；LongTerm 默认不自动注入。

## 环境要求

- Go 1.26+（当前 `go.mod` 为 `go 1.26.5`）。

也可以先编译为独立二进制：

```bash
go build -o icarosu ./cmd/icarosu
```

下文示例使用 `go run ./cmd/icarosu`，替换为 `./icarosu` 效果相同。

## 快速开始

### 1. 初始化配置

```bash
go run ./cmd/icarosu config init
```

该命令会生成：

- `configs/core.yaml`：核心与内置插件配置；
- `configs/providers.yaml`：Provider 与 LLM/VLM 选择；
- `configs/plugins/README.md`：第三方插件配置说明。

然后编辑 `configs/providers.yaml`，填入真实的 `api_key`（或修改 `base_url` / `models` / 模型选择）。这些本地配置文件均已被 `.gitignore` 忽略，不会被提交。

### 2. 本地直接对话

```bash
go run ./cmd/icarosu chat
```

每行输入一条消息，回复直接写到 stdout；输入 EOF（Ctrl-D）后退出。本地命令：

| 命令 | 作用 |
|---|---|
| `/help` | 显示本地命令帮助 |
| `/clear` | 切换到新的本地会话，清空当前上下文 |
| `/exit` / `/quit` | 退出本地对话 |

### 3. 单次提问

适合脚本或管道调用；无位置参数时从 stdin 读取文本：

```bash
go run ./cmd/icarosu ask "你好"
go run ./cmd/icarosu ask --json "你好"
echo "来自管道的问题" | go run ./cmd/icarosu ask
```

`--json` 输出示例：

```json
{"text":"你好！","decision":{"kind":"reply","reason":"local"},"turn_id":"t_..."}
```

### 4. 校验与查看配置

```bash
go run ./cmd/icarosu config validate
go run ./cmd/icarosu config show
go run ./cmd/icarosu config show --json
```

`config show` 会对 `api_key`、`access_token`、`token` 等敏感字段输出 `***`，不会泄露真实值。

### 5. 常驻运行与 WebUI（含 OneBot 管理）

```bash
go run ./cmd/icarosu serve
```

`serve` 始终启动 WebUI（不再有 `--onebot` 参数），启动成功后向 stdout 打印摘要，结构化日志写 stderr：

```text
Icarosu server started
  config:   configs/core.yaml
  webui:    http://127.0.0.1:8080 (token: not set)
  adapters: onebot=stopped
  log:      info (stderr)
```

- WebUI 默认监听 `127.0.0.1:8080`（`plugins.interface.webui.addr`），监听非回环地址时必须设置 `token`；写操作（适配器启停/配置修改）在未设置 token 时返回 403。
- WebUI 页面可查看状态总览、模块上报、结构化日志（按级别/模块/关键字筛选）、插件、工具 Schema 与最近 Trace。
- 认知调试：输入 `conversation_id` 可查看当前情绪 PAD 与短期工作区（最近窗口、严格 schema v1 结构化滚动摘要、摘要健康度/脱敏失败与退避状态、热工具/热记忆）；学习区可按 scope、status 与 limit 筛选学习条目。
- Trace 卡片展示 `Tier`、`WorkingSummaryTokens` / `WorkingRecentTokens`、`Summary.*`（schema、水位、失败 code/reason、压缩比、耗时、pending、inflight/retry/next-retry）、`EmotionBefore` / `EmotionAfter`、`Attention.*`（mode/signal/概率/冷却/连续与窗口预算/would/final/defer）、`MemoryRecall.*`（query hash、过滤条件、降级/零结果/错误、候选与过滤原因）、`ToolSelection.*`（selector、kept/dropped、执行原因、排序原因、limit、fallback）、`RecalledMemoryIDs`、`Decision`、`Tools`、`LLM`、`Actions` 与 `Errors`；动态文本统一使用 `textContent` 或 HTML 转义。
- WebUI 只读 API 仅接受 `GET`/`HEAD`（其它方法返回 `405` 与 `Allow: GET, HEAD`），错误响应为不泄露内部细节的 JSON；同时启用 `Content-Security-Policy`、`X-Content-Type-Options`、`X-Frame-Options`、`Referrer-Policy` 与 API `Cache-Control: no-store`。same-origin 写入校验以请求 `Host` 为边界，反向代理部署需保持 Host 与对外来源一致。
- 适配器管理：在 WebUI 中启停/重启 OneBot，编辑 `ws_url`、`access_token`、`admin_ids`、`enabled`；保存后立即生效并写回 `configs/core.yaml`。`access_token` 只显示 `***`，不会返回真实值。
- 也可以直接在 `configs/core.yaml` 的 `plugins.adapter.onebot` 中配置：`enabled: true` 时启动即异步连接 OneBot v11 正向 WebSocket。
- WebUI API：`GET /healthz`、`/api/status`、`/api/modules`、`/api/logs?limit=&level=&module=&search=`、`/api/adapters`、`/api/plugins`、`/api/tools/schema`、`/api/traces`、`/api/emotion?conversation_id=`、`/api/memory/working?conversation_id=`、`/api/learning?scope=&status=&limit=`、`/api/cognition/audits?domain=&scope=&target_id=&cross_scope=&limit=`、`/api/cognition/diagnostics?conversation_id=&audit_limit=`、`/metrics`；`POST /api/adapters/{id}/start|stop|restart`、`PUT /api/adapters/{id}/config`（写操作需要 token，且校验同源）。

## CLI 命令参考

```text
icarosu [--config configs/core.yaml] <command> [flags]

chat                     本地直接对话（stdin/stdout）
ask [text...]            单次提问；无 text 时读 stdin
serve                    常驻运行并启动 WebUI（适配器在 WebUI 中管理）
config init              初始化配置模板
config validate          校验配置
config show              显示生效配置（敏感字段脱敏）
version                  显示版本
help                     显示帮助
```

| 命令 | 参数 | 说明 |
|---|---|---|
| `chat` | `--config <path>` | 使用 `adapter.local` 进行多轮本地对话 |
| `ask` | `--config <path>`、`--json`、`[text...]` | 单次提问，只输出回复文本或 JSON |
| `serve` | `--config <path>` | 常驻运行并启动 WebUI；适配器在 WebUI 中管理 |
| `config init` | `--dir <dir>`（默认 `configs`）、`--force` | 生成模板；已存在文件默认跳过，`--force` 覆盖 |
| `config validate` | `--config <path>` | 加载并校验配置 |
| `config show` | `--config <path>`、`--json` | 显示生效配置，敏感值脱敏 |
| `version` | 无 | 输出 `icarosu <version>` |
| `help` | 无 | 输出帮助 |

- `--config` 既可放在子命令前（全局），也可放在子命令后；默认值为 `configs/core.yaml`。
- `chat` / `ask` 的日志写到 stderr，stdout 只包含回复文本（`ask --json` 时为 JSON），方便管道使用；`serve` 的 stdout 只输出启动摘要，日志写 stderr。

## 配置

```text
configs/
  core.example.yaml       # 模板：核心 + 内置插件配置（跟踪）
  providers.example.yaml  # 模板：providers + llm/vlm 选择（跟踪）
  plugins/README.md       # 第三方插件配置说明（跟踪）
  core.yaml               # 本地真实配置（gitignore）
  providers.yaml          # 本地 Provider / 密钥（gitignore）
  plugins/<id>.yaml       # 本地第三方插件配置（gitignore）
```

### `core.yaml`

- `version: 1`，当前唯一支持的版本；不兼容旧的 `version: 12` 单文件配置，加载时不会迁移或改写文件。
- `providers_file` 指向 Provider 配置文件，`plugins_dir` 指向第三方插件配置目录，均相对于 `core.yaml` 所在目录解析。
- `log.level`：`debug` / `info` / `warn` / `error`。
- `store`：SQLite 存储配置；`dsn` 留空时关闭长期存储（分层记忆与学习自动降级）。
- `queue`：调度器 worker 数与队列缓冲。
- `context.max_tokens`：回合上下文预算（默认 3000，按约 3 字符 1 token 估算；超出时按优先级截断，预算耗尽则省略剩余块）。
- 上下文块按 Priority 降序进入预算：人格提示词、学习/表达记忆、`memory.summary`、`memory.recent`、复读提醒、场景约束与动态情绪等。LongTerm 默认不自动注入，只有显式 `memory_recall` 才会检索长期记忆。
- `memory.tiered.longterm.recall_budget_tokens` 是显式召回的**软预算**：至少返回第一条，第一条即使超预算也保留；当前只估算 `Content` 的 token，不含 `[kind] ` 前缀、换行等完整输出成本。
- `plugins.<插件ID>`：内置插件配置，内容直接是该插件的配置映射；未列出的插件使用插件自带的 `DefaultConfig()`。

模板中已包含以下内置插件配置段：

| 插件 ID | 作用 |
|---|---|
| `adapter.onebot` | OneBot v11 接入：`enabled`、`ws_url`、`access_token`、`admin_ids` |
| `persona.default` | 人格提示词；`system_prompt` 非空时覆盖结构化人格字段 |
| `drive.attention` | 触发与回复准入：硬触发（私聊/本地/@/关键词/`agent.result`）、`off`/`shadow`/`active` v2 软策略（概率、冷却、连续上限、滑动窗口预算）、有界延迟重投与 Trace `Attention` 决策快照；默认 `off` 兼容旧行为 |
| `drive.emotion` | 持久化 PAD 快慢轨情绪（衰减/增益/`debug_volatile`）、`EmotionProvider`、Trace `EmotionAfter`、高优先级风格块、memory salience 联动与统一 `ToolSelector`/`RankingReasons`；`emotion_set` 为 AdminOnly |
| `drive.respond` | 拖延回复与后台深度思考 |
| `governance.filter` | 群/用户白名单或黑名单 |
| `governance.safety` | 违禁词过滤；出站命中时先替换为 `***` 降级，再尝试 LLM 改写 |
| `interface.admin` | 15 个 AdminOnly 工具：状态/插件/模块/日志/适配器/Trace、只读手册、认知调试 `admin_emotion`/`admin_working_set`/`admin_learning`/`admin_memory_recall`，以及治理 `memory_correct`/`memory_forget`/`memory_restore`/`learning_correct`（支持 dry_run、显式 confirm 与管理员跨 scope 审计）；情绪/学习普通写入仍由 `emotion_set`、`learning_teach`、`learning_review` 承担 |
| `interface.webui` | WebUI：`addr`、`token`（`serve` 强制启用，无需 `enabled`）；含认知调试 API、脱敏认知审计 `/api/cognition/audits`、只读诊断快照 `/api/cognition/diagnostics` 与结构化 Trace（Attention/MemoryRecall 诊断）；认知端点只读 GET/HEAD |
| `memory.tiered` | 分层工作区：最近原文、pending 内部缓冲、严格 schema v1 结构化摘要与健康度、按最终 JSON 成本计价的输入预算、脱敏失败/退避重试、归档重放去重/倒序回填重排/安全连续前缀水位、原始消息持久化、重启重建；类型化 LongTerm（`fact`/`preference`/`episode`/`profile`）、状态与来源追溯、FTS5/BM25 + 短词 LIKE 回退/实际 schema 与触发器健康检查/索引降级与显式重建、显式 `memory_recall`/`memory_save`（`memory_save` 保留当前会话普通保存例外，非管理员禁止写 `global`，真实 Store 写脱敏审计；保存/召回阻断提示词注入与凭证污染）、`Trace.MemoryRecall` 候选/过滤原因/降级诊断、热工具/热记忆、TTL、话题过滤、导出与受保护压缩；v8 双向迁移合并冲突并写审计 payload，v9 增加 frozen/supersede 链、tombstone 与原子脱敏审计；摘要与 recent 按不可信历史数据注入，LongTerm 默认不自动注入 |
| `reflection.learning` | 统一学习闭环（新写仅 `expression`/`jargon`/`skill`，memory 类型拒绝写入）：采样抽取与敏感/污染防护、`candidate/active/pinned/archived/superseded/deleted` 状态机、来源证据与审计、成功/失败强化与自动归档、candidate 技能 ToolHints 验证晋升、`LearningProvider`/上下文注入、`learning_teach`/`learning_review`（普通审核/restore/delete/supersede 治理） |
| `reflection.steal` | 表情包识别与保存：`probability`、`directory` |
| `reflection.summarizer` | 对话/群聊总结（仅在无 Store 的回退路径注册，避免与 `memory.tiered` 重复摘要） |
| `reflection.replylog` | 记录最近助手回复并检测连续复读口癖，注入风格提醒：`max_replies`、`repeat_threshold` |
| `reflection.stylelearn` | 表达方式学习（旧插件；标准包在有统一学习 Store 时不再注册，仅在无 Store 时回退） |
| `reflection.jargonlearn` | 群内黑话/梗学习（旧插件；标准包在有统一学习 Store 时不再注册，仅在无 Store 时回退） |
| `reflection.membersync` | 群成员同步 |

### `providers.yaml`

- `providers.<name>`：`base_url`、`api_key` 与可选 `models` 列表（每项含 `name` 和 `kind: llm|vlm`）。
- `llm` / `vlm` 通过 `provider` + `model` 引用 Provider；`base_url` 与 `api_key` 由 Provider 自动解析。
- 校验规则：`llm.provider` / `vlm.provider` 必须存在；指定模型时必须出现在该 Provider 的 `models` 中且 `kind` 匹配；省略整个 `vlm` 段即关闭图片理解。
- 示例模板只包含 DeepSeek 配置；其他 OpenAI 兼容服务可按同样结构自行添加 Provider。

### 第三方插件配置

- 文件路径：`configs/plugins/<plugin-id>.yaml`，文件名去掉 `.yaml` 即插件 ID。
- 文件内容直接是该插件的配置映射，不需要再包一层 `config:`。
- 查找顺序：先查 `core.yaml` 的 `plugins.<plugin-id>`，再查外部插件目录；都找不到时由插件使用默认配置。

## 架构

- 内核（`internal/kernel`）：事件去重、同会话串行调度、固定回合回路、上下文预算、内核工具循环、治理/渲染/动作路由、通用后台 Runner、子 Agent、Trace/metrics/health、插件生命周期。
- 契约（`internal/sdk`）：`Plugin{ID()}` + 可选 `Start/Stop/Health` / `Reporter`，以及 `Observer` / `ContextProvider` / `Policy` / `Decider` / `Renderer` / `ToolProvider` / `ToolSelector` / `Responder` / `AdapterProvider` / `Runner` / `Agent` / `Emitter`；管理面可选接口 `ModuleView` / `LogSource` / `AdapterController` / `CognitiveView` / `MemoryRecallView` / `MemoryRecallFilterView` / `MemoryGovernance` / `LearningGovernance` / `CognitiveAuditView` / `DiagnosticView`。
- 日志与上报：`internal/logger`（结构化日志 + 内存缓冲 + `NewRuntime`）、`internal/observe`（模块 `Tracker`）、`internal/kernel/report.go`（`ModuleReports`）。
- 插件（`internal/plugins/...`）：全部通过构造器注入依赖，没有 manifest、没有 Host、没有运行时热重载；关闭插件 = 启动时不注册。
- 运行时（`internal/runtime`）：`New` / `Start` / `Stop` / `HandleEvent` / `Ask` / `WebUIAddr` / `Logs` / `ModuleReports`，供 CLI 与未来 WebUI/GUI 复用；`WebUI: true` 时装配 OneBot 插件、适配器管理与可观测视图。
- CLI（`internal/cli` + `cmd/icarosu`）：`chat` / `ask` / `serve` / `config init|validate|show` / `version` / `help`。
- 装配（`bundles/standard`）：显式列出第一方插件；`standard.Build` 不包含 adapter，由 runtime 注入 `adapter.local`（`chat`/`ask`）或 `adapter.onebot`（`serve` WebUI 模式，可在 WebUI 中动态启停）。

### 作为库嵌入

```go
cfg, err := config.Load("configs/core.yaml")
if err != nil {
    return err
}
rt, err := runtime.New(cfg, runtime.Options{
    Adapter: runtime.AdapterNone, // 或 runtime.AdapterLocal
    WebUI:   false,               // true 时启动 WebUI 并装配可管理的 OneBot 适配器
})
if err != nil {
    return err
}
if err := rt.Start(ctx); err != nil {
    return err
}
defer rt.Stop(context.Background())

res, err := rt.Ask(ctx, "你好")
if err != nil {
    return err
}
fmt.Println(res.Text)
```

`Runtime.Kernel()` 返回底层内核，可用于读取 Trace、健康状态或扩展插件；`Runtime.HandleEvent(ctx, ev)` 可直接提交平台中立的 `sdk.Event`；`Runtime.ModuleReports(ctx)` 返回模块运行上报，`Runtime.Logs()` 返回内存日志缓冲。

## 目录

```text
cmd/icarosu/              薄 CLI 入口
configs/                  配置模板与 embed
bundles/standard/         标准插件包
internal/
  sdk/                    插件与内核契约
  kernel/                 微内核
  runtime/                可嵌入运行时装配
  cli/                    命令行子命令
  plugins/                第一方插件
    adapter/local/        本地直接循环（chat/ask）
    adapter/onebot/       OneBot v11（serve/WebUI 动态管理，客户端内嵌）
    drive/                attention / emotion / respond
    governance/           filter / safety
    interface/            admin / webui
    memory/               recent / tiered
    persona/default/
    reflection/           learning / stylelearn / jargonlearn / summarizer / membersync / steal / replylog
    renderer/default/
    tool/                 time / system
  store/                  SQLite（schema v8）
  llm/ vlm/ meme/ logger/ config/
  archtest/ linttest/     架构与清单/密钥检查
data/                     SQLite 与表情包（不入库）
```

## 开发

```bash
make build      # 编译
make test       # 测试
make vet        # 静态检查
make fmt        # 格式化
make run        # 本地直接对话（chat --config configs/core.yaml）
make run-serve  # 常驻运行并启动 WebUI（serve --config configs/core.yaml）
make docker-up  # docker compose 启动（serve + WebUI，在页面内管理 OneBot）
```

`make run` / `make run-serve` 使用 `configs/core.yaml`，首次使用前先执行 `go run ./cmd/icarosu config init` 并填写 `configs/providers.yaml`。

提交前可运行：

```bash
gofmt -l .
go build ./...
go vet ./...
go test -count=1 ./...
go test ./internal/linttest
```

`internal/linttest` 的 `TestNoHardcodedSecrets` 会扫描仓库中的疑似密钥与私有地址；本地配置文件已从扫描中排除。

## 文档

- [docs/BRAIN.md](docs/BRAIN.md)：内核边界、回合回路、插件契约、工具循环、Runner/Agent 与事件约定
- [docs/PLAN-BRAIN.md](docs/PLAN-BRAIN.md)：极简大脑实施计划与评审修订记录
- [docs/PLUGIN_DEV.md](docs/PLUGIN_DEV.md)：插件开发推荐
- [docs/RULES.md](docs/RULES.md)：开发规矩与 CI 守则
- [docs/PLAN-LEARNING-EMOTION.md](docs/PLAN-LEARNING-EMOTION.md)：学习、情绪与分层记忆设计
- `docs/ARCHITECTURE.md` / `docs/KERNEL.md` / `docs/PLAN.md`：旧 runtime 时期的历史文档（旧 runtime 已删除）

## 许可证

[MIT](LICENSE)
