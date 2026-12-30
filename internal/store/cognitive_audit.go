package store

import (
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"fmt"
	"regexp"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"icarosu/internal/sdk"
)

const (
	maxAuditReasonRunes = 200
	defaultAuditLimit   = 50
	maxAuditLimit       = 200
)

var (
	auditCredentialAssignPattern = regexp.MustCompile(`(?i)["']?(?:[A-Za-z0-9]+_)*(?:password|passwd|pwd|token|secret|api[\s_-]*key|access[\s_-]*token|refresh[\s_-]*token|authorization|private[\s_-]*key)[A-Za-z0-9_-]*["']?\s*[:=：]\s*(?:"(?:\\.|[^"\\])*"|'(?:\\.|[^'\\])*'|[^,，;；\r\n}\]]+)`)
	auditCredentialPattern       = regexp.MustCompile(`(?i)(?:[A-Za-z0-9]+_)*(?:password|passwd|pwd|token|secret|api[\s_-]*key|access[\s_-]*token|refresh[\s_-]*token|authorization|private[\s_-]*key)\b(?:\s*is\s*|\s+)[^\s,，;；]+`)
	auditAuthSchemePattern       = regexp.MustCompile(`(?i)\b(?:Bearer|Basic)\s+[^\s,，;；]+`)
	auditKnownTokenPattern       = regexp.MustCompile(`(?i)\b(?:sk|pk|gh[pousr]|github_pat|glpat|xox[baprs])[-_][A-Za-z0-9_-]{8,}\b|\bAKIA[0-9A-Z]{16}\b`)
	auditPrivateKeyPattern       = regexp.MustCompile(`(?i)-----BEGIN [A-Z0-9 ]*PRIVATE KEY-----`)
	auditHexPattern              = regexp.MustCompile(`^[0-9a-f]{12}$`)
)

// cognitiveAuditInsert 是写入审计表的内部行。它刻意不包含条目正文。
type cognitiveAuditInsert struct {
	Domain           string
	Action           string
	Scope            string
	TargetID         string
	RelatedID        string
	SupersedesID     string
	BeforeStatus     string
	AfterStatus      string
	SourceEventID    string
	SourceMessageSeq int
	ActorID          string
	Reason           string
	CrossScope       bool
	CreatedAt        time.Time
}

func insertCognitiveAuditTx(tx *sql.Tx, a cognitiveAuditInsert, forbiddenBodies ...string) (int64, error) {
	if a.SourceMessageSeq < 0 {
		return 0, fmt.Errorf("cognitive audit source_message_seq must not be negative")
	}
	if a.CreatedAt.IsZero() {
		a.CreatedAt = time.Now()
	}
	cross := 0
	if a.CrossScope {
		cross = 1
	}
	forbidden := append([]string(nil), forbiddenBodies...)
	if strings.TrimSpace(a.ActorID) != "" {
		forbidden = append(forbidden, a.ActorID)
	}
	res, err := tx.Exec(`
		INSERT INTO cognitive_governance_audits
			(domain, action, scope, target_id, related_id, supersedes_id,
			 before_status, after_status, source_event_id, source_message_seq,
			 actor_ref, reason, cross_scope, created_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
	`, strings.TrimSpace(a.Domain), strings.TrimSpace(a.Action), strings.TrimSpace(a.Scope),
		strings.TrimSpace(a.TargetID), strings.TrimSpace(a.RelatedID), strings.TrimSpace(a.SupersedesID),
		strings.TrimSpace(a.BeforeStatus), strings.TrimSpace(a.AfterStatus),
		truncateAuditRunes(strings.TrimSpace(a.SourceEventID), 256), a.SourceMessageSeq,
		cognitiveActorRef(a.ActorID), sanitizeAuditReason(a.Reason, forbidden...),
		cross, dbTimeValue(a.CreatedAt))
	if err != nil {
		return 0, fmt.Errorf("insert cognitive governance audit: %w", err)
	}
	id, err := res.LastInsertId()
	if err != nil {
		return 0, fmt.Errorf("read cognitive governance audit id: %w", err)
	}
	return id, nil
}

