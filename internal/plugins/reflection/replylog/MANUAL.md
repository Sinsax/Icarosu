# 回复日志与复读检测

记录每个会话最近发出的助手回复（`max_replies`，默认 10），检测连续 `repeat_threshold`（默认 3）条回复是否反复使用同一句尾口癖/句式；检测到时在下一回合注入一条风格提醒（`replylog.style_hint`，Priority 35），提示换个说法。

- 配置：`max_replies`、`repeat_threshold`。
- 提醒在回复变得多样后自动清除。
- 只观察与提醒，不修改已发出的消息。
