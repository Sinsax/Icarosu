# 学习能力、情绪与分层记忆阶段审查记录

> 配套计划：[PLAN-LEARNING-EMOTION.md](PLAN-LEARNING-EMOTION.md)。每个 Phase 完成后记录改动、关键决策、验证、代码审查发现、风险与阶段结论；未完成的后续阶段明确标注为待办。

## 通用验证命令

```bash
gofmt -l .
git diff --check
GOCACHE=/tmp/icarosu-gocache go vet ./...
GOCACHE=/tmp/icarosu-gocache go build ./...
GOCACHE=/tmp/icarosu-gocache go test ./... -count=1
```

> 沙箱禁止监听回环端口时，全量测试会因 `httptest` 绑定 `[::1]` 失败；该情况需在允许回环监听的权限下重跑并记录真实结果。

## Phase 0：契约与存储

### 改动范围

- `internal/sdk/cognitive.go`、`context.go`、`trace.go`、`tool.go`：认知快照类型、三类单例 Provider、`CognitiveView`、Trace 调试字段、工具 tags。
- `internal/kernel/turn.go`、`kernel.go`、`registry.go`：回合级快照注入、Provider panic/error fail-open、Trace token 估算、统一工具选择边界（critical / cap / 稳定顺序 / selector fail-open / reasons）。
- `internal/store/schema.go`、`db.go` 及 cognitive repo：schema v5 → v6 → v7 迁移，部分迁移库补建、重复数据清理、唯一索引、未来版本拒绝，以及 memory / learning / conversation / tool_usage / emotion 的读写范围约束。
- 测试：`internal/kernel/cognition_test.go`、`context_budget_test.go`、`token_budget_internal_test.go`、`tool_selection_boundary_test.go`，`internal/store/cognitive_repo_test.go`，以及既有 kernel/store/runtime 测试。
- 文档：`docs/PLAN-LEARNING-EMOTION.md`、`docs/BRAIN.md`、`README.md` 更新为 Phase 0 实际状态；配置示例与 MANUAL 在 Phase 1–3 随插件重构同步收口。

### 关键决策

- 认知快照是回合级只读投影，Provider 失败不得阻塞主回合；错误写入 Trace。
- 工具选择由内核兜底：critical 永不丢失，selector 只能排序/选择非 critical 候选，失败时 fail-open，cap 仍生效。
- Store 迁移必须能从部分执行过的历史库前进；高于当前支持版本的 schema 拒绝打开。
- 学习/记忆/情绪字段作为纯数据契约放在 SDK，不把插件策略塞回内核。

### 验证结果

已执行并通过：

```text
gofmt -l .                                   -> 无输出
git diff --check                             -> 通过
GOCACHE=/tmp/icarosu-gocache go vet ./...    -> 通过
GOCACHE=/tmp/icarosu-gocache go build ./...  -> 通过
GOCACHE=/tmp/icarosu-gocache go test ./... -count=1 -> 全绿（允许回环端口权限）
```

定向测试也通过：`./internal/kernel`、`./internal/sdk`、`./internal/store`、`./bundles/standard`。

### 代码审查发现

- 已修复：`truncateBlockContent` 在 `maxTokens=1` 时输出 `甲…` 属于合法 1-token/UTF-8 安全结果，原先测试期望过强，已改为边界断言。
- 已修复：部分 v5 库缺少旧表时，v6/v7 迁移会因清理或建索引失败；现在迁移前补建表和旧索引。
- 已修复：memory confidence/strength/salience 与 learning confidence 缺少写入边界；repo 已 clamp。
- 已知待办（Phase 1）：`TouchMemoryItem` 现在把召回等同一次成功使用，必须拆分为召回计数与后续成功反馈。
- 已知待办（Phase 2）：`SetLearningStatus` 尚无状态枚举校验；learning upsert 的晋升/覆盖规则需按最终生命周期审查。
- 已知待办（Phase 3）：当前 emotion 仍是内存态与简单选择器，尚未接入 persistence/EmotionProvider。

### 已知风险

- 当前 config 模板仍包含旧的 `auto_recall_limit: 3`，与“LongTerm 默认不自动注入”的最终目标冲突；Phase 1 替换配置时必须移除旧字段及迁移说明。
- Store 与 repo 已准备好，但 Phase 1–3 插件尚未使用全部新表，因此不能把当前运行态当作完整认知闭环。

### 阶段结论

**Phase 0 完成。** 契约、schema v7/repo、内核边界与基础回归均已通过验证；可以进入 Phase 1。Phase 1–5 尚未完成，本记录不构成最终交付汇报。


