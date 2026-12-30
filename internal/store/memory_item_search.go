package store

import (
	"fmt"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

// MemorySearchOptions 描述长期记忆检索的过滤条件。Kind/Status 为空表示不过滤；
// Scope 为空表示跨 scope（仅 review/admin 调用方应使用，回合内召回必须自行限制 scope）。
type MemorySearchOptions struct {
	Scope  string
	Query  string
	Kind   string
	Status string
	Since  time.Time
	Until  time.Time
	Limit  int
	// Diagnostic 请求返回有界的候选/过滤原因快照（不含正文与片段），供 Phase 10 调试使用。
	Diagnostic bool
}

// MemorySearchResult 是检索结果与索引健康信息的组合。Degraded 为 true 时表示
// FTS 索引缺失或触发器不完整，本次查询已降级为 LIKE 匹配，需要调用 RebuildMemoryItemFTS 修复。
type MemorySearchResult struct {
	Items          []MemoryItemRecord
	Degraded       bool
	DegradedReason string

	// Phase 10 诊断信息；仅在 Diagnostic=true 时填充，不包含 Content/Snippet。
	Candidates            []MemorySearchCandidate
	CandidatesTruncated   bool
	CandidateFilterCounts map[string]int
}

// MemorySearchCandidate 是检索诊断中的候选摘要。FilterReason 取 selected / filtered_status /
// filtered_kind / filtered_time / filtered_query / filtered_rank_or_limit。
type MemorySearchCandidate struct {
	ID               string
	Kind             string
	Status           string
	Source           string
	SourceEventID    string
	SourceMessageSeq int
	WriteSource      string
	ObservedAt       time.Time
	Score            float64
	ScoreKind        string // bm25 / term_frequency / store_score / none；跨算法分数不作直接比较
	Selected         bool
	FilterReason     string
}

const (
	defaultMemorySearchLimit = 5
	maxMemorySearchLimit     = 500
	maxMemoryQueryRunes      = 512
	maxMemoryDiagnosticScan  = 200
	maxMemoryCandidates      = 100
)

// SearchMemoryItems 是长期记忆检索的唯一入口：
//   - 先做 scope/status/kind/observed_at 硬过滤，再对候选做 FTS5/BM25 排名；
//   - 所有查询词以受控引号短语进入 MATCH，用户输入不会被解释为 FTS 运算符；
//   - 1–2 字符的短词（中文常见）无法被 trigram 分词命中，改用参数化 LIKE 并在 SQL 中按词频排序；
//   - FTS 表/触发器定义不完整、健康检查失败或 MATCH 查询失败时明确标记 Degraded 并回退 LIKE；
//   - 只有健康检查、FTS 查询和 LIKE 回退全部不可用时才返回错误，不静默丢结果。
func (s *Store) SearchMemoryItems(opts MemorySearchOptions) (MemorySearchResult, error) {
	res, err := s.searchMemoryItemsCore(opts)
	if err != nil || !opts.Diagnostic {
		return res, err
	}
	res.Candidates, res.CandidatesTruncated, res.CandidateFilterCounts = s.memorySearchDiagnostics(opts, res)
	return res, nil
}

func (s *Store) searchMemoryItemsCore(opts MemorySearchOptions) (MemorySearchResult, error) {
	scope := strings.TrimSpace(opts.Scope)
	query := strings.TrimSpace(opts.Query)
	rawKind := strings.TrimSpace(opts.Kind)
	status := strings.ToLower(strings.TrimSpace(opts.Status))

	if err := validateMemoryScope(scope); err != nil {
		return MemorySearchResult{}, err
	}
	if utf8.RuneCountInString(query) > maxMemoryQueryRunes {
		return MemorySearchResult{}, fmt.Errorf("memory query is too long (max %d runes)", maxMemoryQueryRunes)
	}
	for _, r := range query {
		if r == 0 || (unicode.IsControl(r) && !unicode.IsSpace(r)) {
			return MemorySearchResult{}, fmt.Errorf("memory query contains invalid control characters")
		}
	}

	kind := ""
	if rawKind != "" {
		if IsCanonicalMemoryKind(rawKind) {
			kind = strings.ToLower(rawKind)
		} else if normalized := normalizeMemoryKindRead(rawKind); normalized != "" {
			// 读取兼容：旧别名归一为规范类型。
			kind = normalized
		} else {
			return MemorySearchResult{}, fmt.Errorf("invalid memory kind filter %q; allowed memory kinds are fact, preference, episode, profile", opts.Kind)
		}
	}
	if status != "" && !ValidMemoryStatus(status) {
		return MemorySearchResult{}, fmt.Errorf("invalid memory status filter %q; allowed statuses are active, superseded, archived, deleted", opts.Status)
	}
	if !opts.Since.IsZero() && !opts.Until.IsZero() && opts.Since.After(opts.Until) {
		return MemorySearchResult{}, fmt.Errorf("invalid memory time range: since is after until")
	}
	limit := opts.Limit
	if limit <= 0 {
		limit = defaultMemorySearchLimit
	}
	if limit > maxMemorySearchLimit {
		limit = maxMemorySearchLimit
	}

	terms := strings.Fields(query)
	longTerms := make([]string, 0, len(terms))
	shortTerms := make([]string, 0, len(terms))
	for _, term := range terms {
		if utf8.RuneCountInString(term) >= 3 {
			longTerms = append(longTerms, term)
		} else {
			shortTerms = append(shortTerms, term)
		}
	}

	baseWhere, baseArgs := buildMemoryFilter(scope, status, kind, opts.Since, opts.Until)

	if len(longTerms) > 0 {
		ready, degradedReason := s.memoryFTSReady()
		if ready {
			items, ftsErr := s.searchMemoryItemsFTS(baseWhere, baseArgs, shortTerms, longTerms, limit)
			if ftsErr == nil {
				return MemorySearchResult{Items: items}, nil
			}
			degradedReason = fmt.Sprintf("memory FTS query failed; used LIKE fallback: %v", ftsErr)
		}
		items, err := s.searchMemoryItemsLike(baseWhere, baseArgs, terms, limit)
		if err != nil {
			return MemorySearchResult{Degraded: true, DegradedReason: degradedReason},
				fmt.Errorf("%s; LIKE fallback failed: %w", degradedReason, err)
		}
		return MemorySearchResult{
			Items:          items,
			Degraded:       true,
			DegradedReason: degradedReason,
		}, nil
	}

	items, err := s.searchMemoryItemsLike(baseWhere, baseArgs, terms, limit)
	if err != nil {
		return MemorySearchResult{}, err
	}
	return MemorySearchResult{Items: items}, nil
}

// buildMemoryFilter 构造硬过滤条件；返回的 WHERE 片段始终以 1 = 1 开头。
func buildMemoryFilter(scope, status, kind string, since, until time.Time) ([]string, []any) {
	where := []string{"1 = 1"}
	args := make([]any, 0, 5)
	if scope != "" {
		where = append(where, "scope = ?")
		args = append(args, scope)
	}
	if status != "" {
		where = append(where, "status = ?")
		args = append(args, status)
	}
	if kind != "" {
		where = append(where, "kind = ?")
		args = append(args, kind)
	}
	if !since.IsZero() {
		where = append(where, "julianday(observed_at) >= julianday(?)")
		args = append(args, dbTimeValue(since))
	}
	if !until.IsZero() {
		where = append(where, "julianday(observed_at) <= julianday(?)")
		args = append(args, dbTimeValue(until))
	}
	return where, args
}

func appendLikeTerms(where []string, args []any, terms []string) ([]string, []any) {
	for _, term := range terms {
		pattern := "%" + escapeLike(term) + "%"
		where = append(where, `(content LIKE ? ESCAPE '\' OR tags LIKE ? ESCAPE '\')`)
		args = append(args, pattern, pattern)
	}
	return where, args
}

func escapeLike(term string) string {
	r := strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`)
	return r.Replace(term)
}

// buildMemoryFTSQuery 把每个长词包成 FTS5 引号短语，短语内部的双引号按 FTS5 规则转义，
// 多个短语之间使用显式 AND。短词由 SQL LIKE 条件补充，避免 trigram 丢词。
func buildMemoryFTSQuery(longTerms []string) string {
	quoted := make([]string, 0, len(longTerms))
	for _, term := range longTerms {
		quoted = append(quoted, `"`+strings.ReplaceAll(term, `"`, `""`)+`"`)
	}
	return strings.Join(quoted, " AND ")
}

