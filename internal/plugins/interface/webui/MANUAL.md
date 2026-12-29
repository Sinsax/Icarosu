# Web 管理台

由 `icarosu serve` 强制启用（`runtime.Options.WebUI`），无需 `enabled` 配置项。

## 功能

- 状态总览：健康、模块/插件/适配器数量、核心 metrics、日志与 Trace 计数。
- 适配器管理：查看 OneBot 状态/统计/脱敏配置，启动/停止/重启，编辑 `ws_url`、`access_token`、`admin_ids`、`enabled` 并持久化到 `core.yaml`。
- 模块上报：内核、服务、适配器与全部插件的状态、计数器、最近活动、最近错误与详情。
- 日志：按最低级别、模块、关键字筛选最近结构化日志；级别样式使用白名单 class。
- 插件列表、工具 Schema、最近 Trace。
- 认知调试：按 `conversation_id` 查询当前情绪 PAD 与短期工作区；按 scope/status/limit 查询学习审核列表。
- 结构化 Trace 卡片：展示 `Tier`、`WorkingSummaryTokens` / `WorkingRecentTokens`、`EmotionBefore` / `EmotionAfter`、`ToolSelection.*`（`Selector`、`Kept`、`Dropped`、`Reasons`、`RankingReasons`、`Limit`、`Fallback`）、`RecalledMemoryIDs`、`Decision`、`Tools`、`LLM`、`Actions` 与 `Errors`。

页面中的动态值通过 `textContent` 或 `esc()` 写入，日志级别 class 与渲染路径使用白名单，避免把日志/Trace/模块详情当作可信 HTML。

## API

所有只读 API 只接受 `GET` 与 `HEAD`；其它方法返回 `405` 并带 `Allow: GET, HEAD`。错误体为不泄露内部错误细节的泛化 JSON（详细错误仅写服务端日志）。

- `GET /healthz`
- `GET /api/status`
- `GET /api/modules`
- `GET /api/logs?limit=&level=&module=&search=`
- `GET /api/adapters`
- `POST /api/adapters/{id}/start|stop|restart`
- `PUT` / `PATCH /api/adapters/{id}/config`
- `GET /api/plugins`
- `GET /api/tools/schema?name=`
- `GET /api/traces?limit=`
- `GET /api/emotion?conversation_id=`：返回指定会话当前 PAD 快照。未知 conversation 可能返回中性初态或触发情绪懒加载。
- `GET /api/memory/working?conversation_id=`：返回 WorkingSet（最近窗口、滚动摘要、scene、热工具、热记忆、情绪等）。
- `GET /api/learning?scope=&status=&limit=`：返回学习条目审核列表；`status` 仅允许 `candidate` / `active` / `pinned` / `archived`，`limit` 为正整数且上限 200。
- `GET /metrics`

`/api/emotion` 与 `/api/memory/working` 缺少 `conversation_id` 时返回 `400`；认知视图或存储不可用时返回 `501` / `500` 泛化错误。

## 鉴权与安全边界

- 监听非回环地址时必须设置 `token`；否则 `Start` 失败。
- 设置 `token` 后，除 `/` 与 `/healthz` 外的所有 API 都需要 `Authorization: Bearer <token>`，认证失败返回 `401`。
- 未设置 token 时写操作（适配器启停/配置修改）返回 `403`。
- 写操作额外校验 same-origin：若带 `Origin`，其 scheme/host/port 必须与请求 `Host` 一致；`Origin: null`、带路径/凭据的 Origin 与跨源请求返回 `403`。该校验依赖请求 `Host`，经反向代理部署时必须保持并明确 Host 边界。
- 响应附带 `Content-Security-Policy`、`X-Content-Type-Options: nosniff`、`X-Frame-Options: DENY`、`Referrer-Policy: no-referrer`；API 响应带 `Cache-Control: no-store`。CSP 为兼容内联页面仍包含 `'unsafe-inline'`，因此页面代码继续使用转义/`textContent` 作为 XSS 防线。
