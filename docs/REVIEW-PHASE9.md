# Phase 9 阶段审查记录：记忆与学习治理

> 配套计划：[PLAN-NEXT.md](PLAN-NEXT.md)。本记录仅覆盖 Phase 9；Phase 10–11 尚未完成，不构成本计划的总交付结论。

## 改动范围

- `internal/store/schema_v9.go`、`db.go`：schema v9 为 memory/learning 增加 `frozen` 与 `supersede_id` 纠偏链，为 learning 补齐 `source_event_id`、`source_message_seq`、`write_source`、`observed_at`、`updated_at`，新增 `cognitive_governance_audits` 表与治理/审计/后继索引；v9 迁移以 PRAGMA 探测幂等补列/建表/建索引，兼容 v7→v9、v8→v9、人工补列与不完整审计表，统一历史 learning 时间格式与 `legacy` 写来源。
- `internal/store/cognitive_audit.go`：脱敏审计写入与只读查询；操作者仅保存 SHA-256 前 12 位 hex，原因限制 200 runes，过滤密码/API key/access/refresh token/`Bearer`/Basic/常见 token 前缀/私钥材料、JSON/环境变量凭证形式及完整条目正文/ActorID；读取路径再次脱敏。
- `internal/store/cognitive_governance.go`：`CorrectMemory`、`ForgetMemory`、`RestoreMemory`、`CorrectLearning`、`SaveMemoryItemAudited`、`SaveLearningItemAudited`、`SetLearningStatusAudited`、`ListCognitiveAudits`。业务变更与审计同事务；纠偏只扩展链尾，拒绝已有后继或整条 supersede 连通分量（祖先/传递后继/兄弟分支）中存在 active/pinned 的分叉；恢复与 candidate 晋升均做全链双活检查；普通 Save 拒绝调用方直接设置 `supersedes_id`。
- `internal/store/memory_item_repo.go`、`learning_item_repo.go`、`db.go`：SQLite DSN 启用 `_txlock=immediate` + busy_timeout，治理/审计事务在起点取得写锁，避免并发读后升级写锁的 `SQLITE_BUSY_SNAPSHOT`；`UpdateLearningItem` 不再改写 status 并排除 frozen/pinned/archived/superseded/deleted；`SaveLearningItem` 的普通 upsert 也排除 archived，candidate/active→active/pinned 晋升在事务内做连通分量检查。
- `internal/sdk/cognitive.go`：兼容扩展 `MemoryItem`/`LearningItem` 的治理与证据字段，新增 `MemoryGovernance`、`LearningGovernance`、`CognitiveAuditView` 及请求/结果/过滤类型；不扩展必选 `CognitiveView`/`MemoryRecallView`，旧 fake 保持兼容。
- `internal/runtime/admin.go`：映射全部 Phase 9 字段，委托 memory/learning 治理与审计查询，并补齐可选接口编译断言。
- `internal/plugins/interface/admin/plugin.go`：工具数 11→15，新增 `memory_correct`、`memory_forget`、`memory_restore`、`learning_correct`；全部 AdminOnly，支持 `dry_run`、`confirm`、显式 scope 与管理员 `cross_scope`；禁止把 scope 覆盖伪装成同 scope 绕过。
- `internal/plugins/reflection/learning/plugin.go`：自动/技能抽取传递事件 ID、ActorID、OccurredAt、消息序号与写入来源；真实 Store 走审计写入/状态更新，legacy fake 保留回退；`learning_teach` 对受保护/归档 no-op 明确报错，跨 scope 不借用调用方消息序号；`learning_review` 扩展 restore/delete/supersede/set_status 治理动作与当前审核事件来源，普通审核保持兼容。
- `internal/plugins/memory/tiered/plugin.go`：`memory_save` 接入 `SaveMemoryItemAudited`，重复 active 保存留 no-op 审计，protected 同内容返回错误且不写审计；保留 Phase 8 当前会话模型保存例外，非管理员禁止写 `global`。
- `internal/plugins/interface/webui/plugin.go`、`index.html`：新增只读 `GET/HEAD /api/cognition/audits`，校验 domain/scope/target_id/cross_scope/limit，缺可选审计视图返回 501；学习状态枚举扩展 `superseded`/`deleted`；页面新增脱敏审计查询区并继续使用 `textContent`/`showJSONResult` 转义。
- 文档：`docs/BRAIN.md`、`README.md`、`docs/PLAN-NEXT.md`、`internal/plugins/interface/admin/MANUAL.md`、`internal/plugins/memory/tiered/MANUAL.md`、`internal/plugins/reflection/learning/MANUAL.md`、`internal/plugins/interface/webui/MANUAL.md` 同步 schema v9、治理/恢复、审计脱敏、保护态、工具与只读边界。
- 测试：`internal/store/cognitive_governance_test.go`、`cognitive_audit_test.go`、`cognitive_audit_extra_test.go`、`cognitive_chain_guard_test.go`、`cognitive_learning_restore_test.go`、`cognitive_memory_audit_tx_test.go`、`schema_v9_partial_test.go`；`internal/runtime/admin_governance_test.go`；admin、learning、memory 与 WebUI 的 Phase 9/边界回归测试。

