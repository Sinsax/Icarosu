# Phase 8 阶段审查记录：记忆检索与类型化

> 配套计划：[PLAN-NEXT.md](PLAN-NEXT.md)。本记录仅覆盖 Phase 8；Phase 9–11 尚未完成，不构成本计划的总交付结论。

## 改动范围

- `internal/store/schema.go`、`db.go`：schema v8 为 `memory_items` 增加状态、来源事件/消息序号、写入来源、观察与更新时间、召回索引、FTS5 trigram 虚拟表与 insert/delete/update 同步触发器；迁移与显式重建共用同一索引定义。
- `internal/store/memory_item_repo.go`：最小规范类型 `fact`/`preference`/`episode`/`profile`，生命周期 `active`/`superseded`/`archived`/`deleted`，历史 kind 读取归一、新写入严格校验、来源/状态字段、自动 ID 原子序号、review 跨 scope 只读查询。
- `internal/store/memory_item_search.go`：scope/status/kind/observed_at 硬过滤后的 FTS5/BM25 检索、受控短语查询、1–2 rune 短词参数化 `LIKE`、查询词与时间范围校验、FTS 定义/触发器/数据健康检查、显式降级与 `RebuildMemoryItemFTS()`。
- `internal/store/memory_migration_v8.go`：v7→v8 双向迁移、旧 learning kind 先归一后合并、交叉领域冲突合并、固定 ID 碰撞处理、时间/来源归一、未知类型保护与完整冲突审计；审计失败回滚整次迁移。
- `internal/store/learning_item_repo.go`、`internal/plugins/reflection/learning/plugin.go`：learning/memory 领域边界收敛，旧学习别名读取兼容，新写入拒绝 memory 类型与旧别名。
- `internal/plugins/memory/tiered/plugin.go`：`memory_recall`/`memory_save` 的来源、状态、kind、时间过滤与 scope 约束；显式召回预算；降级 Meta/日志/计数；零结果固定文案；热记忆只投影 active。
- `internal/plugins/interface/admin/plugin.go`：`admin_memory_recall` 支持状态与观察时间过滤，供管理员只读排查。
- 测试：`memory_item_search_test.go`、`memory_search_like_phase8_test.go`、`memory_fts_health_phase8_test.go`、`memory_migration_v8_test.go`、`memory_timestamp_migration_test.go`、`memory_item_repo_test.go`、`plugin_phase8_test.go`。
- 文档：`docs/BRAIN.md`、`internal/plugins/memory/tiered/MANUAL.md`、`internal/plugins/reflection/learning/MANUAL.md`、`internal/plugins/interface/admin/MANUAL.md` 同步类型边界、schema v8、检索/降级、迁移审计与召回语义。

## 关键决策

1. **领域边界与最小类型集**
   - memory 只保存世界/用户/群组事实、偏好、Episode 与人物资料，规范类型固定为 `fact`/`preference`/`episode`/`profile`；learning 只保存表达、黑话与技能。
   - 新写入拒绝旧别名和交叉领域类型；读取兼容旧别名但不伪装未知 kind，避免迁移后的历史数据不可读或再次扩散。
   - 同一 `scope + content` 的 memory 去重；learning 使用 `scope + 规范 kind + content` 去重。LongTerm 仍默认不自动注入，只由显式 `memory_recall` 召回。

2. **schema v8 与可追溯生命周期**
   - v8 为 `memory_items` 增加 `status`、`source_event_id`、`source_message_seq`、`write_source`、`observed_at`、`updated_at`，并为 `(scope, status, kind, observed_at)` 与 `observed_at` 建立索引。
   - 旧数据获得保守默认值：缺失状态为 active，来源/写入来源回填 legacy/migration 标记，时间统一为 UTC 定宽格式；未知 memory kind 在迁移时归档为 `archived episode`，不误升为正常条目。
   - 生命周期与热记忆投影一致：只有 active 进入默认召回与 WorkingSet；superseded/archived/deleted 仅在显式状态过滤或管理查询中可见。

3. **FTS5/BM25 稀疏基线**
   - `memory_items_fts(content, tags, tokenize='trigram')` 使用 insert/delete/update 三个触发器同步；3 rune 及以上词项转义为受控 FTS 短语并按 AND 组合，避免用户输入被解释为 FTS 运算符。
   - 1–2 rune 短词无法被 trigram 稳定命中，走参数化 `LIKE` 并与长词条件共同生效；纯短词查询属于正常路径，不记降级。`LIKE` 在 SQL `LIMIT` 前用“字符差 / 词长”计算真实出现次数，tags 权重 0.5；SQL 与 Go 的 Score/Snippet 统一为 SQLite 默认 ASCII-only `lower()` 口径，Go 对原始 tags JSON 计数，保证 top-N 与返回分数顺序一致。
   - 健康检查读取 `sqlite_master` 校验虚拟表真实列/`tokenize='trigram'` 与三个触发器 SQL；对象不兼容、索引损坏或长词 `MATCH` 失败时回退 `LIKE`，通过 `Degraded`、`recall_degraded` 日志/计数器/`ToolResult.Meta` 暴露，零结果也保留 Meta。`RebuildMemoryItemFTS()` 在单事务内重建索引与触发器，恢复 BM25。