## Phase 1：memory.tiered（WorkingSet + LongTerm）

### 改动范围

- `internal/plugins/memory/tiered/plugin.go`、`plugin_test.go`：实现按 profile 的双水位窗口、pending 内部缓冲、滚动摘要与 `summary_upto`、原始消息归档、重启重建、LongTerm 显式召回、召回/成功反馈分离、热工具、热记忆、TTL、话题过滤、导出与受保护压缩。
- `internal/store/memory_item_repo.go`：保留 `RecordMemoryFeedback` 默认时间行为，新增 `RecordMemoryFeedbackAt` 让插件注入时钟；修复 fake clock 下热记忆 `LastUsedAt` 与插件时间语义不一致的问题。
- 配置与文档：`configs/core.yaml`、`configs/core.example.yaml`、`internal/plugins/memory/tiered/MANUAL.md`、`README.md`、`docs/BRAIN.md` 收口旧字段和旧行为说明；移除 `auto_recall_limit` / `compress_after` 等失效配置。
- 新增行为测试：零值配置回退默认、`DefaultConfig` 后 JSON/YAML 显式 `save_all=false` 与 profile 覆盖保留、runtime `cfg.Plugin` 解码保持 initialized、注入时钟反馈、Stop 取消并等待在途摘要、并发归档唯一性。
- 修复后的语义边界：`pending` 是不注入当前上下文的内部未压缩缓冲；当前模型上下文固定为 `summary + recent`，100 条消息场景下 watermark 可停在 90，最后 5 条 recent 与 5 条 pending 原文仍保存在 `conversation_messages`，不丢失、不与摘要重复。

### 关键决策

- **摘要水位只覆盖已压缩批次**：`summary_upto` 仅在 LLM 成功且状态持久化后单调推进；Store 保存失败或摘要失败不推进水位，pending 保留并在后续 `BeforeTurn`/`Provide`/`Observe`/`WorkingSet` 重试。
- **召回不等于使用**：`memory_recall` 只记录 `TurnID -> memory IDs`；仅当同回合后续存在成功下游工具时，`AfterTurn` 才调用反馈。`Trace.RecalledMemoryIDs` 始终记录召回结果用于调试。
- **LongTerm 默认不注入**：`Provide` 只输出 `memory.summary`/`memory.recent`，不产生 `memory.recalled`。显式工具受 scope 白名单、默认条数、2 倍硬上限和 token 预算约束。
- **防护性压缩**：`CompactConversation` 只按 `summary_upto` 截断原始消息，不删除 `memory_items`；请求超过已摘要水位时返回 `Protected=true`。
- **失败隔离与优雅停止**：摘要线程使用插件生命周期 context 和 WaitGroup；`Stop` 先取消再等待，内核在关闭 Store 前调用，避免逃逸 goroutine 写入已关闭数据库。
- **配置优先级**：未初始化的零值 `Config{}` 回退默认；`DefaultConfig()` 后经 YAML/JSON 解码保留显式布尔值（尤其是 `save_all:false`）和部分 profile 覆盖。

### 验证结果

已执行并通过（沙箱内）：

```text
gofmt -l internal/plugins/memory/tiered internal/store/memory_item_repo.go -> 无输出
git diff --check                                                          -> 通过
GOCACHE=/tmp/icarosu-gocache go test ./internal/plugins/memory/tiered -count=1 -v -> 通过
GOCACHE=/tmp/icarosu-gocache go test ./internal/store ./bundles/standard ./internal/kernel ./internal/config -count=1 -> 通过
GOCACHE=/tmp/icarosu-gocache go test -race ./internal/plugins/memory/tiered ./internal/store -count=1 -> 通过
GOCACHE=/tmp/icarosu-gocache go vet ./... && GOCACHE=/tmp/icarosu-gocache go build ./... -> 通过
```

定向用例覆盖：scope 隔离、显式召回、100 条消息摘要水位、双 token 窗口、摘要失败重试、重启重建、召回成功下游反馈、热工具/热记忆 TTL 与话题切换、LongTerm 不自动注入、导出/受保护压缩、召回预算、配置解码、fake clock、Stop 幂等与并发归档。

`internal/runtime` 的 httptest 套件在当前沙箱仍会因禁止回环监听而失败，属于环境限制；该包将在允许回环的发布验证或 Phase 5 全量 race 中重跑确认。

### 代码审查发现

