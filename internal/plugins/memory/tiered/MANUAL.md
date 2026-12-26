# 分层记忆

## 是什么

维护当前会话的最近消息窗口（含助手回复）、压缩水位摘要与长期记忆条目（`memory_items`），并提供显式记忆工具。

## 工具

- `memory_recall`：按关键词检索当前会话（或 `scope=global`）的长期记忆，返回条目并强化。
- `memory_save`：保存一条长期记忆（`kind=fact/preference/relationship/event`）。

## 失败模式

未配置 store 时工具返回错误；摘要失败时保留原文与 pending，下一轮重试。
