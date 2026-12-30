package store

import (
	"fmt"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"icarosu/internal/sdk"
)

func rawCognitiveAuditCells(t *testing.T, st *Store) []string {
	t.Helper()
	rows, err := st.db.Query(`
		SELECT id, domain, action, scope, target_id, related_id, supersedes_id,
		       before_status, after_status, source_event_id, source_message_seq,
		       actor_ref, reason, cross_scope, created_at
		FROM cognitive_governance_audits
		ORDER BY id ASC
	`)
	if err != nil {
		t.Fatalf("query raw cognitive audits: %v", err)
	}
	defer rows.Close()
	columns, err := rows.Columns()
	if err != nil {
		t.Fatalf("raw audit columns: %v", err)
	}
	var cells []string
	for rows.Next() {
		values := make([]any, len(columns))
		dest := make([]any, len(columns))
		for i := range values {
			dest[i] = &values[i]
		}
		if err := rows.Scan(dest...); err != nil {
			t.Fatalf("scan raw cognitive audit: %v", err)
		}
		for _, value := range values {
			cells = append(cells, fmt.Sprint(value))
		}
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("iterate raw cognitive audits: %v", err)
	}
	return cells
}

func assertNoAuditSubstrings(t *testing.T, text string, forbidden ...string) {
	t.Helper()
	lower := strings.ToLower(text)
	for _, raw := range forbidden {
		needle := strings.ToLower(strings.TrimSpace(raw))
		if needle == "" {
			continue
		}
		if strings.Contains(lower, needle) {
			t.Errorf("audit data leaked sensitive substring %q in %q", raw, text)
		}
	}
}

