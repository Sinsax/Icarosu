package store

func allSchemaStatements() []string {
	return []string{
		`CREATE TABLE IF NOT EXISTS members (
			group_id INTEGER NOT NULL,
			user_id INTEGER NOT NULL,
			nickname TEXT NOT NULL DEFAULT '',
			card TEXT NOT NULL DEFAULT '',
			relationship TEXT NOT NULL DEFAULT '',
			note TEXT NOT NULL DEFAULT '',
			message_count INTEGER NOT NULL DEFAULT 0,
			first_seen_at DATETIME NOT NULL,
			last_seen_at DATETIME NOT NULL,
			PRIMARY KEY (group_id, user_id)
		)`,
		`CREATE TABLE IF NOT EXISTS memories (
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			group_id INTEGER NOT NULL,
			user_id INTEGER NOT NULL DEFAULT 0,
			content TEXT NOT NULL,
			created_at DATETIME NOT NULL
		)`,
		`CREATE TABLE IF NOT EXISTS messages (
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			group_id INTEGER NOT NULL,
			user_id INTEGER NOT NULL,
			sender_name TEXT NOT NULL DEFAULT '',
			content TEXT NOT NULL,
			role TEXT NOT NULL DEFAULT 'user',
			created_at DATETIME NOT NULL
		)`,
		`CREATE TABLE IF NOT EXISTS events (
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			group_id INTEGER NOT NULL,
			title TEXT NOT NULL,
			content TEXT NOT NULL,
			created_at DATETIME NOT NULL
		)`,
		`CREATE TABLE IF NOT EXISTS event_participants (
			event_id INTEGER NOT NULL,
			group_id INTEGER NOT NULL,
			user_id INTEGER NOT NULL,
			role TEXT NOT NULL DEFAULT 'participant',
			PRIMARY KEY (event_id, user_id)
		)`,
		`CREATE TABLE IF NOT EXISTS message_replies (
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			group_id INTEGER NOT NULL,
			user_id INTEGER NOT NULL,
			message_id INTEGER NOT NULL,
			reply_to_message_id INTEGER NOT NULL,
			created_at DATETIME NOT NULL
		)`,
		`CREATE TABLE IF NOT EXISTS recalls (
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			group_id INTEGER NOT NULL,
			message_id INTEGER NOT NULL,
			user_id INTEGER NOT NULL,
			operator_id INTEGER NOT NULL,
			created_at DATETIME NOT NULL
		)`,
		`CREATE TABLE IF NOT EXISTS user_activity (
			group_id INTEGER NOT NULL,
			user_id INTEGER NOT NULL,
			hour INTEGER NOT NULL,
			weekday INTEGER NOT NULL,
			message_count INTEGER NOT NULL DEFAULT 0,
			PRIMARY KEY (group_id, user_id, hour, weekday)
		)`,
		`CREATE TABLE IF NOT EXISTS interactions (
			group_id INTEGER NOT NULL,
			from_user_id INTEGER NOT NULL,
			to_user_id INTEGER NOT NULL,
			count INTEGER NOT NULL DEFAULT 0,
			PRIMARY KEY (group_id, from_user_id, to_user_id)
		)`,
	}
}

func v2SchemaStatements() []string {
	return []string{
		`CREATE TABLE IF NOT EXISTS memory_embeddings (
			memory_id INTEGER PRIMARY KEY,
			group_id INTEGER NOT NULL,
			vector TEXT NOT NULL,
			model TEXT NOT NULL DEFAULT 'local',
			created_at DATETIME NOT NULL
		)`,
		`CREATE INDEX IF NOT EXISTS idx_memory_embeddings_group ON memory_embeddings(group_id)`,
	}
}

func v3SchemaStatements() []string {
	return []string{
		`CREATE TABLE IF NOT EXISTS topic_states (
			group_id INTEGER PRIMARY KEY,
			topic TEXT NOT NULL DEFAULT '',
			last_user_msg TEXT NOT NULL DEFAULT '',
			last_reply TEXT NOT NULL DEFAULT '',
			stability INTEGER NOT NULL DEFAULT 0,
			vector TEXT NOT NULL DEFAULT '',
			updated_at DATETIME NOT NULL
		)`,
	}
}

