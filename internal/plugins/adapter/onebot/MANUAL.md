# OneBot adapter

负责 OneBot v11 事件归一化与 Action 发送，客户端内嵌在 adapter 包内。

配置项：`enabled`、`ws_url`、`access_token`、`admin_ids`。

- `enabled: false`（默认）时启动不连接；`serve` 模式下可在 WebUI 适配器管理中启动/停止/重启并写回 `core.yaml`。
- 连接为异步建立，不阻塞 WebUI 启动；未连接时发送与成员查询返回明确错误。
- 状态机：`stopped` / `connecting` / `running` / `error`；上报 `events_received`、`events_dropped`、`actions_sent`、`send_errors` 等计数器。
- `access_token` 在状态与日志中只以是否设置表示，接口返回脱敏值 `***`。
