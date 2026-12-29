# 学习能力、情绪与分层记忆计划书

- 状态：已完成——**Phase 0–5 全部完成并通过最终验收**
- 适用范围：`cmd/icarosu` 微内核 runtime（Kernel + SDK + 标准插件包）
- 当前落地契约见 [BRAIN.md](BRAIN.md)，逐阶段审查记录见 [REVIEW-LEARNING-EMOTION.md](REVIEW-LEARNING-EMOTION.md)
- 目标：让“学习、情绪、短期/长期记忆”成为第一方插件能力，并保持微内核/插件架构一致

## 1. 目标

1. **学习分类**
   - 技能：触发条件 + 步骤 + 关联工具 + 成功/失败统计
   - 表达方式：口癖、语气、梗、常用回复
   - 黑话：群内术语/缩写/内部梗
   - 偏好/事实/关系：人物喜好、事件、关系
2. **短期记忆 = 当前会话工作区**
   - 最近原文窗口
   - 场景/话题/参与者
   - 热工具（近期成功使用的功能）
   - 热记忆（高频/近期/高相关/高情绪显著）
   - 激活技能与表达方式
   - 当前情绪
3. **长期记忆 = 默认保存全部、默认不注入**
   - 消息、事件、总结、学习条目全部落库
   - 只在显式 `memory_recall`、未知词/话题切换/追问/高情绪显著事件时召回
   - 使用后强化，达到阈值晋升到短期工作区
4. **情绪影响风格与功能**
   - 回复风格
   - 工具选择/排序
   - 决策主动性
   - 记忆显著度
   - 不影响 safety / filter / 权限
5. **先做可调试的大波动情绪**
   - `debug_volatile` 高增益、快衰减、宽范围
   - admin `emotion_set` + WebUI 调试入口
   - Trace 记录情绪变化与工具选择原因

## 2. 非目标

- 不恢复已删除的旧 runtime 或历史 `cmd/bot` 流水线
- 不做第三方进程外插件、WASM、MCP
- 第一阶段不引入 embedding/向量库
- 不让情绪改变治理策略、权限或安全边界
- 不把“聊天窗口显示的全部消息”直接塞进模型上下文

## 3. 改造起点与当前进度

改造前的标准包存在以下问题：

- `memory.recent`：只保存最近 20 条，无摘要、无长期归档
- `reflection.summarizer`：独立维护 50 条阈值和 summary，与 recent 是两套窗口
- `stylelearn` / `jargonlearn`：各自内存 map，无统一学习模型、无使用次数/成功率
- `Turn` 没有情绪/工作区/学习字段
- `TurnEngine.generate` 总是把所有工具交给 LLM，没有情绪/技能驱动的工具选择

因此直接叠加会导致窗口重复、摘要重复、学习双写、工具不可控。

Phase 0–5 已落地基础契约、持久化、分层记忆、统一学习闭环、情绪/工具选择联动、Admin/WebUI 调试面与发布收口：