const memoryFTSTableDefinition = `CREATE VIRTUAL TABLE memory_items_fts USING fts5(content, tags, tokenize='trigram')`

func normalizeMemorySQLDefinition(definition string) string {
	// 去掉 SQL 中所有空白，避免 SQLite 保存/回显时对空格与换行做重排导致误判。
	return strings.Join(strings.Fields(strings.ToLower(definition)), "")
}

// memoryFTSReady 校验虚拟表列/分词器以及三个同步触发器的真实 SQL 定义，而不仅是名字计数。
// 健康检查自身失败也返回明确的降级原因，由调用方回退 LIKE，不把检查异常当作检索失败。
func (s *Store) memoryFTSReady() (bool, string) {
	rows, err := s.db.Query(`SELECT type, name, COALESCE(sql, '') FROM sqlite_master
		WHERE (type = 'table' AND name = 'memory_items_fts')
		   OR (type = 'trigger' AND name IN ('memory_items_fts_ai', 'memory_items_fts_ad', 'memory_items_fts_au'))`)
	if err != nil {
		return false, fmt.Sprintf("memory FTS health check failed; used LIKE fallback: %v", err)
	}
	definitions := make(map[string]string, 4)
	for rows.Next() {
		var objectType, name, definition string
		if err := rows.Scan(&objectType, &name, &definition); err != nil {
			_ = rows.Close()
			return false, fmt.Sprintf("memory FTS health check failed; used LIKE fallback: %v", err)
		}
		definitions[objectType+":"+name] = normalizeMemorySQLDefinition(definition)
	}
	if err := rows.Err(); err != nil {
		_ = rows.Close()
		return false, fmt.Sprintf("memory FTS health check failed; used LIKE fallback: %v", err)
	}
	if err := rows.Close(); err != nil {
		return false, fmt.Sprintf("memory FTS health check failed; used LIKE fallback: %v", err)
	}

	tableDefinition, ok := definitions["table:memory_items_fts"]
	if !ok {
		return false, "memory FTS virtual table is missing; used LIKE fallback"
	}
	if tableDefinition != normalizeMemorySQLDefinition(memoryFTSTableDefinition) {
		return false, "memory FTS virtual table definition is incompatible; used LIKE fallback"
	}
	for _, trigger := range []struct {
		name       string
		definition string
	}{
		{"memory_items_fts_ai", createMemoryItemsFTSAI},
		{"memory_items_fts_ad", createMemoryItemsFTSAD},
		{"memory_items_fts_au", createMemoryItemsFTSAU},
	} {
		actual, ok := definitions["trigger:"+trigger.name]
		if !ok {
			return false, fmt.Sprintf("memory FTS trigger %s is missing; used LIKE fallback", trigger.name)
		}
		if actual != normalizeMemorySQLDefinition(trigger.definition) {
			return false, fmt.Sprintf("memory FTS trigger %s definition is incompatible; used LIKE fallback", trigger.name)
		}
	}
	return true, ""
}

