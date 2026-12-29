package kernel

import (
	"strings"
	"testing"
	"unicode/utf8"
)

func TestTruncateBlockContentBounds(t *testing.T) {
	for _, maxTokens := range []int{-1, 0} {
		if got, tokens := truncateBlockContent("内容", maxTokens); got != "" || tokens != 0 {
			t.Fatalf("max=%d: got %q/%d, want empty/0", maxTokens, got, tokens)
		}
	}
	if got, tokens := truncateBlockContent(strings.Repeat("甲", 30), 1); got == "" || tokens != 1 || !strings.HasSuffix(got, "…") || !utf8.ValidString(got) {
		t.Fatalf("max=1: got %q/%d, want non-empty UTF-8 ellipsis within 1 token", got, tokens)
	}
	content := strings.Repeat("😀甲", 20)
	got, tokens := truncateBlockContent(content, 4)
	if !utf8.ValidString(got) || tokens != 4 || !strings.HasSuffix(got, "…") {
		t.Fatalf("UTF-8 truncation invalid: %q tokens=%d", got, tokens)
	}
}
