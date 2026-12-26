# 默认人格

从配置生成系统提示词（ContextProvider，Priority 100 / Budget 500）。

- `system_prompt` 非空时直接作为唯一的 system block，忽略结构化人格字段。
- 否则由 `name` / `nicknames` / `personality` / `speaking_style` / `background` 拼出提示词；全空时使用默认人格。
- 不注册本插件时，内核没有 system prompt，退化为只有用户消息的纯 chatbox。