- 已修复：`TestHundredMessagesSummarizedWithoutDuplicateOrLoss` 对 watermark 的期望与“pending 不进入上下文”不一致，已改为断言 `summary_upto=90`、持久化水位一致且 recent 不与摘要重叠。
- 已修复：热记忆测试复用了相同 `(scope, content)`，被 Store 去重导致新条目未插入；改用唯一内容并保留去重语义。
- 已修复：`RecordMemoryFeedback` 内部使用 `time.Now()`，与插件可注入 FakeClock 的 TTL/recency 不一致；新增 `RecordMemoryFeedbackAt` 并由插件优先使用。
- 已修复：后台摘要 goroutine 原先使用 `context.Background()` 且无停止等待；现在使用插件 context，`Stop` 取消并等待，并补了阻塞摘要停止测试。
- 已修复：配置模板仍含旧字段/自动召回字段；已替换为 nested profiles/longterm/hot，并增加运行时解码测试。

### 已知风险与后续

- 话题检测仍是无需额外模型成本的 bigram 启发式；短消息或跨度较大的同义话题可能误判，Phase 5 继续保留测试覆盖而不引入 embedding。
- SQLite 在并发写入下依赖 busy timeout；Phase 5 将把长会话、并发写入和全量 race 作为发布门槛。
- 摘要成本/时延由异步非阻塞缓解，但 LLM 故障会保留 pending 直至重试；需在发布文档中明确其可观测指标和运维含义。
- `memory_recall` 的工具结果反馈目前依赖 Trace 顺序；若未来出现并行工具执行，需按 call 依赖关系重新审查。

### 阶段结论

**Phase 1 完成。** `memory.tiered` 的分层工作区、原始归档、摘要水位、显式长期召回与使用反馈、热项、TTL、重启重建、配置收口及生命周期保护已通过定向和 race 验证；可以进入 Phase 2。Phase 2–5 尚未完成，本记录不构成最终交付汇报。

## Phase 2：reflection.learning

### 改动范围

- `internal/store/learning_item_repo.go`、`learning_item_repo_test.go`：补全 `candidate`/`active`/`pinned`/`archived` 状态枚举校验、稳定列表排序 `confidence DESC, created_at DESC, id ASC`、去重 upsert 状态规则，以及成功/失败 confidence 强化、晋升、自动归档和 pinned/archived 保护。
- `internal/plugins/reflection/learning/plugin.go`：实现采样窗口与 inflight 保护、结构化抽取、敏感/污染拦截、candidate 技能的真实工具链 `ToolHints` 验证晋升、成功/失败反馈、`LearningProvider`、按 trigger 的上下文注入、`learning_teach` / `learning_review`、配置规范化、后台任务生命周期与 `Report`。
- 新增/更新测试：`plugin_observe_test.go`、`plugin_tools_context_test.go`、`plugin_lifecycle_test.go`、`test_helpers_test.go` 与 store repo 测试；标准包测试确认有统一学习 Store 时不再注册 `stylelearn` / `jargonlearn`。
- 文档：`internal/plugins/reflection/learning/MANUAL.md`、`README.md`、`docs/BRAIN.md`、`docs/PLAN-LEARNING-EMOTION.md` 更新为 Phase 2 实际契约。

### 关键决策

- **候选不进入上下文，仍可被真实工具链验证**：candidate 技能只有在本回合 Trace 的工具命中其 `ToolHints` 时才记录验证；相关工具成功且回合无错误才计成功，避免仅凭 trigger/回复文本误晋升。
- **反馈与技能抽取分步**：`AfterTurn` 无论是否有成功链都先写 learning 反馈；只有至少两个不同工具全部成功的链才异步抽取 skill，ToolHints 与成功链求交集，非法或空交集回退完整成功链。
- **过滤先于截断**：`LearningProvider` 动态扩大查询窗口，过滤敏感/污染与重复项、稳定排序后再截断，避免脏数据占据 `max_context_items`。
- **状态保护**：upsert 不覆盖 pinned/archived，显式 active 教学可将 candidate 晋升；归档不会因自动反馈或重复 upsert 复活，但允许管理员审核改回。
- **生命周期安全**：所有 `WaitGroup.Add` 都在锁内受 `closed` 保护；`Stop` 只启动一个等待者，取消在途 LLM，重复调用安全且不累积等待 goroutine。
- **标准包单写**：`deps.Learn != nil` 时仅注册 `reflection.learning`；无统一 Store 时保留旧 stylelearn/jargonlearn 作为兼容回退，不双写。

### 验证结果

已执行并通过：