- `sdk.Turn` 已增加 `Working`、`Emotion`、`Learning` 快照；对应的三类 Provider 在注册阶段按单例检查。
- Kernel 已按 `BeforeTurn → 三类快照 → ContextProviders → Policies → Decider → ToolSelector/LLM → OutputPolicy → Renderer → AfterTurn` 执行，并在 Trace 中记录认知快照、token 估算和工具选择。
- `toolRegistry` 选择阶段统一保留 `critical` 工具、应用全局 cap、保持稳定顺序，并把 selector 漏掉的 critical 工具补回；selector 失败时 fail-open。
- Store 已升级到 schema v7，具备 `memory_items`、`learning_items`、`conversation_messages`、`conversation_states`、`tool_usage`、`emotion_states` 及对应 repo。
- `memory.tiered` 已完成 Phase 1：原始消息、滚动摘要、重启重建、显式 LongTerm 召回与反馈、热工具/热记忆、TTL、话题过滤、导出/受保护压缩和优雅 Stop 均已落地。
- `reflection.learning` 已完成 Phase 2：统一 `learning_items` 生命周期、采样抽取与敏感/污染防护、成功/失败强化与自动归档、candidate 技能的 ToolHints 工具链验证晋升、`LearningProvider` / `ContextProvider` 注入，以及标准包在有学习 Store 时去除 `stylelearn`/`jargonlearn` 双写。
- `drive.emotion` 已完成 Phase 3：每会话 PAD 状态懒加载并持久化到 `emotion_states`，支持衰减、增益、`debug_volatile`/稳定档与 `max_delta`；实现 `EmotionProvider`、`BeforeTurn`/`AfterTurn`、Trace `EmotionBefore`/`EmotionAfter`、高优先级情绪风格块，以及由情绪 tags/亲和度、学习 `ToolHints`、热工具共同驱动的统一 `ToolSelector`/`ToolSelectionReasons`。召回反馈另以情绪强度调节 memory salience。
- `interface.webui` / `interface.admin` 已完成 Phase 4：提供认知只读 API 与结构化 Trace 调试视图，Admin 只读工具覆盖情绪、工作区、学习审核列表和按 scope 的长期记忆召回；写入与审核操作仍由 `emotion_set`、`learning_teach`、`learning_review` 承担，WebUI 只读端点统一限制为 GET/HEAD 并保留 token、loopback、same-origin 与安全响应头边界。
- Phase 5 已完成发布收口：全量 `go test -race ./...` 在允许回环监听权限下真实通过；长会话、摘要失败、重启持久化、并发与迁移回归定向重复通过；`gofmt` / `git diff --check` / `go vet` / `go build` 全绿；README、BRAIN、MANUAL、计划与配置模板同步；真实 LLM smoke 返回 `OK`，OneBot 因无可达真实端点/凭据明确记录为未执行。

## 4. 总体设计

### 4.1 三层结构

1. **展示层（聊天窗口）**
   - 展示/分页/搜索全部消息
   - 不决定模型上下文
   - 可选把 viewport/选中消息作为 `page_hint` 提示，不作为记忆真相

2. **短期工作区 WorkingSet**
   - 进入 LLM 的上下文
   - 最近原文窗口 + 滚动摘要 + 场景 + 热工具 + 热记忆 + 技能/表达 + 情绪
   - 有 token 预算

3. **长期记忆 LongTerm**
   - SQLite 全量归档
   - 默认不注入
   - 按需召回

> 这里的“页面上下文”指当前会话页面（最近消息/话题/参与者），不是 WebUI 的 DOM。若 WebUI 有 viewport/选中消息，只作为 <code>page_hint</code> 提示，不作为记忆真相。

### 4.2 插件归属

推荐：

| 插件 | 类型 | 职责 |
|---|---|---|
| `memory.tiered` | memory | WorkingSet、最近窗口、滚动摘要、LongTerm 归档/召回、`memory_recall` 工具、工具使用统计 |
| `reflection.learning` | reflection | `learning_items`、表达/黑话/技能抽取、验证、强化、技能上下文 |
| `drive.emotion` | drive | 情绪状态、Observer、EmotionProvider、ContextProvider、ToolSelector |

旧的 `memory.recent`、`reflection.summarizer`、`stylelearn`、`jargonlearn`：

- 旧插件仍可独立注册或用于无 Store 回退
- 标准包在统一插件可用时不得同时启用造成窗口/摘要/学习双写（Phase 1–2 收口）
- 历史数据迁移到新表后逐步退役

### 4.3 聊天模式边界

“聊天模式”只负责：

- 选择 `WorkingSetProfile`
- 提供场景/模式提示
- 决定人格/表达规则

不负责：

- 自己保存窗口
- 自己摘要
- 自己维护长期库
- 自己维护学习/情绪状态

模式可以通过 `Conversation.Metadata["chat_mode"]` 或 `Event.Meta["chat_mode"]` 传给 `memory.tiered`，由后者选择 profile。

