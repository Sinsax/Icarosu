package store

import (
	"strings"
	"testing"

	"icarosu/internal/sdk"
)

func TestSanitizeAuditReasonRedactsAuthAndCredentialVariants(t *testing.T) {
	cases := []struct {
		reason  string
		secrets []string
	}{
		{
			reason:  `manual fix; Authorization: Basic dXNlcjpwYXNz; password="quoted secret value"; done`,
			secrets: []string{"dXNlcjpwYXNz", "quoted secret value", "password", "Authorization"},
		},
		{
			reason:  "rotate apiKey: super-api-key-value and refreshToken=refresh-value, then retry",
			secrets: []string{"super-api-key-value", "refresh-value", "apiKey", "refreshToken"},
		},
		{
			reason:  "leaked ghp_abcdefghijklmnopqrstuvwxyz0123456789 and AKIAABCDEFGHIJKLMNOP",
			secrets: []string{"ghp_abcdefghijklmnopqrstuvwxyz0123456789", "AKIAABCDEFGHIJKLMNOP"},
		},
		{
			reason:  "leaked github_pat_11ABCDEFG0123456789 and glpat-abcdefghijklmnop",
			secrets: []string{"github_pat_11ABCDEFG0123456789", "glpat-abcdefghijklmnop"},
		},
		{
			reason:  `{"password":"hunter2","token":"tok-secret-9"}`,
			secrets: []string{"hunter2", "tok-secret-9", "password", "token"},
		},
		{
			reason:  `OPENAI_API_KEY=plainsecret123 DB_PASSWORD=hunter2`,
			secrets: []string{"plainsecret123", "hunter2", "API_KEY", "PASSWORD"},
		},
	}
	for _, tc := range cases {
		got := sanitizeAuditReason(tc.reason)
		if !strings.Contains(got, "REDACTED") && !strings.Contains(got, "[REDACTED") {
			t.Fatalf("sanitized reason lacks redaction marker: %q", got)
		}
		for _, secret := range tc.secrets {
			if strings.Contains(got, secret) {
				t.Fatalf("sanitized reason leaked %q: %q", secret, got)
			}
		}
	}
}

func TestAuditReasonRedactsJSONEnvAndActorIDAtWriteAndReadback(t *testing.T) {
	st, _ := openGovernanceStore(t)
	scope := "qq:group:audit-json-env"
	const actor = "actor-json-env-full-id@example.test"
	id := saveGovernanceMemory(t, st, MemoryItemRecord{
		Scope: scope, Kind: MemoryKindFact, Content: "JSON 与 env 脱敏测试", Status: MemoryStatusActive,
	})
	reason := `{"password":"hunter2","token":"tok-secret-9"} OPENAI_API_KEY=plainsecret123 DB_PASSWORD=hunter2 operator ` + actor
	result, err := st.ForgetMemory(sdk.MemoryTargetRequest{
		Scope: scope, TargetID: id, Reason: reason, ActorID: actor, Confirm: true,
	})
	if err != nil {
		t.Fatalf("forget with sensitive reason: %v", err)
	}
	raw := strings.Join(rawCognitiveAuditCells(t, st), "\n")
	assertNoAuditSubstrings(t, raw,
		"hunter2", "tok-secret-9", "plainsecret123", actor, "password", "token", "API_KEY", "PASSWORD")
	audits, err := st.ListCognitiveAudits(sdk.CognitiveAuditFilter{Domain: "memory", TargetID: id, Limit: 10})
	if err != nil || len(audits) != 1 || audits[0].ID != result.AuditID {
		t.Fatalf("audit readback = %+v err=%v", audits, err)
	}
	if audits[0].ActorRef == actor || strings.Contains(audits[0].Reason, actor) {
		t.Fatalf("readback leaked actor id: %+v", audits[0])
	}
	assertNoAuditSubstrings(t, audits[0].Reason,
		"hunter2", "tok-secret-9", "plainsecret123", actor, "password", "token", "API_KEY", "PASSWORD")
}

func TestAuditRawStoreAndReadbackRedactGitHubAndGitLabTokens(t *testing.T) {
	st, _ := openGovernanceStore(t)
	scope := "qq:group:audit-git-tokens"
	const actor = "audit-git-token-actor"
	id := saveGovernanceMemory(t, st, MemoryItemRecord{
		Scope: scope, Kind: MemoryKindFact, Content: "Git token 审计脱敏测试", Status: MemoryStatusActive,
	})
	reason := "leaked github_pat_11ABCDEFG0123456789 and glpat-abcdefghijklmnop"
	result, err := st.ForgetMemory(sdk.MemoryTargetRequest{
		Scope: scope, TargetID: id, Reason: reason, ActorID: actor, Confirm: true,
	})
	if err != nil {
		t.Fatalf("forget: %v", err)
	}
	assertNoAuditSubstrings(t, strings.Join(rawCognitiveAuditCells(t, st), "\n"),
		"github_pat_11ABCDEFG0123456789", "glpat-abcdefghijklmnop", "github_pat_", "glpat-")
	audits, err := st.ListCognitiveAudits(sdk.CognitiveAuditFilter{Domain: "memory", TargetID: id, Limit: 10})
	if err != nil || len(audits) != 1 || audits[0].ID != result.AuditID {
		t.Fatalf("audit readback = %+v err=%v", audits, err)
	}
	assertNoAuditSubstrings(t, audits[0].Reason, "github_pat_11ABCDEFG0123456789", "glpat-abcdefghijklmnop", "github_pat_", "glpat-")
}

func TestAuditReadRehashesNumericTwelveDigitRawActorID(t *testing.T) {
	st, _ := openGovernanceStore(t)
	scope := "qq:group:audit-numeric-actor"
	id := saveGovernanceMemory(t, st, MemoryItemRecord{
		Scope: scope, Kind: MemoryKindFact, Content: "数字 ActorID 审计读取脱敏", Status: MemoryStatusActive,
	})
	result, err := st.ForgetMemory(sdk.MemoryTargetRequest{
		Scope: scope, TargetID: id, Reason: "numeric actor", ActorID: "123456789012", Confirm: true,
	})
	if err != nil {
		t.Fatalf("forget memory: %v", err)
	}
	if _, err := st.db.Exec(`UPDATE cognitive_governance_audits SET actor_ref = '123456789012' WHERE id = ?`, result.AuditID); err != nil {
		t.Fatalf("tamper numeric actor ref: %v", err)
	}
	audits, err := st.ListCognitiveAudits(sdk.CognitiveAuditFilter{Domain: "memory", TargetID: id, Limit: 10})
	if err != nil || len(audits) != 1 {
		t.Fatalf("ListCognitiveAudits = %+v err=%v", audits, err)
	}
	if audits[0].ActorRef == "123456789012" || audits[0].ActorRef == "123456789012 " || len(audits[0].ActorRef) != 12 {
		t.Fatalf("numeric raw actor ID was not rehashed on read: %+v", audits[0])
	}
}