const memoryItemSelectFromFiltered = `SELECT f.id, f.scope, f.kind, f.content, f.tags, f.source, f.confidence, f.strength,
	f.use_count, f.success_count, f.failure_count, f.emotional_salience, f.last_used_at, f.created_at,
	f.status, f.source_event_id, f.source_message_seq, f.write_source, f.observed_at, f.updated_at,
	f.frozen, f.supersedes_id`

func (s *Store) searchMemoryItemsFTS(baseWhere []string, baseArgs []any, shortTerms, longTerms []string, limit int) ([]MemoryItemRecord, error) {
	where := append([]string(nil), baseWhere...)
	args := append([]any(nil), baseArgs...)
	where, args = appendLikeTerms(where, args, shortTerms)
	match := buildMemoryFTSQuery(longTerms)
	if match == "" {
		return nil, fmt.Errorf("memory FTS query is empty")
	}

	query := `WITH filtered AS MATERIALIZED (
		SELECT rowid AS fid, ` + memoryItemColumns + `
		FROM memory_items WHERE ` + strings.Join(where, " AND ") + `
	)
	` + memoryItemSelectFromFiltered + `,
		-bm25(memory_items_fts, 1.0, 0.6) AS score,
		snippet(memory_items_fts, 0, '[', ']', '…', 32) AS snippet
	FROM filtered f
	JOIN memory_items_fts ON memory_items_fts.rowid = f.fid
	WHERE memory_items_fts MATCH ?
	ORDER BY score DESC, f.strength DESC, COALESCE(julianday(f.observed_at), 0) DESC, f.id ASC
	LIMIT ?`
	args = append(args, match, limit)

	rows, err := s.db.Query(query, args...)
	if err != nil {
		return nil, fmt.Errorf("memory search fts: %w", err)
	}
	defer rows.Close()

	var out []MemoryItemRecord
	for rows.Next() {
		var r MemoryItemRecord
		var tagsJSON string
		var lastUsed, observedAt, updatedAt *time.Time
		var frozen int
		if err := rows.Scan(&r.ID, &r.Scope, &r.Kind, &r.Content, &tagsJSON, &r.Source,
			&r.Confidence, &r.Strength, &r.UseCount, &r.SuccessCount, &r.FailureCount,
			&r.EmotionalSalience, &lastUsed, &r.CreatedAt,
			&r.Status, &r.SourceEventID, &r.SourceMessageSeq, &r.WriteSource, &observedAt, &updatedAt,
			&frozen, &r.SupersedesID, &r.Score, &r.Snippet); err != nil {
			return nil, fmt.Errorf("scan memory fts result: %w", err)
		}
		r.Tags = decodeMemoryTags(tagsJSON)
		r.Frozen = frozen != 0
		if lastUsed != nil {
			r.LastUsedAt = *lastUsed
		}
		if observedAt != nil {
			r.ObservedAt = *observedAt
		}
		if updatedAt != nil {
			r.UpdatedAt = *updatedAt
		}
		if strings.TrimSpace(r.Snippet) == "" {
			r.Snippet = likeMemorySnippet(r.Content, longTerms, 80)
		}
		out = append(out, r)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate memory fts result: %w", err)
	}
	return out, nil
}

