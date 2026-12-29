# 对话总结

每 threshold 条消息异步调用 LLM 总结当前会话，下一次回合作为上下文注入（Priority 60）。群聊使用“群聊总结”提示词与标签，私聊/本地使用通用“对话总结”。

注意：当配置了长期存储（`store.dsn` 非空）时，`memory.tiered` 已包含最近窗口与摘要，`standard.Build` 不会再注册本插件，避免重复注入 `memory.summary`；本插件只在无 Store 的回退路径启用。