```text
gofmt -l . -> 无输出
git diff --check -> 通过
GOCACHE=/tmp/icarosu-gocache go vet ./... -> 通过
GOCACHE=/tmp/icarosu-gocache go build ./... -> 通过
GOCACHE=/tmp/icarosu-gocache go test ./internal/plugins/reflection/learning ./internal/store ./bundles/standard ./internal/kernel ./internal/config -count=1 -> 通过
GOCACHE=/tmp/icarosu-gocache go test -race ./internal/plugins/reflection/learning ./internal/store -count=1 -> 通过
```

定向覆盖：采样率与 inflight、分类归一化与去重、敏感/污染阻断、confidence 与成功/失败反馈、两次失败归档、pinned/archived 保护、candidate 技能两次成功链晋升、工具链不完整不抽取、ToolHints 交集/回退、稳定排序与截断、`learning_teach`/`learning_review` scope 限制、Stop 取消/幂等、Report 与配置规范化。

### 代码审查发现

- 已修复：`loadVisibleItems` 原先先按 limit 取库再过滤，脏数据或失败策略条目可能挤掉正常条目；现在过滤/去重/排序后再截断并动态扩窗。
- 已修复：candidate 技能不进入回合快照，原先 `AfterTurn` 只查快照导致永远无法累计验证；现在仅在存在工具 Trace 时补查本会话 candidate skill。
- 已修复：`SaveLearningItem` 原 upsert 不允许 candidate→active 显式教学；现在仅允许该单向晋升，并保持 pinned/archived 不被覆盖。
- 已修复：列表排序缺少 id 兜底，同置信度/同时间结果不稳定；repo 已增加 `id ASC`。
- 已修复：重复 `Stop` 或超时后可能累积多个等待 goroutine；已改为单次等待者和 `closed` 门槛保护。
- 已修复：测试曾使用同 scope 的高分同类型条目误测跨 scope 隔离；已改为真正跨 scope 数据并保留稳定顺序断言。

### 已知风险与后续

- 学习反馈与 trigger 匹配仍是可解释的文本/工具启发式，而非语义判定；长会话中可能漏记或误记反馈，Phase 5 继续用回归测试约束，不引入额外模型成本。
- candidate 反馈在存在工具 Trace 时查询本会话候选集（上限 100000）；正常情况下数据量小，超大单 scope 的查询成本需在发布压测中观察。
- LLM 抽取为非阻塞后台任务，失败不阻塞回复但也不保证逐条学习；采样率和 tracker 指标用于观测。
- 本阶段未运行 `internal/runtime` httptest（沙箱禁止回环监听），将在 Phase 5 发布验证中在允许回环权限下重跑。

### 阶段结论

**Phase 2 完成。** 统一学习条目存储、采样抽取与安全防护、状态机与反馈强化、candidate 技能验证晋升、Provider/上下文注入、管理员审核和标准包单写均已通过定向、race、vet、build 验证；可以进入 Phase 3。Phase 3–5 尚未完成，本记录不构成最终交付汇报。

## Phase 3：drive.emotion + ToolSelector

### 改动范围

- `internal/plugins/drive/emotion/plugin.go`、`plugin_phase3_test.go`：每会话 PAD 状态、Store 懒加载/持久化、指数衰减、gain/`debug_volatile`/`max_delta`、输入边界与有限数保护；`Observer` 快轨/慢轨、`BeforeTurn`/`AfterTurn`、`EmotionProvider`、高优先级风格块、`Trace.EmotionAfter`；统一 `SelectTools` 与 `ToolSelectionReasons`；`emotion_set` AdminOnly；Stop 取消/幂等与晚到回调门控。
- `internal/sdk/tool.go`、`internal/sdk/trace.go`、`internal/kernel/turn.go`：新增 `ToolSelectionReasoner` 与 `Trace.ToolSelection.RankingReasons`，在 selector 成功后收集排序原因并保持 timeout/panic 保护；原有 critical/cap/fail-open/权限语义不变。
- `internal/plugins/memory/tiered/plugin.go`、`plugin_test.go`：召回反馈保持固定 strength 增量，salience 根据回合/Trace 情绪强度与 arousal 调节并封顶；新增 `finiteClamp` 防止 NaN/Inf 被放大为极值。
- `bundles/standard/bundle.go`、`bundle_test.go`：始终注册且仅注册一次 `drive.emotion`，透传 `EmotionStore` 与 Clock；有 Store 时不再注册旧情绪/学习双写插件，并覆盖懒加载、Admin 工具写入、时间衰减与依赖装配。
- `internal/runtime/runtime.go`：透传 Clock、EmotionStore 与统一依赖。
- 文档：`internal/plugins/drive/emotion/MANUAL.md`、`configs/core.example.yaml`、`configs/core.yaml`、`README.md`、`docs/BRAIN.md`、`docs/PLAN-LEARNING-EMOTION.md` 更新为 Phase 3 实际契约。
- 测试：`internal/plugins/drive/emotion/plugin_phase3_test.go`、`internal/plugins/memory/tiered/plugin_test.go`、`bundles/standard/bundle_test.go`、`internal/kernel/tool_selection_boundary_test.go` 与既有 kernel/store/runtime 回归。