func TestCognitiveAuditSanitizesSensitiveFieldsAndTruncatesReason(t *testing.T) {
	st, _ := openGovernanceStore(t)
	scope := "qq:group:audit-sanitize"
	const actorID = "audit-actor-full-identifier@example.test"
	const oldBody = "CANARY_BODY_ORIGINAL_ALPHA_01"
	const newBody = "CANARY_BODY_CORRECTED_BETA_02"
	const keyBody = "MIIE_PRIVATE_KEY_MATERIAL_DO_NOT_STORE_0123456789"

	oldID := saveGovernanceMemory(t, st, MemoryItemRecord{
		Scope: scope, Kind: MemoryKindFact, Content: oldBody, Status: MemoryStatusActive,
	})
	credentialReason := fmt.Sprintf(
		"纠偏 %s -> %s; password=hunter2 passwd=pass2 token=tok-secret-9 secret=secret-value-8 api_key=api-key-7 Bearer bearer-token-6",
		oldBody, newBody,
	)
	correctResult, err := st.CorrectMemory(sdk.MemoryGovernanceRequest{
		Scope: scope, TargetID: oldID, Content: newBody, Reason: credentialReason,
		ActorID: actorID, Confirm: true,
	})
	if err != nil {
		t.Fatalf("credential audit correction: %v", err)
	}

	keyTarget := saveGovernanceMemory(t, st, MemoryItemRecord{
		Scope: scope, Kind: MemoryKindFact, Content: "私钥审计测试原条目", Status: MemoryStatusActive,
	})
	keyResult, err := st.CorrectMemory(sdk.MemoryGovernanceRequest{
		Scope: scope, TargetID: keyTarget, Content: "私钥审计测试新条目",
		Reason:  "材料 -----BEGIN PRIVATE KEY-----\n" + keyBody + "\n-----END PRIVATE KEY-----",
		ActorID: actorID, Confirm: true,
	})
	if err != nil {
		t.Fatalf("private-key audit correction: %v", err)
	}

	longTarget := saveGovernanceMemory(t, st, MemoryItemRecord{
		Scope: scope, Kind: MemoryKindFact, Content: "超长原因审计测试", Status: MemoryStatusActive,
	})
	longReason := strings.Repeat("密", 260)
	longResult, err := st.ForgetMemory(sdk.MemoryTargetRequest{
		Scope: scope, TargetID: longTarget, Reason: longReason, ActorID: actorID, Confirm: true,
	})
	if err != nil {
		t.Fatalf("long-reason audit forget: %v", err)
	}

	if got := governanceCount(t, st, `SELECT COUNT(*) FROM cognitive_governance_audits`); got != 3 {
		t.Fatalf("audit row count = %d, want 3", got)
	}
	rawCells := rawCognitiveAuditCells(t, st)
	if len(rawCells) == 0 {
		t.Fatal("raw audit scan returned no cells")
	}
	assertNoAuditSubstrings(t, strings.Join(rawCells, "\n"),
		"hunter2", "pass2", "tok-secret-9", "secret-value-8", "api-key-7", "bearer-token-6",
		"BEGIN PRIVATE KEY", keyBody,
		oldBody, newBody, actorID,
		"password", "passwd", "token", "secret", "api_key",
	)

	rows, err := st.db.Query(`SELECT actor_ref FROM cognitive_governance_audits ORDER BY id ASC`)
	if err != nil {
		t.Fatalf("query raw audit actor refs: %v", err)
	}
	actorRefs := 0
	for rows.Next() {
		var actorRef string
		if err := rows.Scan(&actorRef); err != nil {
			_ = rows.Close()
			t.Fatalf("scan raw actor ref: %v", err)
		}
		actorRefs++
		if !governanceActorRefValid(actorRef) || actorRef == actorID || strings.Contains(strings.ToLower(actorRef), "audit-actor") {
			_ = rows.Close()
			t.Fatalf("raw actor_ref leaked or is malformed: %q", actorRef)
		}
	}
	if err := rows.Err(); err != nil {
		_ = rows.Close()
		t.Fatalf("iterate raw actor refs: %v", err)
	}
	if err := rows.Close(); err != nil {
		t.Fatalf("close raw actor refs: %v", err)
	}
	if actorRefs != 3 {
		t.Fatalf("raw actor ref count = %d, want 3", actorRefs)
	}

	columnRows, err := st.db.Query(`SELECT name FROM pragma_table_info('cognitive_governance_audits')`)
	if err != nil {
		t.Fatalf("inspect audit table columns: %v", err)
	}
	for columnRows.Next() {
		var name string
		if err := columnRows.Scan(&name); err != nil {
			_ = columnRows.Close()
			t.Fatalf("scan audit column name: %v", err)
		}
		switch strings.ToLower(name) {
		case "content", "title", "body", "payload":
			_ = columnRows.Close()
			t.Fatalf("audit table unexpectedly has body-like column %q", name)
		}
	}
	if err := columnRows.Err(); err != nil {
		_ = columnRows.Close()
		t.Fatalf("iterate audit columns: %v", err)
	}
	if err := columnRows.Close(); err != nil {
		t.Fatalf("close audit columns: %v", err)
	}

	var rawLongReason string
	if err := st.db.QueryRow(`SELECT reason FROM cognitive_governance_audits WHERE id = ?`, longResult.AuditID).Scan(&rawLongReason); err != nil {
		t.Fatalf("load long raw audit reason: %v", err)
	}
	if got := utf8.RuneCountInString(rawLongReason); got != 200 {
		t.Fatalf("truncated audit reason runes = %d, want 200", got)
	}
	if !strings.HasSuffix(rawLongReason, "…") {
		t.Fatalf("truncated audit reason lacks ellipsis: %q", rawLongReason)
	}
	if strings.Contains(rawLongReason, longReason) {
		t.Fatal("raw audit reason retained the untruncated original")
	}

	var rawCredentialReason string
	if err := st.db.QueryRow(`SELECT reason FROM cognitive_governance_audits WHERE id = ?`, correctResult.AuditID).Scan(&rawCredentialReason); err != nil {
		t.Fatalf("load raw credential audit reason: %v", err)
	}
	if strings.TrimSpace(rawCredentialReason) == "" || !strings.Contains(rawCredentialReason, "REDACTED") {
		t.Fatalf("credential audit reason was not marked redacted: %q", rawCredentialReason)
	}
	var rawKeyReason string
	if err := st.db.QueryRow(`SELECT reason FROM cognitive_governance_audits WHERE id = ?`, keyResult.AuditID).Scan(&rawKeyReason); err != nil {
		t.Fatalf("load raw private-key audit reason: %v", err)
	}
	if strings.TrimSpace(rawKeyReason) == "" || !strings.Contains(rawKeyReason, "REDACTED") {
		t.Fatalf("private-key audit reason was not marked redacted: %q", rawKeyReason)
	}

	audits, err := st.ListCognitiveAudits(sdk.CognitiveAuditFilter{Scope: scope, Limit: 10})
	if err != nil {
		t.Fatalf("read back sanitized audits: %v", err)
	}
	if len(audits) != 3 {
		t.Fatalf("sanitized audit readback count = %d, want 3", len(audits))
	}
	var readback strings.Builder
	for _, audit := range audits {
		readback.WriteString(audit.ActorRef)
		readback.WriteByte('\n')
		readback.WriteString(audit.Reason)
		readback.WriteByte('\n')
		if !governanceActorRefValid(audit.ActorRef) {
			t.Fatalf("readback actor_ref malformed: %q", audit.ActorRef)
		}
		if utf8.RuneCountInString(audit.Reason) > 200 {
			t.Fatalf("readback reason exceeds 200 runes: %d", utf8.RuneCountInString(audit.Reason))
		}
	}
	assertNoAuditSubstrings(t, readback.String(),
		"hunter2", "tok-secret-9", "secret-value-8", "api-key-7", "bearer-token-6",
		"BEGIN PRIVATE KEY", keyBody, oldBody, newBody, actorID,
	)
}

