package learning_test

import (
	"testing"
	"time"

	"icarosu/internal/plugins/reflection/learning"
	"icarosu/internal/sdk"
	"icarosu/internal/store"
)

func TestLearningReviewRestoreRequiresConfirmAndUsesAuditPath(t *testing.T) {
	st := openLearningTestStore(t)
	clock := &fakeLearningClock{now: time.Date(2026, 9, 2, 9, 0, 0, 0, time.UTC)}
	p := newStoredLearningPluginWithClock(st, learning.Config{}, nil, clock)
	review := learningTool(t, p, "learning_review")
	conv := sdk.ConversationID("qq:group:review-restore")
	call := sdk.ToolCall{
		Conversation: sdk.Conversation{ID: conv},
		Actor:        sdk.Actor{ID: "restore-admin", IsAdmin: true},
	}
	id := saveGovernanceLearningRecord(t, st, store.LearningItemRecord{
		Scope: string(conv), Kind: store.LearningKindExpression, Title: "待恢复表达",
		Content: "待恢复表达内容", Status: store.LearningStatusDeleted, Confidence: 0.7,
	})
	if _, err := execGovernanceTool(t, review, call, `{"action":"restore","id":"`+id+`"}`); err == nil {
		t.Fatal("learning_review restore without confirm must be rejected")
	}
	if _, err := execGovernanceTool(t, review, call, `{"action":"restore","id":"`+id+`","confirm":true}`); err != nil {
		t.Fatalf("learning_review restore: %v", err)
	}
	item, err := st.GetLearningItem(id)
	if err != nil || item.Status != store.LearningStatusActive {
		t.Fatalf("restored item=%+v err=%v", item, err)
	}
	audits, err := st.ListCognitiveAudits(sdk.CognitiveAuditFilter{Domain: "learning", TargetID: id, Limit: 10})
	if err != nil || len(audits) != 1 || audits[0].Action != "restore" || audits[0].BeforeStatus != store.LearningStatusDeleted || audits[0].AfterStatus != store.LearningStatusActive {
		t.Fatalf("restore audit=%+v err=%v", audits, err)
	}
}

func saveGovernanceLearningRecord(t *testing.T, st *store.Store, item store.LearningItemRecord) string {
	t.Helper()
	id, err := st.SaveLearningItem(item)
	if err != nil {
		t.Fatalf("save learning fixture: %v", err)
	}
	return id
}