### 关键决策

- **状态边界**：PAD 持久化为每会话只读快照；Provider/读取先提交衰减，更新用 `max_delta` 与固定范围约束。`debug_volatile` 只决定缺省数值，显式生产参数优先；NaN/Inf 按中性 clamp，不污染状态或排序。
- **回合一致性**：`BeforeTurn` 提交衰减，`EmotionProvider` 返回同一快照；`AfterTurn` 依据真实工具 Trace 与回合错误更新，并将最终状态写入 `Trace.EmotionAfter`。
- **表达与治理隔离**：情绪只生成 Priority 90 风格块、工具排序权重与 memory salience；不触碰 `safety`、`filter`、`governance` 或工具权限。critical 工具由内核在所有路径上兜底保留。
- **排序可解释**：selector 不删除普通工具，只输出排序；内核统一执行 cap。`RankingReasons` 与执行语义 `Reasons` 分离，避免把排序标签误当成工具被保留/丢弃的审计原因。
- **失败与生命周期**：慢轨只在 `beginJob` 成功时启动，`closed` 门阻止 Stop 后晚到回调继续访问 LLM/Store/Emitter；Store 故障 fail-open 且同一进程不反复重试加载失败。
- **记忆反馈**：召回不直接等于成功；只有显式召回加成功下游工具才计入正反馈；salience 受情绪调制但不放大 strength，避免情绪把“使用次数”虚增。

### 验证结果

已执行并通过：

```text
gofmt -l . -> 无输出
git diff --check -> 通过
GOCACHE=/tmp/icarosu-gocache go vet ./... -> 通过
GOCACHE=/tmp/icarosu-gocache go build ./... -> 通过
GOCACHE=/tmp/icarosu-gocache go test ./internal/plugins/drive/emotion ./internal/plugins/memory/tiered ./internal/kernel ./bundles/standard ./internal/store ./internal/config -count=1 -> 通过
GOCACHE=/tmp/icarosu-gocache go test -race ./internal/plugins/drive/emotion ./internal/kernel ./internal/plugins/memory/tiered ./internal/store -count=1 -> 通过
```

定向覆盖：PAD 衰减/增益/最大变化与 `debug_volatile` 默认档；高低情绪的 PAD 更新与风格块差异；EmotionProvider/BeforeTurn/AfterTurn/EmotionAfter；工具成功/失败与连续失败；Stop 后晚到 Runner 回调不触发 LLM/Store/Emitter；NaN/Inf 输入不放大状态且中性排序；统一 selector 的情绪 tag、学习 ToolHints、热工具、critical 保留、cap 与 fail-open；memory salience 高低情绪与 `EmotionAfter` 优先、非法浮点中性；standard bundle 单注册、依赖透传、懒加载、Admin 写入与 Clock 衰减。

### 代码审查发现

- 已修复：`clamp(NaN, -1, 1)` 原先会落到下限 `-1`，导致非法情绪值被放大为强烈负面；现 `clamp` 将 NaN 映射为中性（跨零区间返回 0），并补充状态与工具排序测试。
- 已修复：Slow track 回调可能在 Stop 之后才被 Runner 调度，原实现缺少入口门控；现 `beginJob` 在 `p.mu` 下检查 `closed` 并登记 `wg`，测试证明不会调用 LLM/Store/Emitter。
- 已修复：memory feedback 的 NaN 情绪经 `math.Abs(clamp(...))` 被放大为最大增益；现新增 `finiteClamp`，非法浮点按 0 处理。
- 已核查：同时间戳重复衰减不会重复缩放；`emotion_set` 只允许管理员到达；`AfterTurn` 写入 Trace 不覆盖回合结果；critical/cap/fail-open 仍由内核兜底。
- 已知性能风险：情绪状态持久化在 `p.mu -> slot.mu` 下串行 I/O，跨会话高并发时可能短暂阻塞；当前单进程规模可接受，后续若要独立会话并行可引入 per-slot 锁与有序写入队列。
- 已知行为：Store 加载失败后标记 `loaded=true` 并以内存态继续，不在同一进程反复重试；这是明确的 fail-open 取舍，重启后才重新尝试。
- 已知优化点：selector 与 reasoner 在 kernel 中各调用一次，当前工具集很小且无副作用，暂不缓存。