func TestListCognitiveAuditsFiltersAndLimit(t *testing.T) {
	st, _ := openGovernanceStore(t)
	scopeA := "qq:group:audit-filter-a"
	scopeB := "qq:group:audit-filter-b"
	const actor = "audit-filter-actor"

	memoryBase := saveGovernanceMemory(t, st, MemoryItemRecord{
		Scope: scopeA, Kind: MemoryKindFact, Content: "审计过滤记忆基础", Status: MemoryStatusActive,
	})
	memoryCorrected, err := st.CorrectMemory(sdk.MemoryGovernanceRequest{
		Scope: scopeA, TargetID: memoryBase, Content: "审计过滤记忆纠正", ActorID: actor, Confirm: true,
	})
	if err != nil {
		t.Fatalf("setup memory correction audit: %v", err)
	}
	memoryForget := saveGovernanceMemory(t, st, MemoryItemRecord{
		Scope: scopeB, Kind: MemoryKindFact, Content: "审计过滤跨 scope 遗忘", Status: MemoryStatusActive,
	})
	if _, err := st.ForgetMemory(sdk.MemoryTargetRequest{
		Scope: scopeA, TargetID: memoryForget, ActorID: actor, ActorIsAdmin: true, CrossScope: true, Confirm: true,
	}); err != nil {
		t.Fatalf("setup cross-scope memory forget audit: %v", err)
	}
	_, _, err = st.SaveLearningItemAudited(LearningItemRecord{
		Scope: scopeA, Kind: LearningKindSkill, Title: "审计过滤学习", Content: "审计过滤学习基础",
		Confidence: 0.7, Status: LearningStatusActive,
	}, sdk.CognitiveAuditOptions{Action: "teach", Scope: scopeA, ActorID: actor})
	if err != nil {
		t.Fatalf("setup learning teach audit: %v", err)
	}
	learningCross := saveGovernanceLearning(t, st, LearningItemRecord{
		Scope: scopeB, Kind: LearningKindExpression, Title: "跨 scope 审核", Content: "审计过滤跨 scope 审核学习",
		Confidence: 0.7, Status: LearningStatusActive,
	})
	if _, err := st.SetLearningStatusAudited(learningCross, LearningStatusArchived, sdk.CognitiveAuditOptions{
		Action: "review", Scope: scopeA, ActorID: actor, ActorIsAdmin: true, CrossScope: true, Confirm: true,
	}); err != nil {
		t.Fatalf("setup cross-scope learning status audit: %v", err)
	}

	all, err := st.ListCognitiveAudits(sdk.CognitiveAuditFilter{Limit: 100})
	if err != nil {
		t.Fatalf("list all audits: %v", err)
	}
	if len(all) != 4 {
		t.Fatalf("all audit count = %d, want 4: %+v", len(all), all)
	}

	memoryOnly, err := st.ListCognitiveAudits(sdk.CognitiveAuditFilter{Domain: "  MEMORY  ", Limit: 100})
	if err != nil || len(memoryOnly) != 2 {
		t.Fatalf("memory domain filter = %+v err=%v", memoryOnly, err)
	}
	for _, audit := range memoryOnly {
		if audit.Domain != "memory" {
			t.Fatalf("domain filter leaked %q", audit.Domain)
		}
	}
	learningOnly, err := st.ListCognitiveAudits(sdk.CognitiveAuditFilter{Domain: "learning", Limit: 100})
	if err != nil || len(learningOnly) != 2 {
		t.Fatalf("learning domain filter = %+v err=%v", learningOnly, err)
	}

	for _, tc := range []struct {
		scope string
		want  int
	}{
		{scopeA, 2},
		{scopeB, 2},
	} {
		got, err := st.ListCognitiveAudits(sdk.CognitiveAuditFilter{Scope: tc.scope, Limit: 100})
		if err != nil || len(got) != tc.want {
			t.Fatalf("scope %q filter count=%d want=%d err=%v", tc.scope, len(got), tc.want, err)
		}
		for _, audit := range got {
			if audit.Scope != tc.scope {
				t.Fatalf("scope filter %q leaked scope %q", tc.scope, audit.Scope)
			}
		}
	}

	for _, tc := range []struct {
		name   string
		target string
		want   int
		wantID string
	}{
		{name: "target", target: memoryBase, want: 1, wantID: memoryCorrected.RelatedID},
		{name: "related", target: memoryCorrected.RelatedID, want: 1, wantID: memoryCorrected.RelatedID},
		{name: "forget-target", target: memoryForget, want: 1, wantID: memoryForget},
		{name: "learning-status", target: learningCross, want: 1, wantID: learningCross},
	} {
		got, err := st.ListCognitiveAudits(sdk.CognitiveAuditFilter{TargetID: tc.target, Limit: 100})
		if err != nil || len(got) != tc.want {
			t.Fatalf("%s target filter count=%d want=%d err=%v", tc.name, len(got), tc.want, err)
		}
		if tc.wantID != "" && got[0].RelatedID != tc.wantID && got[0].TargetID != tc.wantID {
			t.Fatalf("%s target filter returned unexpected audit: %+v", tc.name, got[0])
		}
	}

	crossTrue := true
	crossFalse := false
	crossAudits, err := st.ListCognitiveAudits(sdk.CognitiveAuditFilter{CrossScope: &crossTrue, Limit: 100})
	if err != nil || len(crossAudits) != 2 {
		t.Fatalf("cross_scope=true filter = %+v err=%v", crossAudits, err)
	}
	for _, audit := range crossAudits {
		if !audit.CrossScope {
			t.Fatalf("cross_scope=true returned non-cross audit: %+v", audit)
		}
	}
	localAudits, err := st.ListCognitiveAudits(sdk.CognitiveAuditFilter{CrossScope: &crossFalse, Limit: 100})
	if err != nil || len(localAudits) != 2 {
		t.Fatalf("cross_scope=false filter = %+v err=%v", localAudits, err)
	}
	for _, audit := range localAudits {
		if audit.CrossScope {
			t.Fatalf("cross_scope=false returned cross audit: %+v", audit)
		}
	}

	combined, err := st.ListCognitiveAudits(sdk.CognitiveAuditFilter{
		Domain: "memory", Scope: scopeB, CrossScope: &crossTrue, Limit: 100,
	})
	if err != nil || len(combined) != 1 || combined[0].TargetID != memoryForget {
		t.Fatalf("combined audit filter = %+v err=%v", combined, err)
	}

	limited, err := st.ListCognitiveAudits(sdk.CognitiveAuditFilter{Limit: 2})
	if err != nil || len(limited) != 2 {
		t.Fatalf("limit=2 audit query = %+v err=%v", limited, err)
	}

	const bulkScope = "qq:group:audit-bulk"
	base := time.Date(2025, 1, 1, 0, 0, 0, 0, time.UTC)
	tx, err := st.db.Begin()
	if err != nil {
		t.Fatalf("begin bulk audit insert: %v", err)
	}
	for i := 0; i < 205; i++ {
		if _, err := tx.Exec(`
			INSERT INTO cognitive_governance_audits
				(domain, action, scope, target_id, before_status, after_status, actor_ref, reason, cross_scope, created_at)
			VALUES ('memory', 'bulk', ?, ?, 'active', 'active', '', '', 0, ?)
		`, bulkScope, fmt.Sprintf("bulk_audit_%03d", i), dbTimeValue(base.Add(time.Duration(i)*time.Minute))); err != nil {
			_ = tx.Rollback()
			t.Fatalf("insert bulk audit %d: %v", i, err)
		}
	}
	if err := tx.Commit(); err != nil {
		t.Fatalf("commit bulk audits: %v", err)
	}

	defaultLimited, err := st.ListCognitiveAudits(sdk.CognitiveAuditFilter{Scope: bulkScope})
	if err != nil || len(defaultLimited) != 50 {
		t.Fatalf("default audit limit count=%d want=50 err=%v", len(defaultLimited), err)
	}
	negativeLimited, err := st.ListCognitiveAudits(sdk.CognitiveAuditFilter{Scope: bulkScope, Limit: -3})
	if err != nil || len(negativeLimited) != 50 {
		t.Fatalf("negative audit limit count=%d want=50 err=%v", len(negativeLimited), err)
	}
	oneLatest, err := st.ListCognitiveAudits(sdk.CognitiveAuditFilter{Scope: bulkScope, Limit: 1})
	if err != nil || len(oneLatest) != 1 || oneLatest[0].TargetID != "bulk_audit_204" {
		t.Fatalf("latest limited audit = %+v err=%v", oneLatest, err)
	}
	maxCapped, err := st.ListCognitiveAudits(sdk.CognitiveAuditFilter{Scope: bulkScope, Limit: 1000})
	if err != nil || len(maxCapped) != 200 {
		t.Fatalf("max-capped audit limit count=%d want=200 err=%v", len(maxCapped), err)
	}
}