## 5. 窗口溢出算法

### 5.1 双水位

不要仅按“超过 N 条”压缩。使用：

- 最近原文窗口：`recent_max` + `recent_tokens`
- 未摘要缓冲：`pending`
- 压缩水位：`compress_after_count` / `compress_after_tokens`
- 摘要上限：`summary_tokens`
- 摘要水位：`summary_upto`

### 5.2 流程

```text
收到消息：
  append 到 recent
  异步写 LongTerm（消息/事件）
  若 recent 超过 recent_max/recent_tokens：
    把最旧消息移入 pending
  若 pending 超过压缩水位且无 inflight：
    异步 LLM 总结 pending
    成功后：
      summary = 滚动摘要
      summary_upto = 最后一条 pending 的 seq
      清空已总结 pending
    失败：
      pending 保留，下一轮重试
      LongTerm 已有原文，不丢数据
```

### 5.3 每轮模型上下文

按优先级和 token 预算组装：

1. persona
2. 情绪风格块（高优先级）
3. 最近原文窗口
4. 场景/话题/参与者
5. 滚动摘要
6. 热记忆
7. 热工具/技能提示
8. 按需召回的 LongTerm

约束：

- 当前用户消息和回复目标永不被裁掉
- 摘要只替代“更早的原文”，不替代最近窗口
- 展示窗口仍然显示全部
- 摘要失败不影响回复
- 同一段消息只摘要一次（summary_upto 水位）
- 摘要 token 上限固定，避免摘要越滚越大

### 5.4 重建

- 启动时从 LongTerm 读取最近消息重建 recent
- 读取已持久化的 summary/summary_upto
- pending 不持久化；重启后按 recent + summary 重建
- WorkingSet 可随时重建，不要求强一致

## 6. 数据模型

### 6.1 WorkingSet

```go
type WorkingSet struct {
    ConversationID ConversationID
    Recent         []MessageSummary
    Summary        string
    SummaryUpTo    uint64
    Scene          string
    HotTools       []ToolHotness
    HotMemories    []MemoryItem
    Emotion        EmotionState
    UpdatedAt      time.Time
}
```

### 6.2 LongTerm

```go
type MemoryItem struct {
    ID          string
    Scope       string
    Kind        MemoryKind
    Content     string
    Tags        []string
    Source      string
    Confidence  float64
    Strength    float64
    UseCount    int
    SuccessCount int
    FailureCount int
    EmotionalSalience float64
    LastUsedAt  time.Time
    CreatedAt   time.Time
}
```

`MemoryKind`：fact / preference / relationship / event / summary / skill / expression / jargon。

### 6.3 Learning

```go
type LearningItem struct {
    ID           string
    Scope        string
    Kind         LearningKind
    Title        string
    Content      string
    Trigger      string
    ToolHints    []string
    Tags         []string
    Confidence   float64
    Status       string // candidate / active / pinned / archived
    UseCount     int
    SuccessCount int
    FailureCount int
    LastUsedAt   time.Time
    CreatedAt    time.Time
}
```

### 6.4 Emotion

```go
type EmotionState struct {
    Valence   float64 // -1..1
    Arousal   float64 // 0..1
    Dominance float64 // -1..1
    Intensity float64 // 0..1
    Label     string
    UpdatedAt time.Time
}
```

### 6.5 Tool usage

```go
type ToolHotness struct {
    Tool         string
    UseCount     int
    SuccessCount int
    FailureCount int
    LastUsedAt   time.Time
    Weight       float64
}
```

## 7. 冷热与强化

热分数：

```text
hotScore =
  0.40 * normalizedUse
+ 0.25 * recencyDecay
+ 0.20 * relevance
+ 0.15 * emotionalSalience
```

规则：