### 阶段结论

**Phase 3 完成。** 持久化 PAD、情绪 Provider/回合/Trace、风格与记忆显著度联动、统一工具选择与 ADMIN 调试工具均已通过定向、race、vet、build 与代码 review 验证；可以进入 Phase 4。**Phase 4–5 尚未完成，本记录不构成最终交付汇报。**


## Phase 4：Admin / WebUI 调试面与安全边界

### 改动范围

- `internal/plugins/interface/webui/plugin.go`、`index.html`、`plugin_test.go`、`index_test.go`、`same_origin_internal_test.go`：新增 `/api/emotion`、`/api/memory/working`、`/api/learning`，页面新增认知调试区与结构化 Trace 卡片；统一只读方法限制、JSON 编码/错误边界、安全响应头、token/loopback/same-origin 校验，并审查动态 HTML 渲染。
- `internal/plugins/interface/admin/plugin.go`、`plugin_test.go`：新增只读 `admin_emotion`、`admin_working_set`、`admin_learning`、`admin_memory_recall`，总工具数为 11；写入与审核继续由 `emotion_set`、`learning_teach`、`learning_review` 承担。
- `internal/store/learning_item_repo.go`、`memory_item_repo.go` 与 `internal/runtime/admin.go`、`admin_cognitive_test.go`、`admin_internal_test.go`：补齐管理只读查询的跨 scope 列表/检索能力、limit/status 边界和 runtime `CognitiveView` / `MemoryRecallView` 装配。
- 文档：`README.md`、`docs/BRAIN.md`、`docs/PLAN-LEARNING-EMOTION.md`、`internal/plugins/interface/webui/MANUAL.md`、`internal/plugins/interface/admin/MANUAL.md`。

### 关键决策

- WebUI 认知面只读：情绪、工作区、学习审核列表均限制为 GET/HEAD；管理写入不通过 WebUI 新增路由扩张，继续由 AdminOnly 工具承担。
- `CognitiveView` 与 `MemoryRecallView` 保持可选、与 `AdminView` 分离：管理查询可为空 scope 跨会话排查，但回合内 `memory_recall` 仍严格限制当前会话/`global`，避免调试接口改变运行时权限语义。
- Trace 展示按结构化字段逐步渲染，动态字段统一 `textContent` / `esc()`；日志级别 class 使用白名单，overview adapter 字段同样转为转义渲染。
- 错误展示统一泛化：服务端记录详细错误，HTTP 响应只返回稳定错误文案；`writeJSON` 先编码到缓冲区，编码失败也返回合法 JSON，不会写出半截响应。
- `sameOrigin` 以请求 `Host` 与 `Origin` 的规范化 scheme/host/port 比较为边界；不把浏览器未发送 Origin 的非浏览器客户端误判为跨源。

### 验证结果

已执行并通过：

```text
gofmt -l . -> 无输出
git diff --check -> 通过
GOCACHE=/tmp/icarosu-gocache go vet ./... -> 通过
GOCACHE=/tmp/icarosu-gocache go build ./... -> 通过
GOCACHE=/tmp/icarosu-gocache go test ./internal/runtime -count=1 -> 通过
GOCACHE=/tmp/icarosu-gocache go test ./internal/plugins/interface/webui ./internal/plugins/interface/admin ./internal/runtime ./internal/store ./internal/plugins/memory/tiered ./internal/plugins/drive/emotion ./internal/plugins/reflection/learning ./internal/kernel -count=1 -> 通过（允许回环端口权限）
```

定向覆盖：三个 WebUI 认知端点、缺参/非法 status/limit 与视图不可用错误、只读 405 + Allow、token 401/403、非回环无 token 拒绝、same-origin 写入边界、安全响应头、JSON 编码失败、页面 `esc()` / `textContent` / class 白名单、Admin 11 工具与只读认知查询、空 scope 跨 scope 查询、limit 边界、runtime cognitive view 持久化读取。

### 代码审查发现

