package learning_test

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"icarosu/internal/plugins/reflection/learning"
	"icarosu/internal/sdk"
	"icarosu/internal/store"
)

func TestLearningTeachReportsNoOpForProtectedAndArchivedDuplicates(t *testing.T) {
	st := openLearningTestStore(t)
	p := newStoredLearningPlugin(st, learning.Config{}, nil)
	teach := learningTool(t, p, "learning_teach")
	conv := sdk.ConversationID("qq:group:teach-protected")
	cases := []struct {
		name   string
		status string
		frozen bool
	}{
		{"frozen-active", store.LearningStatusActive, true},
		{"pinned", store.LearningStatusPinned, false},
		{"archived", store.LearningStatusArchived, false},
		{"superseded", store.LearningStatusSuperseded, false},
		{"deleted", store.LearningStatusDeleted, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			content := "保护态教学-" + tc.name
			id, err := st.SaveLearningItem(store.LearningItemRecord{
				Scope: string(conv), Kind: store.LearningKindExpression, Title: "原始标题",
				Content: content, Trigger: "原始触发", Confidence: 0.7, Status: tc.status, Frozen: tc.frozen,
			})
			if err != nil {
				t.Fatalf("seed protected item: %v", err)
			}
			before, _ := st.GetLearningItem(id)
			call := sdk.ToolCall{
				Conversation: sdk.Conversation{ID: conv},
				Actor:        sdk.Actor{ID: "teach-admin", IsAdmin: true},
				Arguments: []byte(fmt.Sprintf(
					`{"kind":"expression","title":"尝试覆盖","content":%q,"trigger":"尝试触发","status":"active"}`,
					content)),
			}
			if _, err := teach.Execute(context.Background(), call); err == nil {
				t.Fatalf("learning_teach must not report success when protected item remains %s", tc.status)
			}
			after, _ := st.GetLearningItem(id)
			if after.Status != before.Status || after.Title != before.Title || after.Trigger != before.Trigger ||
				after.Confidence != before.Confidence || after.Frozen != before.Frozen || !after.UpdatedAt.Equal(before.UpdatedAt) {
				t.Fatalf("learning_teach mutated protected %s item: before=%+v after=%+v", tc.name, before, after)
			}
			audits, err := st.ListCognitiveAudits(sdk.CognitiveAuditFilter{Domain: "learning", TargetID: id, Limit: 10})
			if err != nil || len(audits) != 1 || !strings.Contains(audits[0].BeforeStatus, tc.status) {
				t.Fatalf("protected teach audit = %+v err=%v", audits, err)
			}
		})
	}
}
