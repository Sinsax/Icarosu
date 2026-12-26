# 本地直接循环

从 stdin 读取一行文本，直接提交为 `local:main` 会话的事件；回合回复写回 stdout。

- 无需 OneBot/QQ 配置，适合本地调试与直接对话。
- 本地用户默认标记为管理员，可用管理员工具。
- 输入 EOF 后 `Done()` 关闭；`cmd/icarosu -local` 会在 EOF 后退出。
- 本地命令：`/help` 显示帮助；`/clear` 切换到新的本地会话 ID 以清空上下文；`/exit` 或 `/quit` 退出。
