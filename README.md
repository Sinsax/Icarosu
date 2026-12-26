# Icarosu

Go 编写的 AI 聊天机器人：微内核 + 编译期插件，默认在本地直接对话，按需接入 OneBot v11 平台。

## 快速开始

默认使用本地直接循环（stdin/stdout），不需要 OneBot 或 QQ 配置：

```bash
cp configs/config.example.yaml configs/config.yaml
cp configs/llm.yaml configs/llm.local.yaml
# 编辑 configs/llm.local.yaml 填入 provider / api_key / model
go run ./cmd/icarosu -config configs/config.yaml
```

每行输入一条消息，回复直接写到 stdout；输入 EOF（Ctrl-D）后退出。本地命令：`/help`、`/clear`（开始新会话并清空上下文）、`/exit`。

需要接入 QQ（NapCat / Lagrange 等 OneBot v11 正向 WebSocket）时显式开启：

```bash
go run ./cmd/icarosu -config configs/config.yaml -onebot
```

需要配置 `qq.onebot.ws_url`（以及可选的 `qq.onebot.access_token`）；`configs/config.yaml` 的 `bot.self_id`、`bot.admin_ids` 用于识别自己与管理员。

## 架构

- 内核（`internal/kernel`）：事件去重、同会话串行调度、固定回合回路、上下文预算、内核工具循环、治理/渲染/动作路由、通用后台 Runner、子 Agent、Trace/metrics/health、插件生命周期。
- 契约（`internal/sdk`）：`Plugin{ID()}` + 可选 `Start/Stop/Health`，以及 `Observer` / `ContextProvider` / `Policy` / `Decider` / `Renderer` / `ToolProvider` / `ToolSelector` / `Responder` / `AdapterProvider` / `Runner` / `Agent` / `Emitter`。
- 插件（`internal/plugins/...`）：全部通过构造器注入依赖，没有 manifest、没有 Host、没有运行时热重载；关闭插件 = 启动时不注册。
- 装配（`bundles/standard` + `cmd/icarosu`）：显式列出第一方插件；默认装配 `adapter.local`，`-onebot` 时才装配 `adapter.onebot`。

插件配置写在 `configs/config.yaml` 顶层 `plugins:<插件ID>` 段，缺失时回退到主配置旧字段。

## 目录

```
cmd/icarosu/              入口（默认本地循环，-onebot 接 OneBot）
bundles/standard/         标准插件包
internal/
  sdk/                    插件与内核契约
  kernel/                 微内核
  plugins/                第一方插件
    adapter/local/        本地直接循环（默认）
    adapter/onebot/       OneBot v11（可选，客户端内嵌）
    drive/                attention / emotion / respond
    governance/           filter / safety
    interface/            admin / webui
    memory/               recent / tiered
    persona/default/
    reflection/           learning / stylelearn / jargonlearn / summarizer / membersync / steal / replylog
    renderer/default/
    tool/                 time / system
  store/                  SQLite（schema v5）
  llm/ vlm/ meme/ logger/ config/
  archtest/ linttest/     架构与清单/密钥检查
configs/                  配置模板
data/                     SQLite 与表情包（不入库）
```

## 命令

```bash
make build      # 编译
make test       # 测试
make vet        # 静态检查
make fmt        # 格式化
make run        # 本地直接循环
make run-onebot # OneBot 模式
make docker-up  # docker compose 启动（OneBot 模式）
```

## 文档

- [docs/BRAIN.md](docs/BRAIN.md)：内核边界、回合回路、插件契约、工具循环、Runner/Agent 与事件约定
- [docs/PLAN-BRAIN.md](docs/PLAN-BRAIN.md)：极简大脑实施计划与评审修订记录
- [docs/PLUGIN_DEV.md](docs/PLUGIN_DEV.md)：插件开发推荐
- [docs/RULES.md](docs/RULES.md)：开发规矩与 CI 守则
- [docs/PLAN-LEARNING-EMOTION.md](docs/PLAN-LEARNING-EMOTION.md)：学习、情绪与分层记忆设计
- `docs/ARCHITECTURE.md` / `docs/KERNEL.md` / `docs/PLAN.md`：旧 runtime 时期的历史文档（旧 runtime 已删除）

## 许可证

[MIT](LICENSE)
