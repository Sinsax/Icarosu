# 拖延与深度思考

## 是什么

作为 `Responder`：普通消息回退默认生成；长消息/被 @ 时先返回一句短拖延，同时把深度思考交给子 Agent，完成后通过 `agent.result` 事件回投。

## 约定

- `agent.result` 事件直接透传结果文本，不递归调用 LLM。
- 每会话维护 generation，过期结果丢弃；`CancelKey` 用于替换旧任务。
- `Emit` 时自包含 `Conversation/Actor/Self/Parts`，`Meta` 带 `parent_turn/agent/gen`。