- 长期条目默认保存，全部可查
- 被召回并实际使用：`UseCount++`、`LastUsedAt` 更新、`Strength` 上升
- 达到 `use_count >= 3 && strength >= 0.65`：进入 WorkingSet 热缓存
- WorkingSet 上限：热记忆 8、热工具 6、激活技能 4、表达 6
- 短期 TTL：30 分钟无活动衰减；话题切换清空旧话题热项
- 长期不删除，只归档/压缩；提供清理/导出

## 8. 学习流水线

### 8.1 分类

- **技能**：触发条件 + 步骤 + 关联工具 + 成功/失败统计
- **表达方式**：口癖、语气、万能回复、梗
- **黑话**：术语、缩写、内部梗
- **偏好/事实/关系**：人物喜好、事件、关系

### 8.2 产生

- 显式教学：用户说“记住……”/admin `learn` 工具
- 表达/黑话：学习插件采样消息 + LLM 抽取
- 技能：`AfterTurn` 检查成功工具调用链，LLM 抽取候选技能
- 事实/偏好/关系：总结、显式陈述、成员互动中抽取候选

### 8.3 验证

- 新条目 `candidate`，confidence 0.5
- 使用且任务成功：confidence 上升
- 失败：confidence 下降
- 技能达到 `success_count >= 2` 或人工确认才 `active`
- 同内容/标签去重；相似条目合并
- 低 confidence 自动 archived；支持手动清理

### 8.4 使用

- 表达：WorkingSet 中按标签/场景注入
- 技能：匹配触发条件时注入步骤，并给 ToolSelector 加权
- 黑话/事实/偏好：按需召回
- 所有注入受 token 预算与优先级限制

## 9. 情绪系统

### 9.1 状态

- 每会话一份 PAD；全局 baseline 可选
- 通过 Observer 更新；EmotionProvider 在 turn 开始提供快照
- 时间衰减

### 9.2 触发

- 赞美/辱骂关键词
- 被 @ / 被忽视
- 工具成功/失败、连续失败
- 用户情绪表达
- 后续可接轻量 LLM 情绪分类（非第一版必需）

### 9.3 影响

- **回复风格**：ContextProvider 注入高优先级风格块
- **工具选择**：ToolSelector 按情绪向量与工具标签算亲和度
- **决策**：回复概率/主动性/长度权重
- **记忆**：高情绪事件提高显著度

安全：

- safety / filter / governance 永远不参与情绪筛选
- 情绪不能改变工具权限

### 9.4 调试

- `emotion.debug_volatile: true`
  - 高增益、快衰减、宽范围
  - 单次最大变化可配置
- admin `emotion_set` 工具
- WebUI `/api/emotion`
- Trace 记录 emotion_before/after、工具选择原因

## 10. 工具选择

SDK：

```go
type ToolSelector interface {
    SelectTools(ctx context.Context, turn *Turn, all []ToolSpec) ([]ToolSpec, error)
}
```

`Tool` / `ToolSpec` 增加 `Tags []string`：

- `critical`：永不移除
- `social` / `playful` / `analytical` / `quiet` / `assertive`

规则：

- 保留 critical
- 按情绪/技能/热度排序
- 默认最多 16 个（`MaxSelectedTools` 可配置）
- 选择失败 fail-open 返回全部工具
- 记录 Trace
- 工具成功/失败写 tool_usage，驱动热工具晋升

## 11. SDK / 内核改动

### 11.1 SDK

Phase 0 已落地：

- `internal/sdk/cognitive.go`：`MemoryItem`、`MessageSummary`、`ToolHotness`、`WorkingSet`、`LearningItem`、`EmotionState` 及 `WorkingSetProvider` / `LearningProvider` / `EmotionProvider` / `CognitiveView`
- `internal/sdk/tool.go`：`ToolSpec.Tags`
- `internal/sdk/context.go`：`Turn.Working` / `Turn.Emotion` / `Turn.Learning` / `Turn.Tools`
- `internal/sdk/trace.go`：`Tier`、`WorkingSummaryTokens`、`WorkingRecentTokens`、`EmotionBefore/After`、`ToolSelection`、`RecalledMemoryIDs`

