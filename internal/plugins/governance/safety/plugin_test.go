package safety_test

import (
	"context"
	"testing"

	"icarosu/internal/plugins/governance/safety"
	"icarosu/internal/sdk"
)

func TestIncomingPolicy(t *testing.T) {
	p := safety.NewWithConfig(safety.Config{Forbidden: []string{"广告"}})
	checker := p.(sdk.Policy)
	if err := checker.Check(context.Background(), &sdk.Turn{Event: sdk.Event{Parts: []sdk.Part{{Type: sdk.PartText, Text: "这里有广告"}}}}); err == nil {
		t.Fatal("expected incoming policy to block")
	}
	if err := checker.Check(context.Background(), &sdk.Turn{Event: sdk.Event{Parts: []sdk.Part{{Type: sdk.PartText, Text: "正常聊天"}}}}); err != nil {
		t.Fatalf("clean message rejected: %v", err)
	}
}

func TestOutputPolicyBlocksReply(t *testing.T) {
	p := safety.NewWithConfig(safety.Config{Forbidden: []string{"广告"}})
	checker := p.(sdk.OutputPolicy)
	if err := checker.CheckOutput(context.Background(), &sdk.Turn{}, "这里有广告"); err == nil {
		t.Fatal("expected output policy to block reply")
	}
	if err := checker.CheckOutput(context.Background(), &sdk.Turn{}, "正常回复"); err != nil {
		t.Fatalf("clean reply rejected: %v", err)
	}
}

func TestSanitizeOutputReplacesForbiddenWords(t *testing.T) {
	p := safety.NewWithConfig(safety.Config{Forbidden: []string{"广告", "Spam"}})
	sanitizer := p.(sdk.OutputSanitizer)
	out, err := sanitizer.SanitizeOutput(context.Background(), &sdk.Turn{}, "这里有广告和 spam 内容")
	if err != nil {
		t.Fatalf("SanitizeOutput: %v", err)
	}
	if out != "这里有***和 *** 内容" {
		t.Fatalf("unexpected sanitized text: %q", out)
	}
	if err := p.(sdk.OutputPolicy).CheckOutput(context.Background(), &sdk.Turn{}, out); err != nil {
		t.Fatalf("sanitized output should pass policy: %v", err)
	}
	// 全部是违禁词时无法降级，返回错误。
	if _, err := sanitizer.SanitizeOutput(context.Background(), &sdk.Turn{}, "广告广告"); err == nil {
		t.Fatal("expected error when nothing safe remains")
	}
}