// likeScoreOrderSQL 在 SQLite 内计算与 Go 评分同口径的原始词频：content 每命中一次记 1，
// tags 命中的权重为 0.5。每次 replace 移除的字符数除以词长才是真实出现次数；先排序再
// LIMIT 可避免预取固定条数时漏掉低 strength 的高词频条目。lower() 在 SQLite 默认仅折叠
// ASCII，Go 侧使用同名口径的 asciiLower，避免非 ASCII 字符让 SQL 与 Score 排序相反。
func likeScoreOrderSQL(terms []string) (string, []any) {
	if len(terms) == 0 {
		return "0.0", nil
	}
	parts := make([]string, 0, len(terms))
	args := make([]any, 0, len(terms)*6)
	for _, term := range terms {
		parts = append(parts, `(CASE WHEN length(lower(?)) = 0 THEN 0 ELSE
			(length(lower(content)) - length(replace(lower(content), lower(?), ''))) * 1.0 / length(lower(?)) END)
			+ 0.5 * (CASE WHEN length(lower(?)) = 0 THEN 0 ELSE
			(length(lower(tags)) - length(replace(lower(tags), lower(?), ''))) * 1.0 / length(lower(?)) END)`)
		args = append(args, term, term, term, term, term, term)
	}
	return strings.Join(parts, " + "), args
}

// searchMemoryItemsLike 是短词与 FTS 降级路径：SQL 负责硬过滤、LIKE 命中的并集和词频排序，
// 查回结果后再填充 Go Score 与高亮 Snippet，语义与 FTS 路径保持一致。
func (s *Store) searchMemoryItemsLike(baseWhere []string, baseArgs []any, terms []string, limit int) ([]MemoryItemRecord, error) {
	where := append([]string(nil), baseWhere...)
	args := append([]any(nil), baseArgs...)
	where, args = appendLikeTerms(where, args, terms)
	scoreOrder, scoreArgs := likeScoreOrderSQL(terms)
	args = append(args, scoreArgs...)

	query := `SELECT ` + memoryItemColumns + `
		FROM memory_items WHERE ` + strings.Join(where, " AND ") + `
		ORDER BY (` + scoreOrder + `) DESC, strength DESC, COALESCE(julianday(observed_at), 0) DESC, id ASC
		LIMIT ?`
	args = append(args, limit)

	rows, err := s.db.Query(query, args...)
	if err != nil {
		return nil, fmt.Errorf("memory search like: %w", err)
	}
	defer rows.Close()
	var items []MemoryItemRecord
	for rows.Next() {
		var item MemoryItemRecord
		tagsJSON, err := scanMemoryItemRowWithTags(rows, &item)
		if err != nil {
			return nil, fmt.Errorf("memory search like: scan item: %w", err)
		}
		item.Score = scoreLikeMemory(item.Content, tagsJSON, terms)
		item.Snippet = likeMemorySnippet(item.Content, terms, 80)
		items = append(items, item)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("memory search like: iterate items: %w", err)
	}
	return items, nil
}