func v4SchemaStatements() []string {
	return []string{
		`CREATE TABLE IF NOT EXISTS style_expressions (
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			group_id INTEGER NOT NULL,
			tags TEXT NOT NULL,
			expression TEXT NOT NULL,
			created_at DATETIME NOT NULL
		)`,
		`CREATE INDEX IF NOT EXISTS idx_style_expressions_group ON style_expressions(group_id)`,
		`CREATE TABLE IF NOT EXISTS jargons (
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			group_id INTEGER NOT NULL,
			term TEXT NOT NULL,
			meaning TEXT NOT NULL DEFAULT '',
			source_user_id INTEGER NOT NULL DEFAULT 0,
			created_at DATETIME NOT NULL
		)`,
		`CREATE INDEX IF NOT EXISTS idx_jargons_group ON jargons(group_id)`,
		`CREATE TABLE IF NOT EXISTS user_profiles (
			group_id INTEGER NOT NULL,
			user_id INTEGER NOT NULL,
			nickname TEXT NOT NULL DEFAULT '',
			interests TEXT NOT NULL DEFAULT '',
			message_count INTEGER NOT NULL DEFAULT 0,
			last_seen_at DATETIME NOT NULL,
			PRIMARY KEY (group_id, user_id)
		)`,
	}
}

func v5SchemaStatements() []string {
	return []string{
		`CREATE TABLE IF NOT EXISTS memory_items (
			id TEXT PRIMARY KEY,
			scope TEXT NOT NULL,
			kind TEXT NOT NULL,
			content TEXT NOT NULL,
			tags TEXT NOT NULL DEFAULT '[]',
			source TEXT NOT NULL DEFAULT '',
			confidence REAL NOT NULL DEFAULT 0,
			strength REAL NOT NULL DEFAULT 1,
			use_count INTEGER NOT NULL DEFAULT 0,
			success_count INTEGER NOT NULL DEFAULT 0,
			failure_count INTEGER NOT NULL DEFAULT 0,
			emotional_salience REAL NOT NULL DEFAULT 0,
			last_used_at DATETIME,
			created_at DATETIME NOT NULL
		)`,
		`CREATE INDEX IF NOT EXISTS idx_memory_items_scope ON memory_items(scope, kind)`,
		`CREATE TABLE IF NOT EXISTS learning_items (
			id TEXT PRIMARY KEY,
			scope TEXT NOT NULL,
			kind TEXT NOT NULL,
			title TEXT NOT NULL,
			content TEXT NOT NULL,
			trigger TEXT NOT NULL DEFAULT '',
			tool_hints TEXT NOT NULL DEFAULT '[]',
			tags TEXT NOT NULL DEFAULT '[]',
			confidence REAL NOT NULL DEFAULT 0,
			status TEXT NOT NULL DEFAULT 'candidate',
			use_count INTEGER NOT NULL DEFAULT 0,
			success_count INTEGER NOT NULL DEFAULT 0,
			failure_count INTEGER NOT NULL DEFAULT 0,
			last_used_at DATETIME,
			created_at DATETIME NOT NULL
		)`,
		`CREATE INDEX IF NOT EXISTS idx_learning_items_scope ON learning_items(scope, status)`,
	}
}

// v6SchemaStatements 为 memory_items 增加 (scope, content) 唯一约束，
// 并清理旧版本可能已经写入的重复条目（保留最早一条）。
func v6SchemaStatements() []string {
	return []string{
		// 旧库可能只执行了部分 v5 语句；先补建表，确保后续清理与唯一索引不会因缺表失败。
		`CREATE TABLE IF NOT EXISTS memory_items (
			id TEXT PRIMARY KEY,
			scope TEXT NOT NULL,
			kind TEXT NOT NULL,
			content TEXT NOT NULL,
			tags TEXT NOT NULL DEFAULT '[]',
			source TEXT NOT NULL DEFAULT '',
			confidence REAL NOT NULL DEFAULT 0,
			strength REAL NOT NULL DEFAULT 1,
			use_count INTEGER NOT NULL DEFAULT 0,
			success_count INTEGER NOT NULL DEFAULT 0,
			failure_count INTEGER NOT NULL DEFAULT 0,
			emotional_salience REAL NOT NULL DEFAULT 0,
			last_used_at DATETIME,
			created_at DATETIME NOT NULL
		)`,
		`CREATE INDEX IF NOT EXISTS idx_memory_items_scope ON memory_items(scope, kind)`,
		`DELETE FROM memory_items WHERE rowid NOT IN (
			SELECT MIN(rowid) FROM memory_items GROUP BY scope, content
		)`,
		`CREATE UNIQUE INDEX IF NOT EXISTS idx_memory_items_scope_content ON memory_items(scope, content)`,
	}
}