func TestListCognitiveAuditsRejectsInvalidFilters(t *testing.T) {
	st, _ := openGovernanceStore(t)
	for _, tc := range []struct {
		name       string
		filter     sdk.CognitiveAuditFilter
		wantSubstr string
	}{
		{
			name:       "invalid domain",
			filter:     sdk.CognitiveAuditFilter{Domain: "emotion"},
			wantSubstr: "invalid cognitive audit domain",
		},
		{
			name:       "overlong scope",
			filter:     sdk.CognitiveAuditFilter{Scope: strings.Repeat("s", 257)},
			wantSubstr: "too long",
		},
		{
			name:       "control character scope",
			filter:     sdk.CognitiveAuditFilter{Scope: "scope\nwith-control"},
			wantSubstr: "control",
		},
		{
			name:       "overlong target",
			filter:     sdk.CognitiveAuditFilter{TargetID: strings.Repeat("t", 257)},
			wantSubstr: "target_id is too long",
		},
		{
			name:       "nul target",
			filter:     sdk.CognitiveAuditFilter{TargetID: "target\x00nul"},
			wantSubstr: "control",
		},
		{
			name:       "tab target",
			filter:     sdk.CognitiveAuditFilter{TargetID: "target\ttab"},
			wantSubstr: "control",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := st.ListCognitiveAudits(tc.filter)
			governanceRequireErrorContains(t, err, tc.wantSubstr)
		})
	}

	empty, err := st.ListCognitiveAudits(sdk.CognitiveAuditFilter{})
	if err != nil {
		t.Fatalf("empty valid audit filter failed: %v", err)
	}
	if len(empty) != 0 {
		t.Fatalf("empty audit filter returned %d rows", len(empty))
	}
	whitespaceDomain, err := st.ListCognitiveAudits(sdk.CognitiveAuditFilter{Domain: "  memory  ", Scope: "  "})
	if err != nil || len(whitespaceDomain) != 0 {
		t.Fatalf("trimmed valid audit filter failed: rows=%+v err=%v", whitespaceDomain, err)
	}
}

