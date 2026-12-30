package webui

import (
	"strings"
	"testing"
)

func TestValidLearningStatusIncludesGovernanceStates(t *testing.T) {
	for _, status := range []string{
		"candidate", "active", "pinned", "archived", "superseded", "deleted",
		" ACTIVE ", "Superseded",
	} {
		if !validLearningStatus(status) {
			t.Errorf("validLearningStatus(%q) = false, want true", status)
		}
	}
	for _, status := range []string{"", "bogus", "active-ish", "restored"} {
		if validLearningStatus(status) {
			t.Errorf("validLearningStatus(%q) = true, want false", status)
		}
	}
}

func TestValidAuditQueryText(t *testing.T) {
	for _, value := range []string{"", "qq:group:123", strings.Repeat("a", 256)} {
		if !validAuditQueryText(value) {
			t.Errorf("validAuditQueryText(%q) = false, want true", value)
		}
	}
	for _, value := range []string{
		strings.Repeat("a", 257),
		"bad\x00value",
		"bad\nvalue",
		"\nvalue",
		"value\r\n",
		"bad\tvalue",
	} {
		if validAuditQueryText(value) {
			t.Errorf("validAuditQueryText(%q) = true, want false", value)
		}
	}
}