// v7SchemaStatements 补齐分层记忆、学习、工具热度和情绪所需的持久化表，
// 并为 learning_items 建立与 memory_items 一致的去重约束。
func v7SchemaStatements() []string {
	return []string{
		`CREATE TABLE IF NOT EXISTS conversation_messages (
			seq INTEGER PRIMARY KEY AUTOINCREMENT,
			conversation_id TEXT NOT NULL,
			event_id TEXT,
			actor_id TEXT NOT NULL DEFAULT '',
			actor_name TEXT NOT NULL DEFAULT '',
			role TEXT NOT NULL,
			content TEXT NOT NULL,
			created_at DATETIME NOT NULL
		)`,
		`CREATE INDEX IF NOT EXISTS idx_conversation_messages_conv_seq ON conversation_messages(conversation_id, seq)`,
		`CREATE UNIQUE INDEX IF NOT EXISTS idx_conversation_messages_event_role
			ON conversation_messages(conversation_id, event_id, role)
			WHERE event_id IS NOT NULL AND event_id <> ''`,
		`CREATE TABLE IF NOT EXISTS conversation_states (
			conversation_id TEXT PRIMARY KEY,
			kind TEXT NOT NULL DEFAULT '',
			summary TEXT NOT NULL DEFAULT '',
			summary_upto INTEGER NOT NULL DEFAULT 0,
			updated_at DATETIME NOT NULL
		)`,
		`CREATE TABLE IF NOT EXISTS tool_usage (
			scope TEXT NOT NULL,
			tool TEXT NOT NULL,
			use_count INTEGER NOT NULL DEFAULT 0,
			success_count INTEGER NOT NULL DEFAULT 0,
			failure_count INTEGER NOT NULL DEFAULT 0,
			last_used_at DATETIME,
			PRIMARY KEY (scope, tool)
		)`,
		`CREATE INDEX IF NOT EXISTS idx_tool_usage_scope_last ON tool_usage(scope, last_used_at)`,
		`CREATE TABLE IF NOT EXISTS emotion_states (
			conversation_id TEXT PRIMARY KEY,
			valence REAL NOT NULL DEFAULT 0,
			arousal REAL NOT NULL DEFAULT 0,
			dominance REAL NOT NULL DEFAULT 0,
			intensity REAL NOT NULL DEFAULT 0,
			label TEXT NOT NULL DEFAULT '',
			updated_at DATETIME NOT NULL
		)`,
		// 旧库可能只保留了部分 v5 表；这里补建一次，保证 v6→v7 迁移始终可执行。
		`CREATE TABLE IF NOT EXISTS learning_items (
			id TEXT PRIMARY KEY,
			scope TEXT NOT NULL,
			kind TEXT NOT NULL,
			title TEXT NOT NULL,
			content TEXT NOT NULL,
			trigger TEXT NOT NULL DEFAULT '',
			tool_hints TEXT NOT NULL DEFAULT '[]',
			tags TEXT NOT NULL DEFAULT '[]',
			confidence REAL NOT NULL DEFAULT 0,
			status TEXT NOT NULL DEFAULT 'candidate',
			use_count INTEGER NOT NULL DEFAULT 0,
			success_count INTEGER NOT NULL DEFAULT 0,
			failure_count INTEGER NOT NULL DEFAULT 0,
			last_used_at DATETIME,
			created_at DATETIME NOT NULL
		)`,
		`CREATE INDEX IF NOT EXISTS idx_learning_items_scope ON learning_items(scope, status)`,
		`DELETE FROM learning_items WHERE rowid NOT IN (
			SELECT MIN(rowid) FROM learning_items GROUP BY scope, kind, content
		)`,
		`CREATE UNIQUE INDEX IF NOT EXISTS idx_learning_items_scope_kind_content
			ON learning_items(scope, kind, content)`,
	}
}