func TestListCognitiveAuditsSecondarySanitization(t *testing.T) {
	st, _ := openGovernanceStore(t)
	scope := "qq:group:audit-read-sanitize"
	const rawActor = "legacy-full-actor-id-DO-NOT-LEAK@example.test"
	const rawReason = "legacy row password=raw-pass-11 token=raw-token-22 secret=raw-secret-33 api_key=raw-key-44 Bearer raw-bearer-55"
	const rawKeyReason = "legacy key\n-----BEGIN PRIVATE KEY-----\nRAW_PRIVATE_KEY_MATERIAL_XYZ\n-----END PRIVATE KEY-----"

	now := time.Now().UTC()
	if _, err := st.db.Exec(`
		INSERT INTO cognitive_governance_audits
			(domain, action, scope, target_id, actor_ref, reason, cross_scope, created_at)
		VALUES ('memory', 'legacy_credential', ?, 'audit_raw_credential', ?, ?, 0, ?)
	`, scope, rawActor, rawReason, dbTimeValue(now)); err != nil {
		t.Fatalf("insert raw credential audit fixture: %v", err)
	}
	if _, err := st.db.Exec(`
		INSERT INTO cognitive_governance_audits
			(domain, action, scope, target_id, actor_ref, reason, cross_scope, created_at)
		VALUES ('memory', 'legacy_private_key', ?, 'audit_raw_private_key', 'ABCDEF123456', ?, 0, ?)
	`, scope, rawKeyReason, dbTimeValue(now.Add(time.Second))); err != nil {
		t.Fatalf("insert raw private-key audit fixture: %v", err)
	}

	audits, err := st.ListCognitiveAudits(sdk.CognitiveAuditFilter{Scope: scope, Limit: 10})
	if err != nil {
		t.Fatalf("list raw audits through sanitized read path: %v", err)
	}
	if len(audits) != 2 {
		t.Fatalf("sanitized readback rows = %d, want 2: %+v", len(audits), audits)
	}
	byAction := make(map[string]sdk.CognitiveAudit, len(audits))
	for _, audit := range audits {
		byAction[audit.Action] = audit
		if !governanceActorRefValid(audit.ActorRef) {
			t.Fatalf("read path returned malformed actor_ref for %s: %q", audit.Action, audit.ActorRef)
		}
	}

	credentialAudit, ok := byAction["legacy_credential"]
	if !ok {
		t.Fatalf("missing credential audit after readback: %+v", audits)
	}
	if credentialAudit.ActorRef != cognitiveActorRef(strings.ToLower(rawActor)) || credentialAudit.ActorRef == rawActor {
		t.Fatalf("read path did not hash raw actor_ref: %q", credentialAudit.ActorRef)
	}
	assertNoAuditSubstrings(t, credentialAudit.Reason,
		"raw-pass-11", "raw-token-22", "raw-secret-33", "raw-key-44", "raw-bearer-55",
		rawActor, "password", "passwd", "token", "secret", "api_key",
	)
	if !strings.Contains(credentialAudit.Reason, "REDACTED") {
		t.Fatalf("credential read path reason not marked redacted: %q", credentialAudit.Reason)
	}

	privateAudit, ok := byAction["legacy_private_key"]
	if !ok {
		t.Fatalf("missing private-key audit after readback: %+v", audits)
	}
	if privateAudit.ActorRef != "abcdef123456" {
		t.Fatalf("12-hex actor_ref was not normalized on read: %q", privateAudit.ActorRef)
	}
	assertNoAuditSubstrings(t, privateAudit.Reason,
		"BEGIN PRIVATE KEY", "RAW_PRIVATE_KEY_MATERIAL_XYZ",
	)
	if !strings.Contains(privateAudit.Reason, "REDACTED") {
		t.Fatalf("private-key read path reason not marked redacted: %q", privateAudit.Reason)
	}
}