4. **迁移先归一、再合并并全量审计**
   - v8 迁移在双向搬运前先把已有 learning 历史 kind 别名持久化归一，按 `(scope, 规范 kind, content)` 合并重复项，并写入 `direction=learning_kind_normalization` 审计；否则旧别名与迁入规范行会双活。
   - 跨领域内容冲突合并 tags/tool_hints 并集，数值字段取最大，时间取最早/最新，已有目标来源优先，状态保持更严格者（防止 archived/candidate 被恢复成 active）；固定 ID 碰撞使用 `_v8_N` 安全后缀。
   - 每条内容冲突与 ID 碰撞写入 `memory_v8_migration_conflicts` 的完整 source/target/merged payload；审计写入失败回滚整个迁移，`schema_version` 不推进，源行仅在复制/合并与审计成功后删除。

5. **召回协议与观测**
   - `memory_recall` 保持当前会话或 `global` 的 scope 约束；非法跨 scope、kind/status、反转时间、控制字符查询明确拒绝。结果包含 ID、分数、来源、状态、观察/更新时间与截断片段，并受 `limit` 硬上限和 `recall_budget_tokens` 软预算约束；第一条超预算仍保留。
   - 召回只记录 ID，不修改使用次数或强度；只有同回合召回后出现成功下游工具时，`AfterTurn` 才写正反馈。零结果固定返回“没想起来相关的事。别硬编，可以自然地问一句或承认走神。”，不编造记忆。

## 验证结果

已执行并通过：

```text
gofmt -l .                                                        -> 无输出
git diff --check                                                  -> 通过
GOCACHE=/tmp/icarosu-gocache go vet ./...                         -> 通过
GOCACHE=/tmp/icarosu-gocache go build ./...                       -> 通过
GOCACHE=/tmp/icarosu-gocache go test -race -count=1 ./...         -> 全绿
```

定向覆盖重点：

- 中文长/短词混合、标签命中、英文 ASCII 大小写、多词与混合词长评分、LIMIT 前真实词频排序及 SQL/Go 一致；
- scope/kind/status/时间硬过滤优先于排序，非法过滤与 FTS 语法字符作为字面量处理；
- FTS 对象不兼容、索引损坏、并发重建、降级 Meta/计数/日志与显式重建恢复；
- v7→v8 旧库迁移、未知类型归档、交叉领域双向状态映射、learning 别名归一后合并、冲突字段合并、ID 碰撞、审计失败回滚与时间格式归一；
- 并发自动 memory ID 唯一性（64 路）、并发保存与 FTS 召回、召回不改变 use_count、热记忆只含 active；
- 跨 scope 隔离、召回硬上限/软预算、固定零结果文案与降级零结果 Meta。

## 独立代码审查

独立审查由 Wegener 完成，共三轮。全部阻塞项均已修复并回归：

1. **第一轮问题（已关闭）**：围绕迁移冲突/状态保护/审计回滚、FTS 定义与触发器健康检查、降级观测、召回 scope/预算/零结果语义及旧库时间归一的主路径问题均已修复并覆盖测试。
2. **第二轮两个 Medium 阻塞项（已关闭）**：
   - 旧 learning kind 别名未先归一会导致与 memory 迁入条目双活。现已先归一、按规范键合并并写 `learning_kind_normalization` 审计，同时补齐 Get/List/feedback 与 SDK 投影的读取兼容测试。
   - `LIKE` SQL 用字符差直接比较会受词长影响，混合 1–2 rune 查询可能让 SQL top-N 与 Go Score 顺序相反。现按词长归一为真实出现次数，统一 SQL/Go 的 ASCII-only 小写与原始 tags JSON 口径，并补齐混合词长、多词、tags 权重、ASCII/Unicode 测试。
3. **全量验证发现的并发回归（已关闭）**：自动 memory ID 仅使用 `UnixNano` 时，并发保存可能触发 `memory_items.id` 唯一约束。现改为时间戳加进程内 `atomic.Uint64` 序列，显式 ID 行为不变，并新增 64 路并发唯一性测试。

第三轮独立复核未发现 Critical/High/Medium/Low 阻塞项，明确结论：**Phase 8 review 通过**。审查同时确认此前关闭项未回归，文档与当前实现无阻塞性偏差。

## 已知风险与残余

- **稀疏检索基线边界**：Phase 8 不引入 embedding、向量库或 rerank；短词 `LIKE` 在超大记忆集上是线性扫描，长词 FTS 为 trigram 短语匹配。后续若真实评估集证明稀疏基线不足，再另立阶段评估混合检索。
- **FTS 降级是可用性策略**：索引/触发器损坏时仍能通过 `LIKE` 返回结果并明确标记降级，但不会自动静默修复；管理员需调用 `RebuildMemoryItemFTS()`。
- **迁移冲突审计保留完整 payload**：这是可追溯性要求；迁移表只由 Store/管理员路径访问，诊断与 WebUI 的脱敏边界需在后续 Phase 10 继续约束。
- **真实外部负载未执行**：本阶段以可注入存储、并发与故障注入测试验证；真实群聊召回质量和性能留待最终集成收口。

## 阶段结论

**Phase 8 完成，独立 review 通过。** 实现、自动化测试、race 验证、代码审查与文档同步均已完成；按阶段推进规则可以进入 Phase 9。Phase 9–11 尚未完成，本记录不构成最终交付汇报。