func scoreLikeMemory(content, rawTags string, terms []string) float64 {
	lowerContent := asciiLower(content)
	lowerTags := asciiLower(rawTags)
	score := 0.0
	for _, term := range terms {
		lt := asciiLower(term)
		if lt == "" {
			continue
		}
		score += float64(strings.Count(lowerContent, lt))
		score += 0.5 * float64(strings.Count(lowerTags, lt))
	}
	return score
}

// asciiLower 与 SQLite 内建 lower() 的默认语义一致：只折叠 ASCII A-Z，非 ASCII 保持不变。
func asciiLower(value string) string {
	return strings.Map(func(r rune) rune {
		if r >= 'A' && r <= 'Z' {
			return r + ('a' - 'A')
		}
		return r
	}, value)
}

// likeMemorySnippet 构造与 FTS snippet() 风格一致的截断片段：命中片段用方括号高亮，
// 截断处用省略号标记。没有命中内容时退化为普通截断。
func likeMemorySnippet(content string, terms []string, maxRunes int) string {
	if maxRunes <= 0 {
		maxRunes = 80
	}
	runes := []rune(content)
	if len(runes) == 0 {
		return ""
	}
	lowerRunes := []rune(asciiLower(content))
	start, matchLen := -1, 0
	for _, term := range terms {
		tr := []rune(asciiLower(term))
		if len(tr) == 0 {
			continue
		}
		if idx := indexRunes(lowerRunes, tr); idx >= 0 {
			start, matchLen = idx, len(tr)
			break
		}
	}
	if start < 0 {
		return truncateRunesWithEllipsis(content, maxRunes)
	}
	winStart := start - maxRunes/3
	if winStart < 0 {
		winStart = 0
	}
	winEnd := winStart + maxRunes
	if winEnd > len(runes) {
		winEnd = len(runes)
		winStart = winEnd - maxRunes
		if winStart < 0 {
			winStart = 0
		}
	}
	if start+matchLen > winEnd {
		winEnd = start + matchLen
		winStart = winEnd - maxRunes
		if winStart < 0 {
			winStart = 0
		}
	}
	var b strings.Builder
	if winStart > 0 {
		b.WriteString("…")
	}
	b.WriteString(string(runes[winStart:start]))
	b.WriteString("[")
	b.WriteString(string(runes[start : start+matchLen]))
	b.WriteString("]")
	b.WriteString(string(runes[start+matchLen : winEnd]))
	if winEnd < len(runes) {
		b.WriteString("…")
	}
	return b.String()
}

func indexRunes(haystack, needle []rune) int {
	if len(needle) == 0 || len(needle) > len(haystack) {
		return -1
	}
	for i := 0; i+len(needle) <= len(haystack); i++ {
		matched := true
		for j := range needle {
			if haystack[i+j] != needle[j] {
				matched = false
				break
			}
		}
		if matched {
			return i
		}
	}
	return -1
}

func truncateRunesWithEllipsis(s string, maxRunes int) string {
	runes := []rune(s)
	if len(runes) <= maxRunes {
		return s
	}
	if maxRunes <= 1 {
		return "…"
	}
	return string(runes[:maxRunes-1]) + "…"
}