// cognitiveActorRef 只保存操作者标识的短摘要，保证审计可关联但不保存完整 ActorID。
func cognitiveActorRef(actorID string) string {
	actorID = strings.TrimSpace(actorID)
	if actorID == "" {
		return ""
	}
	sum := sha256.Sum256([]byte(actorID))
	return hex.EncodeToString(sum[:])[:12]
}

// sanitizeAuditReason 过滤凭证、完整条目正文和控制字符，并截断到 200 runes。
func sanitizeAuditReason(reason string, forbiddenBodies ...string) string {
	reason = strings.TrimSpace(reason)
	if reason == "" {
		return ""
	}
	if auditPrivateKeyPattern.MatchString(reason) {
		return "[REDACTED: private key material]"
	}
	for _, body := range forbiddenBodies {
		body = strings.TrimSpace(body)
		if body == "" {
			continue
		}
		reason = strings.ReplaceAll(reason, body, "[REDACTED: sensitive]")
	}
	reason = auditCredentialAssignPattern.ReplaceAllString(reason, "[REDACTED: credential]")
	reason = auditAuthSchemePattern.ReplaceAllString(reason, "[REDACTED: auth]")
	reason = auditCredentialPattern.ReplaceAllString(reason, "[REDACTED: credential]")
	reason = auditKnownTokenPattern.ReplaceAllString(reason, "[REDACTED: token]")
	reason = strings.Map(func(r rune) rune {
		switch {
		case r == '\n' || r == '\r' || r == '\t':
			return ' '
		case unicode.IsControl(r):
			return -1
		default:
			return r
		}
	}, reason)
	reason = strings.Join(strings.Fields(reason), " ")
	reason = truncateAuditRunes(reason, maxAuditReasonRunes)
	return strings.TrimSpace(reason)
}

func truncateAuditRunes(s string, limit int) string {
	if limit <= 0 || utf8.RuneCountInString(s) <= limit {
		return s
	}
	runes := []rune(s)
	if limit == 1 {
		return "…"
	}
	return string(runes[:limit-1]) + "…"
}

func normalizeStoredActorRef(raw string) string {
	raw = strings.ToLower(strings.TrimSpace(raw))
	if raw == "" {
		return ""
	}
	if auditHexPattern.MatchString(raw) && strings.ContainsAny(raw, "abcdef") {
		return raw
	}
	// 防御性兜底：若旧数据/人工改库写入了完整标识（包括 12 位纯数字 ID），读取时重新摘要，
	// 绝不透出原值；正常摘要通常包含 a-f，纯数字形式不可能是合法摘要的可信约定。
	return cognitiveActorRef(raw)
}

func validCognitiveDomain(domain string) bool {
	switch strings.ToLower(strings.TrimSpace(domain)) {
	case "", "memory", "learning":
		return true
	default:
		return false
	}
}