### 11.2 Kernel / TurnEngine

`TurnOptions` 增加：

- `WorkingSetProvider`
- `EmotionProvider`
- `LearningProvider`
- `ToolSelector`

`Run` 顺序：

```text
BeforeTurn hooks
  -> WorkingSet snapshot
  -> Emotion snapshot
  -> Learning snapshot
  -> ContextProviders（persona/工作区/情绪/表达/技能/可选长期召回）
  -> Policies
  -> Decider
  -> ToolSelector
  -> LLM + Tools
  -> OutputPolicy
  -> Renderer
  -> Send
  -> AfterTurn hooks（强化/情绪/学习）
```

`buildEngine`：

- 收集单例 `WorkingSetProvider`
- 收集单例 `EmotionProvider`
- 收集单例 `LearningProvider`
- 收集单例 `ToolSelector`
- 重复注册直接报错

`generate`：

- 使用 `turn.Tools` 的 Definitions
- 不再直接 `e.tools.Definitions()`
- ToolSelector 失败时回退全量

### 11.3 AdminView / Trace

- `AdminView` 增加：
  - `WorkingSet(convID)`
  - `Emotion(convID)`
  - `Learning(scope)`
- Trace 增加：
  - `Tier` / `WorkingSummaryTokens`
  - `EmotionBefore/After`
  - `ToolSelection{Kept, Dropped, Reasons}`
  - `RecalledMemoryIDs`

## 12. 存储

Phase 0 已把 Store 从 v5 连续迁移到 v7（v5 → v6 → v7），并保证部分执行过 v5 的库也能补齐向前迁移：

- v5：`memory_items`、`learning_items`
- v6：清理重复 `memory_items` 后建立 `(scope, content)` 唯一索引；迁移前补建缺失表和索引
- v7：`conversation_messages`、`conversation_states`、`tool_usage`、`emotion_states`；清理重复 `learning_items` 后建立 `(scope, kind, content)` 唯一索引；迁移前补建缺失表
- 打开高于支持版本（当前 >7）的库会直接拒绝，避免旧程序写入未来 schema

核心表：

```sql
conversation_messages(
  seq INTEGER PRIMARY KEY AUTOINCREMENT,
  conversation_id TEXT NOT NULL, event_id TEXT, actor_id TEXT,
  actor_name TEXT, role TEXT, content TEXT, created_at DATETIME NOT NULL
)
conversation_states(
  conversation_id TEXT PRIMARY KEY, kind TEXT, summary TEXT,
  summary_upto INTEGER, updated_at DATETIME NOT NULL
)
memory_items(
  id TEXT PRIMARY KEY, scope TEXT, kind TEXT, content TEXT,
  tags TEXT, source TEXT, confidence REAL, strength REAL,
  use_count INTEGER, success_count INTEGER, failure_count INTEGER,
  emotional_salience REAL, last_used_at DATETIME, created_at DATETIME
)
learning_items(
  id TEXT PRIMARY KEY, scope TEXT, kind TEXT, title TEXT, content TEXT,
  trigger TEXT, tool_hints TEXT, tags TEXT, confidence REAL, status TEXT,
  use_count INTEGER, success_count INTEGER, failure_count INTEGER,
  last_used_at DATETIME, created_at DATETIME
)
tool_usage(
  scope TEXT, tool TEXT, use_count INTEGER,
  success_count INTEGER, failure_count INTEGER, last_used_at DATETIME,
  PRIMARY KEY (scope, tool)
)
emotion_states(
  conversation_id TEXT PRIMARY KEY, valence REAL, arousal REAL,
  dominance REAL, intensity REAL, label TEXT, updated_at DATETIME
)
```

旧表：

- `memories` / `style_expressions` / `jargons` 保留
- 首次启动可选迁移为 legacy 条目（后续阶段）
- Store repo 在写入前限制 confidence / strength / salience 范围

