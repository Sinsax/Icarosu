# Web 管理台

由 `icarosu serve` 强制启用（`runtime.Options.WebUI`），无需 `enabled` 配置项。

功能：

- 状态总览：健康、模块/插件/适配器数量、核心 metrics、日志与 Trace 计数。
- 适配器管理：查看 OneBot 状态/统计/脱敏配置，启动/停止/重启，编辑 `ws_url`、`access_token`、`admin_ids`、`enabled` 并持久化到 `core.yaml`。
- 模块上报：内核、服务、适配器与全部插件的状态、计数器、最近活动、最近错误与详情。
- 日志：按最低级别、模块、关键字筛选最近结构化日志。
- 插件列表、工具 Schema、最近 Trace。

API：

- `GET /healthz`、`GET /api/status`、`GET /api/modules`、`GET /api/logs?limit=&level=&module=&search=`
- `GET /api/adapters`、`POST /api/adapters/{id}/start|stop|restart`、`PUT /api/adapters/{id}/config`
- `GET /api/plugins`、`GET /api/tools/schema?name=`、`GET /api/traces?limit=`、`GET /metrics`

鉴权：设置 `token` 后所有 API 需要 `Authorization: Bearer <token>`；未设置 token 时写操作返回 403。监听非回环地址时必须设置 token。
