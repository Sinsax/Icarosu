package learning_test

import (
	"fmt"
	"testing"
	"time"

	"icarosu/internal/plugins/reflection/learning"
	"icarosu/internal/sdk"
	"icarosu/internal/store"
)

func TestLearningReviewAuditUsesCurrentReviewEventNotHistoricalItemSource(t *testing.T) {
	st := openLearningTestStore(t)
	p := newStoredLearningPlugin(st, learning.Config{}, nil)
	review := learningTool(t, p, "learning_review")
	conv := sdk.ConversationID("qq:group:review-source")
	at := time.Date(2026, 10, 3, 9, 0, 0, 0, time.UTC)
	if _, err := st.AppendConversationMessage(store.ConversationMessageRecord{
		ConversationID: string(conv), EventID: "evt-history", ActorID: "actor-1", Role: "user",
		Content: "历史消息", CreatedAt: at,
	}); err != nil {
		t.Fatalf("append history message: %v", err)
	}
	id, err := st.SaveLearningItem(store.LearningItemRecord{
		Scope: string(conv), Kind: store.LearningKindJargon, Title: "历史条目", Content: "历史条目正文",
		Confidence: 0.7, Status: store.LearningStatusCandidate, SourceEventID: "evt-history", SourceMessageSeq: 1,
		WriteSource: "auto_extract",
	})
	if err != nil {
		t.Fatalf("save historical item: %v", err)
	}
	reviewSeq, err := st.AppendConversationMessage(store.ConversationMessageRecord{
		ConversationID: string(conv), EventID: "evt-review-current", ActorID: "review-admin", Role: "user",
		Content: "审核这个条目", CreatedAt: at.Add(time.Minute),
	})
	if err != nil {
		t.Fatalf("append review message: %v", err)
	}
	call := sdk.ToolCall{
		EventID: "evt-review-current", Conversation: sdk.Conversation{ID: conv},
		Actor: sdk.Actor{ID: "review-admin", IsAdmin: true},
	}
	if _, err := execGovernanceTool(t, review, call, fmt.Sprintf(`{"action":"approve","id":%q}`, id)); err != nil {
		t.Fatalf("approve: %v", err)
	}
	item, _ := st.GetLearningItem(id)
	if item.SourceEventID != "evt-history" || item.SourceMessageSeq != 1 {
		t.Fatalf("status review should not overwrite item historical provenance: %+v", item)
	}
	audits, err := st.ListCognitiveAudits(sdk.CognitiveAuditFilter{Domain: "learning", TargetID: id, Limit: 10})
	if err != nil || len(audits) != 1 || audits[0].SourceEventID != "evt-review-current" || audits[0].SourceMessageSeq != int(reviewSeq) {
		t.Fatalf("review audit source mismatch: audits=%+v err=%v reviewSeq=%d", audits, err, reviewSeq)
	}
}

func TestLearningTeachCrossScopeKeepsEventIDButDoesNotBorrowCallerMessageSeq(t *testing.T) {
	st := openLearningTestStore(t)
	p := newStoredLearningPlugin(st, learning.Config{}, nil)
	teach := learningTool(t, p, "learning_teach")
	conv := sdk.ConversationID("qq:group:cross-teach-caller")
	other := sdk.ConversationID("qq:group:cross-teach-target")
	at := time.Date(2026, 10, 3, 10, 0, 0, 0, time.UTC)
	if _, err := st.AppendConversationMessage(store.ConversationMessageRecord{
		ConversationID: string(conv), EventID: "evt-cross-teach", ActorID: "cross-admin", Role: "user",
		Content: "跨域教学消息", CreatedAt: at,
	}); err != nil {
		t.Fatalf("append caller message: %v", err)
	}
	call := sdk.ToolCall{
		EventID: "evt-cross-teach", Conversation: sdk.Conversation{ID: conv},
		Actor: sdk.Actor{ID: "cross-admin", IsAdmin: true},
	}
	res, err := execGovernanceTool(t, teach, call, fmt.Sprintf(
		`{"content":"跨域教学条目","kind":"jargon","scope":%q,"cross_scope":true}`, string(other)))
	if err != nil {
		t.Fatalf("cross-scope teach: res=%q err=%v", res.Text, err)
	}
	id := res.Text[len("已学习 "):]
	item, _ := st.GetLearningItem(id)
	if item.Scope != string(other) || item.SourceEventID != "evt-cross-teach" || item.SourceMessageSeq != 0 {
		t.Fatalf("cross-scope teach source mismatch: %+v", item)
	}
	audits, err := st.ListCognitiveAudits(sdk.CognitiveAuditFilter{Domain: "learning", TargetID: id, Limit: 10})
	if err != nil || len(audits) != 1 || audits[0].SourceEventID != "evt-cross-teach" || audits[0].SourceMessageSeq != 0 {
		t.Fatalf("cross-scope teach audit source mismatch: %+v err=%v", audits, err)
	}
}

func TestLearningReviewCrossScopeKeepsCurrentEventAndZeroSequence(t *testing.T) {
	st := openLearningTestStore(t)
	p := newStoredLearningPlugin(st, learning.Config{}, nil)
	review := learningTool(t, p, "learning_review")
	caller := sdk.ConversationID("qq:group:review-source-caller")
	target := sdk.ConversationID("qq:group:review-source-target")
	at := time.Date(2026, 10, 3, 11, 0, 0, 0, time.UTC)
	id, err := st.SaveLearningItem(store.LearningItemRecord{
		Scope: string(target), Kind: store.LearningKindJargon, Title: "跨域历史条目", Content: "跨域历史条目正文",
		Confidence: 0.7, Status: store.LearningStatusCandidate,
		SourceEventID: "evt-history-target", SourceMessageSeq: 8, WriteSource: "auto_extract",
	})
	if err != nil {
		t.Fatalf("save target historical item: %v", err)
	}
	if _, err := st.AppendConversationMessage(store.ConversationMessageRecord{
		ConversationID: string(caller), EventID: "evt-review-caller", ActorID: "cross-review-admin", Role: "user",
		Content: "从调用方会话发起跨域审核", CreatedAt: at,
	}); err != nil {
		t.Fatalf("append caller review event: %v", err)
	}
	call := sdk.ToolCall{
		EventID: "evt-review-caller", Conversation: sdk.Conversation{ID: caller},
		Actor: sdk.Actor{ID: "cross-review-admin", IsAdmin: true},
	}
	if _, err := execGovernanceTool(t, review, call, fmt.Sprintf(
		`{"action":"approve","id":%q,"scope":%q,"cross_scope":true}`, id, string(target))); err != nil {
		t.Fatalf("cross-scope review approve: %v", err)
	}
	item, _ := st.GetLearningItem(id)
	if item.SourceEventID != "evt-history-target" || item.SourceMessageSeq != 8 {
		t.Fatalf("cross-scope review overwrote target historical provenance: %+v", item)
	}
	audits, err := st.ListCognitiveAudits(sdk.CognitiveAuditFilter{Domain: "learning", TargetID: id, Limit: 10})
	if err != nil || len(audits) != 1 || audits[0].SourceEventID != "evt-review-caller" || audits[0].SourceMessageSeq != 0 || !audits[0].CrossScope {
		t.Fatalf("cross-scope review audit source mismatch: audits=%+v err=%v", audits, err)
	}
}