## 13. 插件与标准包

新标准包建议：

- `memory.tiered`（替代 memory.recent + summarizer）
- `reflection.learning`（替代 stylelearn + jargonlearn）
- `drive.emotion`（新增）
- 现有 persona/renderer/attention/filter/safety/tool.* 保留

旧插件：

- 旧插件可保留作无 Store 回退或独立使用
- 标准包在统一插件可用时不再同时注册（Phase 1–2 完成）
- 文档标注 deprecated

## 14. 配置草案

```yaml
memory:
  tiered:
    profiles:
      group:
        recent_max: 20
        recent_tokens: 1200
        compress_after_messages: 40
        compress_after_tokens: 1600
        summary_tokens: 400
        pending_max: 80
      private:
        recent_max: 30
        recent_tokens: 1600
        compress_after_messages: 60
        summary_tokens: 400
    longterm:
      save_all: true
      recall_limit: 5
      recall_budget_tokens: 600
    hot:
      max_memories: 8
      max_tools: 6
      max_skills: 4
      max_expressions: 6

learning:
  enabled: true
  min_confidence: 0.6
  promote_after_success: 2
  sample_every: 20

emotion:
  enabled: true
  debug_volatile: true
  valence_gain: 0.4
  decay_minutes: 5
  max_delta: 0.8
  style_budget_tokens: 120
```

## 15. 实施阶段

### Phase 0：契约与存储（已完成）

- [x] SDK 类型/接口、认知快照与 Trace 字段
- [x] Store v5 → v6 → v7 migration + 完整 repo
- [x] 兼容旧表、唯一约束、未来 schema 拒绝
- [x] 工具选择 critical/cap/fail-open 内核边界
- [x] 测试：migration、旧数据、repo、内核选择边界、空配置

### Phase 1：memory.tiered（WorkingSet + LongTerm，已完成）

- [x] 最近窗口/pending/滚动摘要与 profile
- [x] `conversation_messages` 原始归档、`conversation_states` 摘要水位、重启重建
- [x] LongTerm 默认不自动注入；显式 `memory_recall`
- [x] 召回与成功反馈分离、热工具/热记忆、TTL、话题切换、retention/export
- [x] 测试：100 条消息、窗口溢出、摘要失败重试、默认不召回、重启恢复、scope 隔离

### Phase 2：reflection.learning（已完成）

- [x] learning_items repo 生命周期与状态机
- [x] 采样、表达/黑话/技能抽取、敏感/污染防护
- [x] 成功/失败强化、自动归档、人工确认
- [x] ContextProvider + LearningProvider + ToolHints 注入
- [x] 标准包去除与 stylelearn/jargonlearn 双写
- [x] 测试：分类、去重、confidence、成功/失败强化、工具选择联动

### Phase 3：drive.emotion + ToolSelector（已完成）

- [x] `emotion_states` 持久化、PAD 快照、衰减/增益/`debug_volatile`
- [x] Observer / EmotionProvider / BeforeTurn / AfterTurn / Trace `EmotionAfter`
- [x] 情绪风格块与 memory feedback/salience 联动
- [x] 统一 ToolSelector：critical、情绪 tags、Learning.ToolHints、tool heat、reasons、cap/fail-open
- [x] 测试：高低情绪风格/工具差异、critical 保留、safety/filter/governance 不受影响

### Phase 4：WebUI/Admin 与调试（已完成）

- [x] `/api/emotion`、`/api/memory/working`、`/api/learning`
- [x] Admin 认知查询/审核工具（`emotion_set`、学习审核、工作区/召回调试）
- [x] Trace 展示认知快照与工具选择信息
- [x] 保持 token、loopback、same-origin、写操作 401/403 防护
- [x] 审查 WebUI `esc()` / `api()` 的 XSS 与错误展示

### Phase 5：收口（已完成）

