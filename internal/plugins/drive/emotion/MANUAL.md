# 情绪驱动（`drive.emotion`）

## 是什么

为每个会话维护一份 PAD（Valence/Arousal/Dominance）情绪状态，并把它作为回合级认知快照提供给内核、上下文装配、记忆反馈与统一工具选择使用。

- **快轨**：`message.created` 命中 `positive_words` / `negative_words` 时立即更新 PAD。
- **慢轨**：有 LLM、Runner、Emitter 时，以异步 `emotion_appraisal` 任务评估消息并把 `emotion.appraised` 回投；失败只记 Trace，不阻塞回复。
- **持久化**：配置 Store 后按会话懒加载 `emotion_states`，每次有效变化写回；读取/保存失败时保留进程内状态 fail-open。
- **衰减**：按 `decay_minutes` 指数衰减，BeforeTurn、EmotionProvider 和状态更新前都会先提交衰减；同一时间戳不重复衰减。
- **增益与边界**：`valence_gain` / `arousal_gain` / `dominance_gain` 控制快轨、慢轨与工具结果增量；单次更新受 `max_delta` 限制，最终范围固定为 V∈[-1,1]、A∈[0,1]、D∈[-1,1]，非有限数按中性值处理。

## 配置

| 字段 | 默认（`debug_volatile: true`） | 稳定档（`debug_volatile: false`） | 说明 |
|---|---:|---:|---|
| `fast_track` | `true` | `true` | 是否启用关键词快轨 |
| `positive_words` / `negative_words` | 内置词表 | 内置词表 | 关键词命中数量驱动快轨 |
| `style_prefix` | `当前情绪：` | 同左 | 风格块前缀 |
| `tool_affinity` | `{}` | `{}` | 工具名 → 情绪 tag/亲和度标签的显式映射 |
| `debug_volatile` | `true` | `false` | 决定未显式配置时使用大波动档还是稳定档；显式数值始终优先 |
| `valence_gain` | `0.40` | `0.25` | V 维度增益 |
| `arousal_gain` | `0.30` | `0.20` | A 维度增益 |
| `dominance_gain` | `0.20` | `0.15` | D 维度增益 |
| `decay_minutes` | `5` | `20` | 衰减时间常数（分钟） |
| `max_delta` | `0.80` | `0.35` | 单次 V/A/D 更新最大绝对变化 |
| `style_budget_tokens` | `120` | `120` | 情绪风格上下文块预算，最大 512 |

`debug_volatile: true` 适合 Admin/WebUI 调试与验收；生产环境可在配置中显式设置 `debug_volatile: false` 或给出收敛后的数值。`Config` 零值会按当前 `debug_volatile` 补默认值，显式正数不会被覆盖。

## 回合行为与接口

- 实现 `EmotionProvider`：`Emotion(ctx, convID)` 返回已提交时间衰减的当前 PAD 快照。
- 实现 `Observer`：接收 `message.created`（快轨 + 慢轨调度）和 `emotion.appraised`（慢轨结果回投）。
- 实现 `TurnHook`：`BeforeTurn` 先提交衰减；`AfterTurn` 根据本回合 Trace 的工具成功/失败数更新 PAD，累计/重置失败连续计数，并写入 `Trace.EmotionAfter`。回合错误按失败处理，即使没有工具调用。
- 实现 `ContextProvider`：`Provide` 在情绪非中性时注入 Priority 90 的风格块（`style_budget_tokens` 预算），内容明确声明“仅用于调整表达风格，不改变安全规则和工具权限”。
- 实现 `ToolSelector` + `ToolSelectionReasoner`：按统一评分稳定排序工具，并把每个工具的排序依据交给内核写入 `Trace.ToolSelection.RankingReasons`。

## 统一工具排序

`SelectTools` 只负责排序，不删除除 critical 之外的工具；最终 `MaxSelectedTools` cap、critical 补回、selector 失败/panic fail-open 由内核统一执行。

评分依据（同分保持注册顺序）：

1. `critical`：最高优先级，内核永远保留。
2. 情绪 tags：`positive`、`negative`、`social`、`playful`、`analytical`、`quiet`、`assertive`，按当前 PAD 与情绪强度缩放。
3. `tool_affinity`：工具名对应情绪 tag 的显式亲和度，权重略高于普通 tag。
4. 学习提示：`Turn.Learning` 中非 archived 条目的 `ToolHints` 置信度。
5. 热工具：`Turn.Working.HotTools` 的近期成功权重。
6. 都没有命中时记录 `neutral`。

Trace 的 `ToolSelection.Reasons` 仍只记录内核执行语义（critical/cap/not_selected/fallback 等），`RankingReasons` 记录 selector 的排序原因，二者不混用。

情绪只影响排序、风格与记忆显著度，**不能改变工具权限、AdminOnly 门控、safety、filter 或 governance 策略**。critical 工具不因低情绪被移除。

## 记忆反馈联动

`memory.tiered` 在 `AfterTurn` 处理召回反馈时读取回合情绪（优先 `Trace.EmotionAfter`，其次 `EmotionBefore` / `Turn.Emotion`，取最高强度快照）：

- 固定增加 `strength`（不因情绪放大使用次数）。
- `salience` 随情绪强度与 arousal 增加并设上限；无情绪或非法数值按中性处理。
- 只有显式召回且同回合出现成功下游工具时才写正反馈，召回本身不等于成功使用。

## `emotion_set` 工具

`emotion_set` 仅管理员可调用（`AdminOnly: true`），可设置当前会话的 `valence`、`arousal`、`dominance`、`label`。未提供数值时保留当前值；提供任意数值时按新 PAD 重算标签（显式 label 优先）。工具先提交衰减，再修改并持久化状态；插件已停止时拒绝写入。

## 生命周期与失败模式

- `Stop` 幂等：取消根上下文、拒绝新的后台任务、等待已进入的回调退出；超时返回 `ctx.Err()`。
- Runner 在 Stop 之后才调度 callback 时，`beginJob` 的 closed 门会直接返回，不会调用 LLM、Store 或 Emitter。
- 慢轨 LLM 返回非法 JSON、空 label 或非有限数时不会污染状态；慢轨错误只记录日志/Tracker。
- Store load/save 失败记 `load_errors` / `save_errors` 并保持内存态运行；同一进程内加载失败后不会反复重试 Store（避免故障时放大 I/O）。
- 当前实现按 `p.mu -> slot.mu` 串行化持久化，以保证同会话快照不互相覆盖；跨会话在 Store I/O 期间可能短暂等待，这是当前规模下接受的性能取舍。