// RebuildMemoryItemFTS 在单个事务内重建 FTS5 索引与同步触发器，并回填全部长期记忆。
// 用于迁移修复、索引损坏或触发器丢失后的显式恢复路径。
func (s *Store) RebuildMemoryItemFTS() error {
	tx, err := s.db.Begin()
	if err != nil {
		return fmt.Errorf("begin rebuild memory fts: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	drops := []string{
		`DROP TRIGGER IF EXISTS memory_items_fts_ai`,
		`DROP TRIGGER IF EXISTS memory_items_fts_ad`,
		`DROP TRIGGER IF EXISTS memory_items_fts_au`,
		`DROP TABLE IF EXISTS memory_items_fts`,
	}
	for _, stmt := range append(drops, memoryFTSIndexStatements(true)...) {
		if _, err := tx.Exec(stmt); err != nil {
			return fmt.Errorf("rebuild memory fts: %w", err)
		}
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit rebuild memory fts: %w", err)
	}
	return nil
}

func (s *Store) memorySearchDiagnostics(opts MemorySearchOptions, result MemorySearchResult) ([]MemorySearchCandidate, bool, map[string]int) {
	selected := result.Items
	scope := strings.TrimSpace(opts.Scope)
	query := strings.TrimSpace(opts.Query)
	terms := strings.Fields(query)
	status := strings.ToLower(strings.TrimSpace(opts.Status))
	kind := strings.TrimSpace(opts.Kind)
	if kind != "" {
		if normalized := normalizeMemoryKindRead(kind); normalized != "" {
			kind = normalized
		}
	}
	counts := map[string]int{}
	selectedByID := make(map[string]MemoryItemRecord, len(selected))
	for _, item := range selected {
		selectedByID[item.ID] = item
	}
	selectedScoreKind := "none"
	if len(terms) > 0 {
		selectedScoreKind = "term_frequency"
		for _, term := range terms {
			if utf8.RuneCountInString(term) >= 3 && !result.Degraded {
				selectedScoreKind = "bm25"
				break
			}
		}
	}
	candidates := make([]MemorySearchCandidate, 0, len(selected)+16)
	for _, item := range selected {
		candidates = append(candidates, memoryCandidateFromRecord(item, true, "selected", item.Score, selectedScoreKind))
	}
	counts["selected"] = len(selected)
	truncated := len(selected) > maxMemoryCandidates
	if len(candidates) > maxMemoryCandidates {
		candidates = candidates[:maxMemoryCandidates]
	}
	if scope == "" {
		return candidates, truncated, counts
	}
	rows, err := s.db.Query(`SELECT `+memoryItemColumns+` FROM memory_items
		WHERE scope = ?
		ORDER BY COALESCE(julianday(observed_at), 0) DESC, id ASC
		LIMIT ?`, scope, maxMemoryDiagnosticScan+1)
	if err != nil {
		return candidates, true, counts
	}
	defer rows.Close()
	scanned := 0
	for rows.Next() {
		if scanned >= maxMemoryDiagnosticScan {
			truncated = true
			continue
		}
		var item MemoryItemRecord
		tagsJSON, err := scanMemoryItemRowWithTags(rows, &item)
		if err != nil {
			return candidates, true, counts
		}
		scanned++
		if _, ok := selectedByID[item.ID]; ok {
			continue
		}
		reason := classifyMemoryDiagnosticFilter(item, tagsJSON, status, kind, opts.Since, opts.Until, terms)
		counts[reason]++
		if len(candidates) >= maxMemoryCandidates {
			truncated = true
			continue
		}
		candidates = append(candidates, memoryCandidateFromRecord(item, false, reason,
			scoreLikeMemory(item.Content, tagsJSON, terms), "term_frequency"))
	}
	if rows.Err() != nil {
		truncated = true
	}
	return candidates, truncated, counts
}

func memoryCandidateFromRecord(item MemoryItemRecord, selected bool, reason string, score float64, scoreKind string) MemorySearchCandidate {
	return MemorySearchCandidate{
		ID:               item.ID,
		Kind:             item.Kind,
		Status:           item.Status,
		Source:           item.Source,
		SourceEventID:    item.SourceEventID,
		SourceMessageSeq: item.SourceMessageSeq,
		WriteSource:      item.WriteSource,
		ObservedAt:       item.ObservedAt,
		Score:            score,
		ScoreKind:        scoreKind,
		Selected:         selected,
		FilterReason:     reason,
	}
}

func classifyMemoryDiagnosticFilter(item MemoryItemRecord, tagsJSON, status, kind string, since, until time.Time, terms []string) string {
	if status != "" && strings.ToLower(strings.TrimSpace(item.Status)) != status {
		return "filtered_status"
	}
	if kind != "" && item.Kind != kind {
		return "filtered_kind"
	}
	if !since.IsZero() || !until.IsZero() {
		if item.ObservedAt.IsZero() {
			return "filtered_time"
		}
		if !since.IsZero() && item.ObservedAt.Before(since) {
			return "filtered_time"
		}
		if !until.IsZero() && item.ObservedAt.After(until) {
			return "filtered_time"
		}
	}
	if len(terms) > 0 {
		// 与检索 SQL 同口径：对原始 tags JSON 做 ASCII-only lower + 字面子串匹配，
		// 避免 JSON 标点丢失或 Unicode 折叠让诊断原因与实际 WHERE 条件相反。
		content := asciiLower(item.Content)
		tags := asciiLower(tagsJSON)
		for _, term := range terms {
			needle := asciiLower(term)
			if needle != "" && !strings.Contains(content, needle) && !strings.Contains(tags, needle) {
				return "filtered_query"
			}
		}
	}
	return "filtered_rank_or_limit"
}