- [x] 全量 `go test -race ./...`（允许回环监听权限下真实通过）
- [x] `go vet` / `go build`（并完成 `gofmt` / `git diff --check`）
- [x] 架构文档、README、MANUAL、配置示例收口
- [x] 长会话、并发、重启持久化与摘要失败回归（定向 race 重复通过）
- [x] 外部 OneBot/LLM smoke（真实 LLM 返回 `OK`；OneBot 无可达真实端点/凭据，已据实记录未执行）

## 16. 验收标准

1. 100 条消息后：
   - 展示层仍能看到全部
   - 模型上下文 = 最近窗口 + 滚动摘要
   - 摘要不重复、不丢原文
2. LongTerm 默认不注入；显式 `memory_recall` 能召回。
3. 被召回并使用的记忆 `UseCount/strength` 增加，达到阈值进入 WorkingSet。
4. expression/jargon/skill 分类存入 learning_items。
5. 技能成功/失败改变 confidence 与工具提示。
6. 高/低情绪：
   - 风格块不同
   - 工具集不同
   - critical 工具不丢
7. safety/filter/governance 不受情绪影响。
8. 重启后 LongTerm/learning/tool_usage/emotion 保留。
9. `go test -race ./...`、vet、build 全绿。

## 17. 测试计划

- 单元：
  - 窗口水位/摘要水位
  - 摘要失败保留 pending
  - 热分数/晋升/衰减
  - 学习去重/confidence
  - 情绪衰减/触发/上下限
  - ToolSelector critical/fail-open
  - 存储迁移/重启
- 集成：
  - Fake LLM + fake tool：技能学习影响工具选择
  - 高低情绪风格/工具集
  - memory_recall 工具调用
  - 标准包启动
- Race：全量 `go test -race`
- 手工：
  - `emotion_set` 大波动
  - WebUI WorkingSet/Trace
  - 真实 OneBot/LLM smoke

## 18. 风险与决策

- **长期保存全部**会增长：提供 retention/compaction、按 scope 清理、导出。
- **摘要成本/延迟**：异步，失败保留 pending，不阻塞回复。
- **工具过滤风险**：critical + fail-open，不因情绪移除安全/治理。
- **学习污染**：candidate/active、confidence、去重、人工清理。
- **多聊天模式**：只提供 profile，不各自建窗口/长期库。
- **旧 runtime**：已删除，不恢复；新能力全部落在当前微内核 runtime。
- **情绪稳定性**：大波动只在 debug，生产用稳定参数。

## 19. 文件地图

已新增/落地的核心文件：

- `internal/sdk/cognitive.go`、`internal/sdk/context.go`、`internal/sdk/tool.go`、`internal/sdk/trace.go`
- `internal/store/schema.go`、`internal/store/db.go`、`internal/store/conversation_repo.go`、`internal/store/tool_usage_repo.go`
- `internal/store/memory_item_repo.go`、`internal/store/learning_item_repo.go`、`internal/store/emotion_repo.go`
- `internal/kernel/turn.go`、`internal/kernel/kernel.go`、`internal/kernel/registry.go`
- `internal/plugins/memory/tiered`、`internal/plugins/reflection/learning`、`internal/plugins/drive/emotion`（Phase 1–3 已落地，Phase 5 回归通过）
- `internal/plugins/interface/admin`、`internal/plugins/interface/webui`（Phase 4 已落地认知调试与安全边界，Phase 5 文档与回归收口）
- `docs/REVIEW-LEARNING-EMOTION.md`（逐阶段审查记录）

## 20. 推进规则

1. 严格按 Phase 0 → 5 顺序推进，前一阶段未通过测试与 review 不进入下一阶段。
2. 每阶段至少完成实现、自动化测试、`go vet`/`go build`、代码审查与 review 文档记录。
3. 阶段文档只描述已落地能力；目标行为明确标记为后续阶段。
4. 全部阶段完成且全量 `go test -race ./...` 通过后，才向用户做一次总汇报。