- 已修复：overview adapter 字段在页面拼接时未转义，存在 DOM XSS 路径；现在所有动态字段经过 `esc()`，结构化 Trace 与认知 JSON 结果使用 `textContent`。
- 已修复：动态日志级别直接进入 class 拼接，已改为白名单映射。
- 已修复：错误响应混入内部错误文本，已统一泛化 JSON 并把详细错误写入服务端日志。
- 已修复：`writeJSON` 编码失败可能先写 200 或半截 body，现先写入 `bytes.Buffer`，失败返回合法 JSON 500。
- 已修复：Trace 原先只展示原始 JSON，现渲染关键认知与工具选择字段，原始 JSON 仍作为可展开排障入口。
- 已核查：管理认知工具均为只读；`emotion_set` / `learning_teach` / `learning_review` 未在 Admin 插件重复定义；`/api/emotion` 查询未知 conversation 可能产生中性初态或懒加载，但不扩大权限边界，仍受 token、loopback 与 same-origin 保护。

### 已知风险

- CSP 仍允许 `'unsafe-inline'` script/style 以兼容单文件管理页；已通过转义、`textContent`、class 白名单缓解，后续如需严格 CSP 应拆分静态资源并移除内联脚本。
- HEAD 请求仍进入同一 handler 生成 body，由 `net/http` 负责不发送 body；这会带来与 GET 相同的读取开销。
- `sameOrigin` 依赖请求 `Host`；在反向代理后部署时应保证代理传递的 Host 与浏览器 `Origin` 一致，否则写操作会被拒绝或需要额外代理安全配置。
- 情绪状态持久化仍存在 `p.mu -> slot.mu` 下跨会话串行 I/O 的已知性能风险，Phase 5 不改变该语义，高并发场景需继续观察。

### 阶段结论

**Phase 4 完成。** 认知调试 API、结构化 Trace、Admin 只读查询、安全边界与文档已通过定向测试、vet、build 和代码 review 验证；可以进入 Phase 5。Phase 5 尚未完成，本记录不构成最终交付汇报。

## Phase 5：发布收口与最终验收

### 收口范围

- Phase 5 未新增业务功能逻辑；本轮以全量回归、最终代码审查、配置核对与文档同步为主，审查覆盖 Phase 0–4 合并后的最终工作树。
- 配置：`configs/core.example.yaml` 已同步最终契约（`context.max_tokens`、attention 冷却、replylog 默认项、移除 `interface.webui.enabled`）；本地 ignored `configs/core.yaml` 仅清理了已废弃且会被忽略的 `interface.webui.enabled` 字段，未改动任何 Provider/访问令牌，清理后 `config validate` 通过。
- 文档：`README.md`、`docs/BRAIN.md`、`docs/PLAN-LEARNING-EMOTION.md`、`internal/plugins/interface/webui/MANUAL.md`、`internal/plugins/interface/admin/MANUAL.md` 已与 Phase 0–4 的实际契约、schema v7、认知 API/Admin 工具和安全边界同步；计划书状态与 Phase 5 清单已更新为全部完成。
- 外部 smoke：使用现有 ignored `providers.yaml` 完成真实 LLM 请求；OneBot 无真实可达端点/凭据，按计划明确记录为未执行，未伪造通过。全过程未输出或写入任何 `api_key`、`access_token` 或 WebUI token。

### 验证结果

最终静态与配置检查全部通过：

```text
gofmt -l .                                                    -> 无输出
git diff --check                                              -> 通过
GOCACHE=/tmp/icarosu-gocache go vet ./...                     -> 通过
GOCACHE=/tmp/icarosu-gocache go build ./...                   -> 通过
GOCACHE=/tmp/icarosu-gocache go run ./cmd/icarosu config validate --config configs/core.yaml
                                                              -> config valid
```

全量 race 测试在允许回环监听的权限下真实执行并通过（包含 `internal/runtime` 的 `httptest` 用例）：

```text
/usr/bin/bash -c "GOCACHE=/tmp/icarosu-gocache go test -race -count=1 ./..."
-> 全部测试包 ok；仅无测试文件的包显示 [no test files]
```

长会话、摘要失败恢复、并发、重启持久化及迁移回归另以 `-race -count=3` 重复通过：

```text
GOCACHE=/tmp/icarosu-gocache go test -race -count=3 \
  -run 'TestHundredMessagesSummarizedWithoutDuplicateOrLoss|TestSummaryFailureRetainsPendingAndRetries|TestRestartRebuildsSummaryAndRecentFromStore|TestConcurrentObserveArchivesEachEventOnce' \
  ./internal/plugins/memory/tiered

GOCACHE=/tmp/icarosu-gocache go test -race -count=3 \
  -run 'TestEmotionStatePersistsLazilyAndRestoresAcrossRestart|TestEmotionConcurrentUpdatesAndPersistenceAreRaceSafe|TestEmotionStopSafeWhenRunnerDispatchesLate' \
  ./internal/plugins/drive/emotion

GOCACHE=/tmp/icarosu-gocache go test -race -count=3 \
  -run 'TestMigrationV5ToV7PreservesDataAndEnforcesDeduplication|TestMigrationV6ToV7CleansDuplicateLearning|TestMigrationHandlesPartialV5Database|TestLearningItemFeedbackPersistsAcrossReopen|TestLearningItemConcurrentIDsAndDedup' \
  ./internal/store
```

