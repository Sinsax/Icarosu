# 安全过滤

命中 `forbidden` 关键词时拒绝事件（入站 `Policy`），并在回复发出前检查（出站 `OutputPolicy`）。

- 出站命中时同时实现 `OutputSanitizer`：把违禁词替换为 `***`，供内核降级发送；若替换后为空则返回错误，由内核尝试 LLM 改写，仍失败才静默。