## 关键决策

1. **统一治理事务与可逆状态**
   - memory/learning 纠偏均在单事务内条件更新旧条目的 `superseded` 状态、创建新条目并写审计；并发同一目标最多一次成功，审计插入失败回滚全部业务变更。
   - memory forget 只写 `deleted` tombstone，不物理删除；restore 与学习 restore 恢复前检查内容和整条 supersede 连通分量，避免 active/pinned 双活。
   - `frozen`、`pinned`、`archived`、`superseded`、`deleted` 不被普通 upsert、反馈、自动更新或归档触碰；普通 Save 拒绝调用方直接构造纠偏链，状态迁移统一走显式治理路径。

2. **权限与 scope 边界**
   - 破坏性/跨 scope 治理只暴露于 AdminOnly 工具；默认使用当前会话 scope，跨 scope 必须 `call.Actor.IsAdmin && cross_scope=true`，管理员显式 scope 也不能被伪装成同 scope 绕过。
   - `dry_run=true` 只校验并预览，不写业务与审计；非 dry-run 治理必须 `confirm=true`。普通 `learning_teach/review` 保持旧确认兼容；学习 restore/delete/supersede 等保护态操作要求显式确认。
   - `memory_save` 保留 Phase 8 的当前会话显式保存例外并写审计；非管理员禁止 `global`。它在计划与插件手册中明确记录，不作为 AdminOnly 治理工具。

3. **证据与脱敏审计**
   - learning 条目保存事件/消息序号、写入来源、观察/更新时间；review/restore 审计记录当前审核事件而非历史创建事件；跨 scope 审核保留当前 EventID、序号保持 0。
   - 审计不记录正文；ActorID 只存不可逆短摘要，reason 做凭证/JSON/env/认证头/私钥过滤与 200 rune 截断；写后原始 DB 行与读回路径均有敏感串扫描测试。
   - 审计查询仅只读暴露，WebUI 新增端点不提供任何 POST/PUT/PATCH/DELETE 写入能力。

4. **迁移与并发**
   - v9 迁移在事务内探测补列/建审计表/建索引，兼容部分迁移与人工补列，重复打开幂等；schema_version 推进到 9，旧数据与重启持久化保持。
   - SQLite 事务使用 `BEGIN IMMEDIATE` 与 busy_timeout，避免多个 deferred 事务在读取后升级写锁时出现并发锁冲突；并发 correct / memory_save / FTS 回归覆盖通过。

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

- dry-run/confirm、缺 confirm、非法/冲突 target、scope 默认与显式管理员跨 scope、同 scope 伪造覆盖拒绝、Kernel AdminOnly gate；
- memory correct/forget/restore 原子事务、tombstone 保留、FTS/默认召回排除、内容冲突与整条链双活拒绝；
- learning correct/teach/review/save 审计、source metadata、protected/archived no-op、pinned/archived/frozen/superseded/deleted 保护；
- 原始审计行与读回脱敏：JSON/环境变量/token/Bearer/Basic/私钥/正文/完整 ActorID；200 rune 截断；
- 并发 correct/memory_save、审计 INSERT 失败全事务回滚、v7→v9/v8→v9/部分 v9 迁移、重启持久化；
- WebUI 审计端点 200/400/501/500/405、GET/HEAD、token/loopback/same-origin/安全头/XSS/无写入回归。

## 独立代码审查

独立审查由 Beauvoir 完成，共三轮。首轮发现并推动关闭 3 个 High、3 个 Medium 与 2 个 Low 项；复核轮继续关闭 1 个 High（candidate→pinned upsert 链冲突）与 1 个 Medium（跨 scope review 的 SourceMessageSeq 回填）缺口。

最终复核确认：审计脱敏、保护态、全链纠偏/恢复、并发事务、迁移幂等、Learning 来源与 fake 兼容、WebUI 只读边界均已关闭，未发现 Critical/High/Medium 阻塞项，明确结论：**Phase 9 review 通过**。

## 已知风险与残余

- memory/learning 纠偏链恢复与晋升检查在 scope 内读取连通分量，适合当前单机 SQLite 规模；若未来单 scope 数据量显著增大，可再评估链索引/存储过程优化，不引入图数据库。
- `memory_save` 是经明确记录的非 AdminOnly 当前会话保存例外；如未来产品策略收紧，可单独迁移为 AdminOnly 或增加确认流程，不在 Phase 9 破坏 Phase 8 兼容。
- 审计原因允许调用方提供简短说明，无法从自由文本中区分所有业务隐私；默认已阻止正文/凭证/完整 ActorID，生产审计窗口仍应限制在管理员范围。
- 真实外部群聊与长时间生产负载未执行；长会话、重启、FTS 重建、并发纠偏、延迟重投与性能基准在 Phase 11 统一收口验证。

## 阶段结论

**Phase 9 完成，独立 review 通过。** 实现、自动化测试、race 验证、代码审查与文档同步均已完成；按阶段推进规则可以进入 Phase 10。Phase 10–11 尚未完成，本记录不构成最终交付汇报。
