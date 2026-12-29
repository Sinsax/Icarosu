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
