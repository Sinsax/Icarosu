# Web 管理台

由 `icarosu serve` 强制启用（`runtime.Options.WebUI`），无需 `enabled` 配置项。

## 功能

- 状态总览：健康、模块/插件/适配器数量、核心 metrics、日志与 Trace 计数。
- 适配器管理：查看 OneBot 状态/统计/脱敏配置，启动/停止/重启，编辑 `ws_url`、`access_token`、`admin_ids`、`enabled` 并持久化到 `core.yaml`。
- 模块上报：内核、服务、适配器与全部插件的状态、计数器、最近活动、最近错误与详情。
- 日志：按最低级别、模块、关键字筛选最近结构化日志；级别样式使用白名单 class。
- 插件列表、工具 Schema、最近 Trace。
- 认知调试：按 `conversation_id` 查询当前情绪 PAD 与短期工作区；按 scope/status/limit 查询学习审核列表；按 domain/scope/target_id/cross_scope/limit 查询脱敏认知审计；按可选 `conversation_id` 与 `audit_limit` 导出脱敏诊断快照。
- 脱敏诊断快照：默认不含聊天正文、完整会话/用户标识、token 与密钥，并携带 `Omitted` / `Missing` / `Truncated` 标记；页面提示与结果仅通过 `textContent` 渲染。
- 结构化 Trace 卡片：展示 `Tier`、`WorkingSummaryTokens` / `WorkingRecentTokens`、`EmotionBefore` / `EmotionAfter`、`Attention.*`（模式、信号、采样、冷却与连续回复/窗口预算、shadow 与最终决策）、`MemoryRecall.*`（查询摘要、过滤条件、降级/零结果/错误、候选截断与候选明细）、`ToolSelection.*`（`Selector`、`Kept`、`Dropped`、`Reasons`、`RankingReasons`、`Limit`、`Fallback`）、`RecalledMemoryIDs`、`Decision`、`Tools`、`LLM`、`Actions` 与 `Errors`。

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
- `GET /api/memory/working?conversation_id=`：返回只读 WorkingSet 投影（最近窗口、滚动摘要、scene、热工具、热记忆、情绪等）；通过 `WorkingSetReadOnlyView`/`SummaryHealthView` 读取，不触发摘要 LLM、归档或数据库写入。
- `GET /api/learning?scope=&status=&limit=`：返回学习条目审核列表；`status` 仅允许 `candidate` / `active` / `pinned` / `archived` / `superseded` / `deleted`，`limit` 为正整数且上限 200。
- `GET /api/cognition/audits?domain=&scope=&target_id=&cross_scope=&limit=`：返回已脱敏的认知治理审计；`domain` 为空或 `memory` / `learning`，`cross_scope` 仅接受布尔值，`limit` 默认 50 且上限 200。缺少可选审计视图时返回 `501` 与明确泛化错误。
- `GET /api/cognition/diagnostics?conversation_id=&audit_limit=`：导出只读脱敏诊断快照。`conversation_id` 可省略，若提供则最长 256 个字符且不得包含控制字符；`audit_limit` 为正整数，默认 20，超过 100 时截断为 100 并在快照中标记 `AuditsTruncated`/`Truncated`。非法参数返回不回显输入的 `400`，缺少可选诊断视图返回 `501`，内部错误记录日志并返回泛化 `500`。
- `GET /metrics`

`/api/emotion` 与 `/api/memory/working` 缺少 `conversation_id` 时返回 `400`；认知视图、审计视图、诊断视图或存储不可用时返回 `501` / `500` 泛化错误。新增的认知审计与诊断端点均为只读 `GET` / `HEAD`，不接受写入方法。

## 鉴权与安全边界

- 监听非回环地址时必须设置 `token`；否则 `Start` 失败。
- 设置 `token` 后，除 `/` 与 `/healthz` 外的所有 API 都需要 `Authorization: Bearer <token>`，认证失败返回 `401`。
- 未设置 token 时写操作（适配器启停/配置修改）返回 `403`。
- 写操作额外校验 same-origin：若带 `Origin`，其 scheme/host/port 必须与请求 `Host` 一致；`Origin: null`、带路径/凭据的 Origin 与跨源请求返回 `403`。该校验依赖请求 `Host`，经反向代理部署时必须保持并明确 Host 边界。
- 响应附带 `Content-Security-Policy`、`X-Content-Type-Options: nosniff`、`X-Frame-Options: DENY`、`Referrer-Policy: no-referrer`；API 响应带 `Cache-Control: no-store`。CSP 为兼容内联页面仍包含 `'unsafe-inline'`，因此页面代码继续使用转义/`textContent` 作为 XSS 防线。
