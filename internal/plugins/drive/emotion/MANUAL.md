# 情绪驱动

## 是什么

维护每个会话的 PAD 情绪状态：关键词快轨打分 + 异步 LLM 评估慢轨（`emotion.appraised` 事件回投）。

- `Provide`：注入情绪风格块（Priority 90）。
- `SelectTools`：按情绪亲和度重排工具。
- `emotion_set`：管理员手动设置情绪。

## 失败模式

子任务失败只记 Trace，不回滚已有情绪状态。