// ListCognitiveAudits 只读查询脱敏审计记录；scope 为空时用于管理员跨 scope 排查。
func (s *Store) ListCognitiveAudits(filter sdk.CognitiveAuditFilter) ([]sdk.CognitiveAudit, error) {
	domain := strings.ToLower(strings.TrimSpace(filter.Domain))
	if !validCognitiveDomain(domain) {
		return nil, fmt.Errorf("invalid cognitive audit domain %q; allowed domains are memory and learning", filter.Domain)
	}
	scope := strings.TrimSpace(filter.Scope)
	if err := validateMemoryScope(scope); err != nil {
		return nil, err
	}
	targetID := strings.TrimSpace(filter.TargetID)
	if len([]rune(targetID)) > 256 {
		return nil, fmt.Errorf("cognitive audit target_id is too long")
	}
	for _, r := range targetID {
		if r == 0 || unicode.IsControl(r) {
			return nil, fmt.Errorf("cognitive audit target_id contains invalid control characters")
		}
	}
	limit := filter.Limit
	if limit <= 0 {
		limit = defaultAuditLimit
	}
	if limit > maxAuditLimit {
		limit = maxAuditLimit
	}

	sqlText := `SELECT id, domain, action, scope, target_id, related_id, supersedes_id,
		before_status, after_status, source_event_id, source_message_seq,
		actor_ref, reason, cross_scope, created_at
		FROM cognitive_governance_audits WHERE 1 = 1`
	args := make([]any, 0, 4)
	if domain != "" {
		sqlText += ` AND domain = ?`
		args = append(args, domain)
	}
	if scope != "" {
		sqlText += ` AND scope = ?`
		args = append(args, scope)
	}
	if targetID != "" {
		sqlText += ` AND (target_id = ? OR related_id = ? OR supersedes_id = ?)`
		args = append(args, targetID, targetID, targetID)
	}
	if filter.CrossScope != nil {
		if *filter.CrossScope {
			sqlText += ` AND cross_scope = 1`
		} else {
			sqlText += ` AND cross_scope = 0`
		}
	}
	sqlText += ` ORDER BY created_at DESC, id DESC LIMIT ?`
	args = append(args, limit)

	rows, err := s.db.Query(sqlText, args...)
	if err != nil {
		return nil, fmt.Errorf("list cognitive audits: %w", err)
	}
	defer rows.Close()
	out := make([]sdk.CognitiveAudit, 0)
	for rows.Next() {
		var a sdk.CognitiveAudit
		var cross int
		var createdRaw any
		if err := rows.Scan(&a.ID, &a.Domain, &a.Action, &a.Scope, &a.TargetID, &a.RelatedID,
			&a.SupersedesID, &a.BeforeStatus, &a.AfterStatus, &a.SourceEventID,
			&a.SourceMessageSeq, &a.ActorRef, &a.Reason, &cross, &createdRaw); err != nil {
			return nil, fmt.Errorf("scan cognitive audit: %w", err)
		}
		if created, ok := memoryTimeValue(createdRaw); ok {
			a.CreatedAt = created
		}
		a.ActorRef = normalizeStoredActorRef(a.ActorRef)
		a.Reason = sanitizeAuditReason(a.Reason)
		a.CrossScope = cross != 0
		out = append(out, a)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate cognitive audits: %w", err)
	}
	return out, nil
}

// CognitiveAuditMetrics 返回可直接并入 /metrics 的认知治理计数；字段只有数字，不含审计文本。
func (s *Store) CognitiveAuditMetrics() (map[string]int64, error) {
	rows, err := s.db.Query(`SELECT domain, action, COUNT(*) FROM cognitive_governance_audits GROUP BY domain, action`)
	if err != nil {
		return nil, fmt.Errorf("aggregate cognitive audit metrics: %w", err)
	}
	defer rows.Close()
	metrics := map[string]int64{
		"cognitive_audits_total":          0,
		"cognitive_corrections_total":     0,
		"cognitive_forgets_total":         0,
		"cognitive_restores_total":        0,
		"cognitive_teach_total":           0,
		"cognitive_reviews_total":         0,
		"cognitive_saves_total":           0,
		"cognitive_extracts_total":        0,
		"cognitive_memory_audits_total":   0,
		"cognitive_learning_audits_total": 0,
	}
	for rows.Next() {
		var domain, action string
		var count int64
		if err := rows.Scan(&domain, &action, &count); err != nil {
			return nil, fmt.Errorf("scan cognitive audit metrics: %w", err)
		}
		metrics["cognitive_audits_total"] += count
		switch strings.ToLower(strings.TrimSpace(action)) {
		case "correct":
			metrics["cognitive_corrections_total"] += count
		case "forget":
			metrics["cognitive_forgets_total"] += count
		case "restore":
			metrics["cognitive_restores_total"] += count
		case "teach":
			metrics["cognitive_teach_total"] += count
		case "review":
			metrics["cognitive_reviews_total"] += count
		case "save":
			metrics["cognitive_saves_total"] += count
		case "extract":
			metrics["cognitive_extracts_total"] += count
		}
		if strings.EqualFold(domain, "memory") {
			metrics["cognitive_memory_audits_total"] += count
		} else if strings.EqualFold(domain, "learning") {
			metrics["cognitive_learning_audits_total"] += count
		}
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate cognitive audit metrics: %w", err)
	}
	var crossScope int64
	if err := s.db.QueryRow(`SELECT COUNT(*) FROM cognitive_governance_audits WHERE cross_scope = 1`).Scan(&crossScope); err != nil {
		return nil, fmt.Errorf("count cross-scope cognitive audits: %w", err)
	}
	metrics["cognitive_cross_scope_audits_total"] = crossScope
	return metrics, nil
}
