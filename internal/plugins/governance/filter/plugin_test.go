package filter_test

import (
	"context"
	"testing"

	"icarosu/internal/plugins/governance/filter"
	"icarosu/internal/sdk"
)

func TestFilterPolicy(t *testing.T) {
	p := filter.New().(sdk.Policy)
	// 默认 disabled：全部放行
	if err := p.Check(context.Background(), &sdk.Turn{Event: sdk.Event{
		Conversation: sdk.Conversation{ID: "qq:group:100", Kind: "group", Metadata: map[string]string{"native_id": "100"}},
	}}); err != nil {
		t.Fatalf("disabled filter should pass: %v", err)
	}
}

func TestFilterPolicyAllowList(t *testing.T) {
	p := filter.NewWithConfig(filter.Config{Enabled: true, Mode: "allow", GroupIDs: []int64{100}}).(sdk.Policy)
	if err := p.Check(context.Background(), &sdk.Turn{Event: sdk.Event{
		Conversation: sdk.Conversation{ID: "qq:group:100", Kind: "group", Metadata: map[string]string{"native_id": "100"}},
	}}); err != nil {
		t.Fatalf("allowed group rejected: %v", err)
	}
	if err := p.Check(context.Background(), &sdk.Turn{Event: sdk.Event{
		Conversation: sdk.Conversation{ID: "qq:group:200", Kind: "group", Metadata: map[string]string{"native_id": "200"}},
	}}); err == nil {
		t.Fatal("non-allowed group should be rejected")
	}
}