// v8SchemaStatements 引入记忆类型化、追溯字段、跨表迁移冲突审计表与检索索引结构。
//
// 旧库中的交叉类型会在迁移时单向归入正确领域：
//   - learning_items 的 fact/preference/relationship/event 等迁入 memory_items；
//   - memory_items 的 expression/jargon/skill 等迁入 learning_items；
//   - 未知 memory kind 保留为 archived episode，避免静默丢失。
//
// 数据搬运、冲突合并/隔离、时间归一和 FTS 回填都放在同一迁移事务的 post 钩子中执行，
// 避免在 SQL statements 中先删源数据或让触发器与全量回填并发争用 rowid。
func v8SchemaStatements() []string {
	return []string{
		`ALTER TABLE memory_items ADD COLUMN status TEXT NOT NULL DEFAULT 'active'`,
		`ALTER TABLE memory_items ADD COLUMN source_event_id TEXT NOT NULL DEFAULT ''`,
		`ALTER TABLE memory_items ADD COLUMN source_message_seq INTEGER NOT NULL DEFAULT 0`,
		`ALTER TABLE memory_items ADD COLUMN write_source TEXT NOT NULL DEFAULT 'legacy'`,
		`ALTER TABLE memory_items ADD COLUMN observed_at DATETIME`,
		`ALTER TABLE memory_items ADD COLUMN updated_at DATETIME`,
		// 跨表冲突不能静默丢源数据：完整源/目标载荷和合并后载荷都留在此表供审计或恢复。
		`CREATE TABLE IF NOT EXISTS memory_v8_migration_conflicts (
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			direction TEXT NOT NULL,
			source_table TEXT NOT NULL,
			source_id TEXT NOT NULL,
			target_table TEXT NOT NULL,
			target_id TEXT NOT NULL,
			conflict_type TEXT NOT NULL,
			source_payload TEXT NOT NULL,
			target_payload TEXT NOT NULL,
			merged_payload TEXT NOT NULL,
			schema_version INTEGER NOT NULL DEFAULT 8,
			created_at DATETIME NOT NULL
		)`,
		`CREATE INDEX IF NOT EXISTS idx_memory_v8_conflicts_direction
			ON memory_v8_migration_conflicts(direction, source_table, source_id)`,
		`CREATE INDEX IF NOT EXISTS idx_memory_items_recall
			ON memory_items(scope, status, kind, observed_at DESC)`,
		`CREATE INDEX IF NOT EXISTS idx_memory_items_observed
			ON memory_items(observed_at)`,
	}
}

const createMemoryItemsFTSAI = `CREATE TRIGGER memory_items_fts_ai AFTER INSERT ON memory_items BEGIN
	INSERT INTO memory_items_fts(rowid, content, tags) VALUES (new.rowid, new.content, new.tags);
END`

const createMemoryItemsFTSAD = `CREATE TRIGGER memory_items_fts_ad AFTER DELETE ON memory_items BEGIN
	DELETE FROM memory_items_fts WHERE rowid = old.rowid;
END`

const createMemoryItemsFTSAU = `CREATE TRIGGER memory_items_fts_au AFTER UPDATE OF content, tags ON memory_items BEGIN
	DELETE FROM memory_items_fts WHERE rowid = old.rowid;
	INSERT INTO memory_items_fts(rowid, content, tags) VALUES (new.rowid, new.content, new.tags);
END`

// memoryFTSIndexStatements 返回创建 FTS 表/触发器的语句；迁移与 Rebuild 共用同一套定义。
func memoryFTSIndexStatements(backfill bool) []string {
	statements := []string{
		`CREATE VIRTUAL TABLE IF NOT EXISTS memory_items_fts USING fts5(
			content,
			tags,
			tokenize='trigram'
		)`,
		createMemoryItemsFTSAI,
		createMemoryItemsFTSAD,
		createMemoryItemsFTSAU,
	}
	if backfill {
		statements = append(statements, `INSERT INTO memory_items_fts(rowid, content, tags)
			SELECT rowid, content, tags FROM memory_items`)
	}
	return statements
}
