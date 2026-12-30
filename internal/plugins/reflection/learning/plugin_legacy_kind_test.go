package learning

import (
	"reflect"
	"testing"
	"time"

	"icarosu/internal/store"
)

func TestToSDKItemNormalizesLegacyLearningKindAliases(t *testing.T) {
	cases := []struct {
		input string
		want  string
	}{
		{"style", "expression"},
		{" STYLE_EXPRESSION ", "expression"},
		{"slang", "jargon"},
		{"procedure", "skill"},
		{"unknown_legacy", "unknown_legacy"},
	}
	for _, tc := range cases {
		got := toSDKItem(store.LearningItemRecord{ID: "l1", Kind: tc.input}).Kind
		if got != tc.want {
			t.Fatalf("toSDKItem kind %q = %q, want %q", tc.input, got, tc.want)
		}
	}
}

func TestToSDKItemMapsAllPhase9Fields(t *testing.T) {
	observed := time.Date(2026, 9, 1, 10, 0, 0, 123456789, time.UTC)
	updated := observed.Add(2 * time.Minute)
	lastUsed := observed.Add(time.Minute)
	created := observed.Add(-time.Hour)
	rec := store.LearningItemRecord{
		ID:               "learn-1",
		Scope:            "qq:group:1",
		Kind:             "procedure",
		Title:            "部署",
		Content:          "先测试再发布",
		Trigger:          "发布流程",
		ToolHints:        []string{"shell", "deploy_check"},
		Tags:             []string{"ops"},
		Confidence:       0.8,
		Status:           store.LearningStatusPinned,
		UseCount:         3,
		SuccessCount:     2,
		FailureCount:     1,
		LastUsedAt:       lastUsed,
		CreatedAt:        created,
		Frozen:           true,
		SupersedesID:     "learn-old",
		SourceEventID:    "evt-9",
		SourceMessageSeq: 42,
		WriteSource:      "auto_extract",
		ObservedAt:       observed,
		UpdatedAt:        updated,
	}
	got := toSDKItem(rec)
	if got.ID != rec.ID || got.Scope != rec.Scope || got.Kind != "skill" ||
		got.Title != rec.Title || got.Content != rec.Content || got.Trigger != rec.Trigger ||
		!reflect.DeepEqual(got.ToolHints, rec.ToolHints) || !reflect.DeepEqual(got.Tags, rec.Tags) ||
		got.Confidence != rec.Confidence || got.Status != rec.Status ||
		got.UseCount != rec.UseCount || got.SuccessCount != rec.SuccessCount || got.FailureCount != rec.FailureCount ||
		!got.LastUsedAt.Equal(lastUsed) || !got.CreatedAt.Equal(created) ||
		got.Frozen != rec.Frozen || got.SupersedesID != rec.SupersedesID ||
		got.SourceEventID != rec.SourceEventID || got.SourceMessageSeq != rec.SourceMessageSeq ||
		got.WriteSource != rec.WriteSource || !got.ObservedAt.Equal(observed) || !got.UpdatedAt.Equal(updated) {
		t.Fatalf("toSDKItem did not map all fields:\n got=%+v\nwant=%+v", got, rec)
	}
}