### 外部 smoke 结论

- **LLM：通过。** 使用临时核心配置（真实 `providers.yaml`、临时 SQLite DSN，避免污染本地会话库）执行最小 `ask` 请求，实际请求了配置中的 OpenAI 兼容端点并返回 `OK`；日志显示主 LLM 请求成功（`prompt_tokens=1690`、`completion_tokens=2`、`total_tokens=1692`）。进程在拿到主回复后立即关闭，后台 `emotion_appraisal` 随运行上下文正常取消并记录 `context canceled`，不阻塞主回复。
- **OneBot：未执行（环境无真实端点/凭据）。** 配置的 `ws_url` 为 `ws://127.0.0.1:6700`，`access_token` 为空；受权限保护的本机探测确认该端口不可达且没有监听者，因此不存在可连接的真实 OneBot 服务。按计划记录为“未执行”，不以 mock/单元测试冒充外部 smoke。

### 代码审查发现

- **未发现阻塞性缺陷。** 最终集成树的关键边界复核结论如下：
  - 工具选择始终由内核保留 `critical` 工具、执行全局 cap、保持稳定顺序，selector 超时/panic 时 fail-open；情绪只能影响非 critical 候选排序，不能改变 safety/filter/governance 权限。
  - `memory.tiered` 的摘要水位只在实际摘要成功并持久化后推进；失败保留 pending 并可重试；长期记忆默认不进入上下文，召回计数只在下游成功反馈时转化为使用强化。
  - `reflection.learning` 在统一 Store 路径下单写，旧 `stylelearn`/`jargonlearn` 仅作为无 Store 回退；candidate 技能需要完整工具链验证后才能晋升。
  - `drive.emotion` 的 PAD 持久化、衰减与并发更新有 race 覆盖，Stop 对晚到 Runner 回调有门控；召回 salience 对有限数输入做了边界保护。
  - WebUI 只读认知 API 的 GET/HEAD、token、loopback、same-origin、安全响应头、动态内容转义与泛化错误响应均通过定向测试；Admin 写入与只读调试职责分离。
  - 配置模板与本地 ignored 配置均通过严格校验，文档中的 schema、字段与工具数量同实现一致。
- **收口修正：** 本地 ignored `configs/core.yaml` 中旧 `interface.webui.enabled` 字段已移除，避免与当前“由 `serve` 强制启用 WebUI”的契约产生误导；清理后配置仍可加载并已重新验证。

### 已知风险与残余

- 话题检测与学习反馈仍采用可解释的文本/工具启发式，长会话中可能漏判或误判；本阶段用回归测试约束，不引入额外 embedding/模型成本。
- WebUI CSP 为兼容单文件管理页仍允许 `'unsafe-inline'`；已通过转义、`textContent` 与 class 白名单缓解，若要严格 CSP 需拆分静态资源。
- `sameOrigin` 依赖请求 `Host` 与浏览器 `Origin` 一致，反向代理部署需显式保持该边界。
- HEAD 请求仍进入与 GET 相同的 handler 生成响应体，读取成本相同；`net/http` 负责不发送响应体。
- 情绪状态持久化存在 `p.mu -> slot.mu` 下的跨会话串行 I/O 开销，高并发场景需继续观察。
- candidate 技能反馈在存在工具 Trace 时按会话查询候选集（上限 100000），超大 scope 的查询成本需在真实压测中观察。
- 学习抽取与情绪评估属于非阻塞后台任务；进程立即退出时在途任务会被取消，这是既定的优雅停止语义。
- OneBot 外部 smoke 因当前环境既无监听端点也无真实 token 而未执行；接入真实 QQ/OneBot v11 后仍需补一次联调验收。

### 阶段结论

**Phase 5 完成。Phase 0–5 全部完成并通过最终验收。** 全量 race、定向重复 race、格式/静态检查、构建、配置校验、文档/配置收口与真实 LLM smoke 均已完成；OneBot 外部 smoke 因无真实端点/凭据据实记录为未执行。遵循计划中的推进规则，本记录形成后可以进入最终交付汇报。
