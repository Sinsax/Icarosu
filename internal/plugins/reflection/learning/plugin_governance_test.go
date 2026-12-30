package learning_test

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"icarosu/internal/plugins/reflection/learning"
	"icarosu/internal/sdk"
	"icarosu/internal/store"
)

func expectedAuditActorRef(actorID string) string {
	sum := sha256.Sum256([]byte(strings.TrimSpace(actorID)))
	return hex.EncodeToString(sum[:])[:12]
}

func execGovernanceTool(t *testing.T, tool sdk.Tool, call sdk.ToolCall, rawArgs string) (sdk.ToolResult, error) {
	t.Helper()
	call.Arguments = json.RawMessage(rawArgs)
	return tool.Execute(context.Background(), call)
}

func listLearningAudits(t *testing.T, st *store.Store, filter sdk.CognitiveAuditFilter) []sdk.CognitiveAudit {
	t.Helper()
	audits, err := st.ListCognitiveAudits(filter)
	if err != nil {
		t.Fatalf("list cognitive audits: %v", err)
	}
	return audits
}

func allStoredLearningItems(t *testing.T, st *store.Store) []store.LearningItemRecord {
	t.Helper()
	items, err := st.ListLearningItemsForReview("", "", 1000)
	if err != nil {
		t.Fatalf("list all learning items: %v", err)
	}
	return items
}

func TestLearningObservePersistsSourceMetadataAndAudit(t *testing.T) {
	st := openLearningTestStore(t)
	conv := sdk.ConversationID("qq:group:phase9-observe")
	observedAt := time.Date(2026, 9, 1, 10, 0, 0, 0, time.UTC)
	writeAt := observedAt.Add(90 * time.Second)
	clock := &fakeLearningClock{now: writeAt}
	llm := &scriptedLearningLLM{replies: []scriptedReply{{
		text: `{"items":[{"kind":"expression","title":"自动条目","content":"自动抽取条目","confidence":0.9}]}`,
	}}}
	p := newStoredLearningPluginWithClock(st, learning.Config{SampleEvery: 1}, llm, clock)

	ev := messageEvent(conv, "大家记住这是一个自动抽取的学习条目")
	ev.ID = sdk.EventID("evt-observe-source")
	ev.Actor.ID = sdk.ActorID("actor-observe-full-id")
	ev.OccurredAt = observedAt
	seq, err := st.AppendConversationMessage(store.ConversationMessageRecord{
		ConversationID: string(conv), EventID: string(ev.ID), ActorID: string(ev.Actor.ID),
		ActorName: "tester", Role: "user", Content: eventTextForTest(ev), CreatedAt: observedAt,
	})
	if err != nil {
		t.Fatalf("append conversation message: %v", err)
	}

	p.(sdk.Observer).Observe(context.Background(), ev)
	waitForLearningCounter(t, p, "extract_ok", 1)

	items := learningItems(t, st, string(conv))
	if len(items) != 1 {
		t.Fatalf("extracted items=%d, want 1: %+v", len(items), items)
	}
	item := items[0]
	if item.SourceEventID != string(ev.ID) || item.SourceMessageSeq != int(seq) ||
		item.WriteSource != "auto_extract" || !item.ObservedAt.Equal(observedAt) ||
		!item.UpdatedAt.Equal(writeAt) || !item.CreatedAt.Equal(writeAt) {
		t.Fatalf("automatic extraction source metadata mismatch: %+v", item)
	}

	audits := listLearningAudits(t, st, sdk.CognitiveAuditFilter{Domain: "learning"})
	if len(audits) != 1 {
		t.Fatalf("audits=%d, want 1: %+v", len(audits), audits)
	}
	audit := audits[0]
	if audit.Domain != "learning" || audit.Action != "extract" || audit.Scope != string(conv) ||
		audit.TargetID != item.ID || audit.AfterStatus != store.LearningStatusActive ||
		audit.SourceEventID != string(ev.ID) || audit.SourceMessageSeq != int(seq) ||
		audit.ActorRef != expectedAuditActorRef(string(ev.Actor.ID)) || audit.ActorRef == string(ev.Actor.ID) ||
		audit.CrossScope {
		t.Fatalf("automatic extraction audit mismatch: %+v", audit)
	}
	if err := p.(sdk.Stopper).Stop(context.Background()); err != nil {
		t.Fatalf("Stop: %v", err)
	}
}

func TestLearningSkillExtractionPersistsSourceMetadataAndAudit(t *testing.T) {
	st := openLearningTestStore(t)
	conv := sdk.ConversationID("qq:group:phase9-skill")
	observedAt := time.Date(2026, 9, 1, 11, 0, 0, 0, time.UTC)
	writeAt := observedAt.Add(time.Minute)
	clock := &fakeLearningClock{now: writeAt}
	llm := &scriptedLearningLLM{replies: []scriptedReply{{
		text: `{"items":[{"kind":"skill","title":"部署技能","content":"先 shell 再 deploy_check","trigger":"部署流程","tool_hints":["shell","deploy_check"],"confidence":0.9}]}`,
	}}}
	p := newStoredLearningPluginWithClock(st, learning.Config{MinConfidence: 0.5}, llm, clock)

	ev := messageEvent(conv, "请按部署流程执行并记录成功技能")
	ev.ID = sdk.EventID("evt-skill-source")
	ev.Actor.ID = sdk.ActorID("actor-skill-full-id")
	ev.OccurredAt = observedAt
	seq, err := st.AppendConversationMessage(store.ConversationMessageRecord{
		ConversationID: string(conv), EventID: string(ev.ID), ActorID: string(ev.Actor.ID),
		ActorName: "tester", Role: "user", Content: eventTextForTest(ev), CreatedAt: observedAt,
	})
	if err != nil {
		t.Fatalf("append conversation message: %v", err)
	}
	turn := &sdk.Turn{
		ID:      "turn-phase9-skill",
		Event:   ev,
		Actions: learningActionReply("完成"),
		Trace:   learningTrace(conv, sdk.TraceTool{Name: "shell", OK: true}, sdk.TraceTool{Name: "deploy_check", OK: true}),
	}
	turn.Trace.TurnID = turn.ID
	if err := p.(sdk.TurnHook).AfterTurn(context.Background(), turn, sdk.TurnResult{TurnID: turn.ID, Trace: turn.Trace}); err != nil {
		t.Fatalf("AfterTurn: %v", err)
	}
	waitForLearningCounter(t, p, "skill_extract_ok", 1)

	items := learningItems(t, st, string(conv))
	if len(items) != 1 {
		t.Fatalf("extracted skills=%d, want 1: %+v", len(items), items)
	}
	item := items[0]
	if item.SourceEventID != string(ev.ID) || item.SourceMessageSeq != int(seq) ||
		item.WriteSource != "skill_extract" || !item.ObservedAt.Equal(observedAt) ||
		!item.UpdatedAt.Equal(writeAt) || item.Status != store.LearningStatusCandidate {
		t.Fatalf("skill extraction source metadata mismatch: %+v", item)
	}
	audits := listLearningAudits(t, st, sdk.CognitiveAuditFilter{Domain: "learning"})
	if len(audits) != 1 {
		t.Fatalf("audits=%d, want 1: %+v", len(audits), audits)
	}
	audit := audits[0]
	if audit.Action != "extract" || audit.TargetID != item.ID || audit.AfterStatus != store.LearningStatusCandidate ||
		audit.SourceEventID != string(ev.ID) || audit.SourceMessageSeq != int(seq) ||
		audit.ActorRef != expectedAuditActorRef(string(ev.Actor.ID)) || audit.CrossScope {
		t.Fatalf("skill extraction audit mismatch: %+v", audit)
	}
	if err := p.(sdk.Stopper).Stop(context.Background()); err != nil {
		t.Fatalf("Stop: %v", err)
	}
}

func eventTextForTest(ev sdk.Event) string {
	var b strings.Builder
	for _, part := range ev.Parts {
		if part.Type == sdk.PartText {
			b.WriteString(part.Text)
		}
	}
	return b.String()
}

func TestLearningTeachAuditsManualWriteAndSupportsDryRun(t *testing.T) {
	st := openLearningTestStore(t)
	at := time.Date(2026, 9, 2, 9, 0, 0, 0, time.UTC)
	clock := &fakeLearningClock{now: at}
	p := newStoredLearningPluginWithClock(st, learning.Config{}, nil, clock)
	teach := learningTool(t, p, "learning_teach")
	conv := sdk.ConversationID("qq:group:phase9-teach")
	actor := sdk.Actor{ID: "teach-admin-full-id", IsAdmin: true}
	call := sdk.ToolCall{Conversation: sdk.Conversation{ID: conv}, Actor: actor, EventID: "evt-teach-source"}
	seq, err := st.AppendConversationMessage(store.ConversationMessageRecord{
		ConversationID: string(conv), EventID: "evt-teach-source", ActorID: string(actor.ID),
		Role: "user", Content: "请教会我这条表达", CreatedAt: at,
	})
	if err != nil {
		t.Fatalf("append conversation message: %v", err)
	}

	res, err := execGovernanceTool(t, teach, call,
		`{"kind":"expression","content":"人工教学条目","reason":"管理员显式教学"}`)
	if err != nil {
		t.Fatalf("teach: %v", err)
	}
	id := strings.TrimPrefix(res.Text, "已学习 ")
	if id == "" || id == res.Text {
		t.Fatalf("unexpected teach result: %q", res.Text)
	}
	item, err := st.GetLearningItem(id)
	if err != nil {
		t.Fatalf("get taught item: %v", err)
	}
	if item.Scope != string(conv) || item.WriteSource != "manual_teach" ||
		item.SourceEventID != "evt-teach-source" || item.SourceMessageSeq != int(seq) ||
		!item.ObservedAt.Equal(at) || !item.UpdatedAt.Equal(at) {
		t.Fatalf("taught item metadata mismatch: %+v", item)
	}
	audits := listLearningAudits(t, st, sdk.CognitiveAuditFilter{Domain: "learning"})
	if len(audits) != 1 {
		t.Fatalf("audits=%d, want 1: %+v", len(audits), audits)
	}
	audit := audits[0]
	if audit.Action != "teach" || audit.Scope != string(conv) || audit.TargetID != id ||
		audit.BeforeStatus != "" || audit.AfterStatus != store.LearningStatusActive ||
		audit.SourceEventID != "evt-teach-source" || audit.SourceMessageSeq != int(seq) ||
		audit.ActorRef != expectedAuditActorRef(string(actor.ID)) || audit.CrossScope ||
		!strings.Contains(audit.Reason, "管理员显式教学") {
		t.Fatalf("teach audit mismatch: %+v", audit)
	}

	previewRes, err := execGovernanceTool(t, teach, call,
		`{"kind":"jargon","content":"只预览不写入","dry_run":true}`)
	if err != nil {
		t.Fatalf("teach dry_run: %v", err)
	}
	var preview sdk.CognitiveMutationResult
	if err := json.Unmarshal([]byte(previewRes.Text), &preview); err != nil {
		t.Fatalf("decode teach dry_run result %q: %v", previewRes.Text, err)
	}
	if !preview.DryRun || preview.Applied || preview.Action != "teach" ||
		preview.AfterStatus != store.LearningStatusActive || preview.Scope != string(conv) {
		t.Fatalf("teach dry_run preview mismatch: %+v", preview)
	}
	if got := learningItems(t, st, string(conv)); len(got) != 1 {
		t.Fatalf("dry_run persisted items: %+v", got)
	}
	if got := listLearningAudits(t, st, sdk.CognitiveAuditFilter{Domain: "learning"}); len(got) != 1 {
		t.Fatalf("dry_run persisted audits: %+v", got)
	}

	for _, raw := range []string{
		`{"content":"归档不允许通过 teach 写入","status":"archived"}`,
		`{"content":"软删除不允许通过 teach 写入","status":"deleted"}`,
		`{"content":"替换不允许通过 teach 写入","status":"superseded"}`,
	} {
		if _, err := execGovernanceTool(t, teach, call, raw); err == nil {
			t.Fatalf("expected teach status rejection for %s", raw)
		}
	}
}

func TestLearningTeachCrossScopeRequiresExplicitAdmin(t *testing.T) {
	st := openLearningTestStore(t)
	p := newStoredLearningPlugin(st, learning.Config{}, nil)
	teach := learningTool(t, p, "learning_teach")
	conv := sdk.ConversationID("qq:group:teach-current")
	other := sdk.ConversationID("qq:group:teach-other")
	nonAdminCall := sdk.ToolCall{Conversation: sdk.Conversation{ID: conv}, Actor: sdk.Actor{ID: "plain-user"}}
	adminCall := sdk.ToolCall{Conversation: sdk.Conversation{ID: conv}, Actor: sdk.Actor{ID: "cross-admin-full", IsAdmin: true}}

	for _, raw := range []string{
		fmt.Sprintf(`{"content":"跨域拒绝一","scope":%q}`, string(other)),
		fmt.Sprintf(`{"content":"跨域拒绝二","scope":%q,"cross_scope":true}`, string(other)),
		`{"content":"非管理员声明跨域","cross_scope":true}`,
	} {
		if _, err := execGovernanceTool(t, teach, nonAdminCall, raw); err == nil {
			t.Fatalf("non-admin cross-scope teach must be rejected: %s", raw)
		}
	}
	if _, err := execGovernanceTool(t, teach, adminCall,
		fmt.Sprintf(`{"content":"管理员缺显式跨域标记","scope":%q}`, string(other))); err == nil {
		t.Fatal("admin teach outside current scope without cross_scope must be rejected")
	}
	res, err := execGovernanceTool(t, teach, adminCall,
		fmt.Sprintf(`{"content":"管理员显式跨域教学","scope":%q,"cross_scope":true}`, string(other)))
	if err != nil || !strings.HasPrefix(res.Text, "已学习 ") {
		t.Fatalf("admin cross-scope teach: res=%q err=%v", res.Text, err)
	}
	id := strings.TrimPrefix(res.Text, "已学习 ")
	item, err := st.GetLearningItem(id)
	if err != nil || item.Scope != string(other) || item.WriteSource != "manual_teach" {
		t.Fatalf("cross-scope taught item=%+v err=%v", item, err)
	}
	all := allStoredLearningItems(t, st)
	if len(all) != 1 {
		t.Fatalf("rejected cross-scope attempts persisted items: %+v", all)
	}
	audits := listLearningAudits(t, st, sdk.CognitiveAuditFilter{Domain: "learning", Scope: string(other)})
	if len(audits) != 1 {
		t.Fatalf("cross-scope teach audits=%d, want 1: %+v", len(audits), audits)
	}
	audit := audits[0]
	if audit.Action != "teach" || !audit.CrossScope || audit.Scope != string(other) ||
		audit.TargetID != id || audit.ActorRef != expectedAuditActorRef("cross-admin-full") {
		t.Fatalf("cross-scope teach audit mismatch: %+v", audit)
	}
}

func TestLearningReviewAuditsStatusChangesAndRequiresConfirmForDestructiveStatuses(t *testing.T) {
	st := openLearningTestStore(t)
	at := time.Date(2026, 9, 3, 9, 0, 0, 0, time.UTC)
	conv := sdk.ConversationID("qq:group:phase9-review")
	save := func(content string) string {
		t.Helper()
		id, err := st.SaveLearningItem(store.LearningItemRecord{
			Scope: string(conv), Kind: "jargon", Title: content, Content: content,
			Confidence: 0.7, Status: store.LearningStatusCandidate, CreatedAt: at,
		})
		if err != nil {
			t.Fatalf("save %s: %v", content, err)
		}
		return id
	}
	candidateID := save("待批准条目")
	deleteID := save("待删除条目")
	supersedeID := save("待替换条目")

	p := newStoredLearningPlugin(st, learning.Config{}, nil)
	review := learningTool(t, p, "learning_review")
	call := sdk.ToolCall{
		Conversation: sdk.Conversation{ID: conv, Kind: "group"},
		Actor:        sdk.Actor{ID: "review-admin-full", IsAdmin: true},
	}
	auditCount := func() int {
		return len(listLearningAudits(t, st, sdk.CognitiveAuditFilter{Domain: "learning", Scope: string(conv)}))
	}

	// 普通审核不强制 confirm，保持旧工具调用兼容。
	res, err := execGovernanceTool(t, review, call, fmt.Sprintf(`{"action":"approve","id":%q}`, candidateID))
	if err != nil || !strings.Contains(res.Text, store.LearningStatusActive) {
		t.Fatalf("approve without confirm: res=%q err=%v", res.Text, err)
	}
	item, _ := st.GetLearningItem(candidateID)
	if item.Status != store.LearningStatusActive || auditCount() != 1 {
		t.Fatalf("after approve item=%+v audits=%d", item, auditCount())
	}
	most := listLearningAudits(t, st, sdk.CognitiveAuditFilter{Domain: "learning", Scope: string(conv)})[0]
	if most.Action != "review" || most.BeforeStatus != store.LearningStatusCandidate ||
		most.AfterStatus != store.LearningStatusActive || most.TargetID != candidateID ||
		most.ActorRef != expectedAuditActorRef("review-admin-full") || most.CrossScope {
		t.Fatalf("approve audit mismatch: %+v", most)
	}
	if _, err := execGovernanceTool(t, review, call, fmt.Sprintf(`{"action":"archive","id":%q}`, candidateID)); err != nil {
		t.Fatalf("archive without confirm: %v", err)
	}
	if _, err := execGovernanceTool(t, review, call, fmt.Sprintf(`{"action":"pin","id":%q}`, candidateID)); err != nil {
		t.Fatalf("pin without confirm: %v", err)
	}
	item, _ = st.GetLearningItem(candidateID)
	if item.Status != store.LearningStatusPinned || auditCount() != 3 {
		t.Fatalf("after archive/pin item=%+v audits=%d", item, auditCount())
	}

	// deleted/superseded 是破坏性状态：未确认或预览必须不落库，确认后才变更并审计。
	if _, err := execGovernanceTool(t, review, call, fmt.Sprintf(`{"action":"delete","id":%q}`, deleteID)); err == nil {
		t.Fatal("delete without confirm must be rejected")
	}
	if item, _ := st.GetLearningItem(deleteID); item.Status != store.LearningStatusCandidate || auditCount() != 3 {
		t.Fatalf("unconfirmed delete mutated item=%+v audits=%d", item, auditCount())
	}
	previewRes, err := execGovernanceTool(t, review, call,
		fmt.Sprintf(`{"action":"delete","id":%q,"dry_run":true}`, deleteID))
	if err != nil {
		t.Fatalf("delete dry_run: %v", err)
	}
	var preview sdk.CognitiveMutationResult
	if err := json.Unmarshal([]byte(previewRes.Text), &preview); err != nil {
		t.Fatalf("decode delete preview %q: %v", previewRes.Text, err)
	}
	if !preview.DryRun || preview.Applied || preview.AfterStatus != store.LearningStatusDeleted {
		t.Fatalf("delete dry_run preview mismatch: %+v", preview)
	}
	if item, _ := st.GetLearningItem(deleteID); item.Status != store.LearningStatusCandidate || auditCount() != 3 {
		t.Fatalf("delete dry_run mutated item=%+v audits=%d", item, auditCount())
	}
	if _, err := execGovernanceTool(t, review, call,
		fmt.Sprintf(`{"action":"delete","id":%q,"confirm":true}`, deleteID)); err != nil {
		t.Fatalf("confirmed delete: %v", err)
	}
	item, _ = st.GetLearningItem(deleteID)
	if item.Status != store.LearningStatusDeleted || auditCount() != 4 {
		t.Fatalf("confirmed delete item=%+v audits=%d", item, auditCount())
	}
	most = listLearningAudits(t, st, sdk.CognitiveAuditFilter{Domain: "learning", Scope: string(conv)})[0]
	if most.BeforeStatus != store.LearningStatusCandidate || most.AfterStatus != store.LearningStatusDeleted {
		t.Fatalf("delete audit mismatch: %+v", most)
	}

	if _, err := execGovernanceTool(t, review, call, fmt.Sprintf(`{"action":"supersede","id":%q}`, supersedeID)); err == nil {
		t.Fatal("supersede without confirm must be rejected")
	}
	if _, err := execGovernanceTool(t, review, call,
		fmt.Sprintf(`{"action":"supersede","id":%q,"confirm":true}`, supersedeID)); err != nil {
		t.Fatalf("confirmed supersede: %v", err)
	}
	item, _ = st.GetLearningItem(supersedeID)
	if item.Status != store.LearningStatusSuperseded || auditCount() != 5 {
		t.Fatalf("confirmed supersede item=%+v audits=%d", item, auditCount())
	}

	for status, wantID := range map[string]string{
		store.LearningStatusDeleted:    deleteID,
		store.LearningStatusSuperseded: supersedeID,
	} {
		res, err := execGovernanceTool(t, review, call, fmt.Sprintf(`{"action":"list","status":%q}`, status))
		if err != nil {
			t.Fatalf("list status %s: %v", status, err)
		}
		var listed []store.LearningItemRecord
		if err := json.Unmarshal([]byte(res.Text), &listed); err != nil {
			t.Fatalf("decode list %s: %v", status, err)
		}
		if len(listed) != 1 || listed[0].ID != wantID || listed[0].Status != status {
			t.Fatalf("list status %s = %+v", status, listed)
		}
	}
}

func TestLearningReviewCrossScopeListAndMutationGovernance(t *testing.T) {
	st := openLearningTestStore(t)
	at := time.Date(2026, 9, 4, 9, 0, 0, 0, time.UTC)
	conv := sdk.ConversationID("qq:group:review-current")
	other := sdk.ConversationID("qq:group:review-other")
	save := func(scope sdk.ConversationID, content string) string {
		t.Helper()
		id, err := st.SaveLearningItem(store.LearningItemRecord{
			Scope: string(scope), Kind: "jargon", Title: content, Content: content,
			Confidence: 0.7, Status: store.LearningStatusCandidate, CreatedAt: at,
		})
		if err != nil {
			t.Fatalf("save %s: %v", content, err)
		}
		return id
	}
	currentID := save(conv, "当前会话条目")
	otherID := save(other, "其他会话条目")

	p := newStoredLearningPlugin(st, learning.Config{}, nil)
	review := learningTool(t, p, "learning_review")
	adminCall := sdk.ToolCall{Conversation: sdk.Conversation{ID: conv}, Actor: sdk.Actor{ID: "review-cross-admin", IsAdmin: true}}
	nonAdminCall := sdk.ToolCall{Conversation: sdk.Conversation{ID: conv}, Actor: sdk.Actor{ID: "review-cross-user"}}
	decodeList := func(res sdk.ToolResult) []store.LearningItemRecord {
		t.Helper()
		var out []store.LearningItemRecord
		if err := json.Unmarshal([]byte(res.Text), &out); err != nil {
			t.Fatalf("decode list %q: %v", res.Text, err)
		}
		return out
	}

	res, err := execGovernanceTool(t, review, adminCall, `{"action":"list"}`)
	if err != nil {
		t.Fatalf("default list: %v", err)
	}
	listed := decodeList(res)
	if len(listed) != 1 || listed[0].ID != currentID {
		t.Fatalf("default list leaked scope: %+v", listed)
	}
	for _, raw := range []string{
		fmt.Sprintf(`{"action":"list","scope":%q}`, string(other)),
		fmt.Sprintf(`{"action":"list","scope":%q,"cross_scope":true}`, string(other)),
		`{"action":"list","cross_scope":true}`,
	} {
		if _, err := execGovernanceTool(t, review, nonAdminCall, raw); err == nil {
			t.Fatalf("non-admin cross-scope list must be rejected: %s", raw)
		}
	}
	if _, err := execGovernanceTool(t, review, adminCall,
		fmt.Sprintf(`{"action":"list","scope":%q}`, string(other))); err == nil {
		t.Fatal("admin cross-scope list without cross_scope must be rejected")
	}
	res, err = execGovernanceTool(t, review, adminCall,
		fmt.Sprintf(`{"action":"list","scope":%q,"cross_scope":true}`, string(other)))
	if err != nil {
		t.Fatalf("admin explicit cross-scope list: %v", err)
	}
	listed = decodeList(res)
	if len(listed) != 1 || listed[0].ID != otherID {
		t.Fatalf("explicit cross-scope list = %+v", listed)
	}
	res, err = execGovernanceTool(t, review, adminCall, `{"action":"list","cross_scope":true}`)
	if err != nil {
		t.Fatalf("admin all-scope list: %v", err)
	}
	listed = decodeList(res)
	if len(listed) != 2 {
		t.Fatalf("all-scope list len=%d, want 2: %+v", len(listed), listed)
	}

	if _, err := execGovernanceTool(t, review, nonAdminCall,
		fmt.Sprintf(`{"action":"approve","id":%q,"scope":%q,"cross_scope":true}`, otherID, string(other))); err == nil {
		t.Fatal("non-admin cross-scope review mutation must be rejected")
	}
	if item, _ := st.GetLearningItem(otherID); item.Status != store.LearningStatusCandidate {
		t.Fatalf("rejected cross-scope mutation changed item: %+v", item)
	}
	if _, err := execGovernanceTool(t, review, adminCall,
		fmt.Sprintf(`{"action":"approve","id":%q,"scope":%q,"cross_scope":true}`, otherID, string(other))); err != nil {
		t.Fatalf("admin cross-scope approve: %v", err)
	}
	item, _ := st.GetLearningItem(otherID)
	if item.Status != store.LearningStatusActive {
		t.Fatalf("admin cross-scope approve status=%q", item.Status)
	}
	audits := listLearningAudits(t, st, sdk.CognitiveAuditFilter{Domain: "learning", TargetID: otherID})
	if len(audits) != 1 {
		t.Fatalf("cross-scope review audits=%d, want 1: %+v", len(audits), audits)
	}
	audit := audits[0]
	if audit.Action != "review" || audit.Scope != string(other) || !audit.CrossScope ||
		audit.BeforeStatus != store.LearningStatusCandidate || audit.AfterStatus != store.LearningStatusActive ||
		audit.ActorRef != expectedAuditActorRef("review-cross-admin") {
		t.Fatalf("cross-scope review audit mismatch: %+v", audit)
	}
}

// legacyLearningStore 只实现插件最小 Store 接口，刻意不实现 Phase 9 可选审计接口或
// FindConversationMessageSeq，用来证明旧式 fake 仍走基础回退路径。
type legacyLearningStore struct {
	mu       sync.Mutex
	items    map[string]store.LearningItemRecord
	saves    []store.LearningItemRecord
	statuses []legacyStatusCall
	nextID   int
}

type legacyStatusCall struct {
	ID     string
	Status string
}

func newLegacyLearningStore() *legacyLearningStore {
	return &legacyLearningStore{items: make(map[string]store.LearningItemRecord)}
}

func (s *legacyLearningStore) SaveLearningItem(item store.LearningItemRecord) (string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, existing := range s.items {
		if existing.Scope == item.Scope && existing.Kind == item.Kind && existing.Content == item.Content {
			s.saves = append(s.saves, item)
			return existing.ID, nil
		}
	}
	s.nextID++
	if item.ID == "" {
		item.ID = fmt.Sprintf("legacy_%d", s.nextID)
	}
	s.items[item.ID] = item
	s.saves = append(s.saves, item)
	return item.ID, nil
}

func (s *legacyLearningStore) ListLearningItems(scope, status string, limit int) ([]store.LearningItemRecord, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]store.LearningItemRecord, 0, len(s.items))
	for _, item := range s.items {
		if item.Scope != scope {
			continue
		}
		if status != "" && item.Status != status {
			continue
		}
		out = append(out, item)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	if limit > 0 && len(out) > limit {
		out = out[:limit]
	}
	return out, nil
}

func (s *legacyLearningStore) SetLearningStatus(id, status string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	item, ok := s.items[id]
	if !ok {
		return fmt.Errorf("learning item %q not found", id)
	}
	item.Status = status
	s.items[id] = item
	s.statuses = append(s.statuses, legacyStatusCall{ID: id, Status: status})
	return nil
}

func (s *legacyLearningStore) RecordLearningFeedbackAt(id string, success bool, at time.Time, minConfidence float64, promoteAfter ...int) (store.LearningItemRecord, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	item, ok := s.items[id]
	if !ok {
		return store.LearningItemRecord{}, fmt.Errorf("learning item %q not found", id)
	}
	return item, nil
}

func (s *legacyLearningStore) savedRecords() []store.LearningItemRecord {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]store.LearningItemRecord(nil), s.saves...)
}

func (s *legacyLearningStore) statusCalls() []legacyStatusCall {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]legacyStatusCall(nil), s.statuses...)
}

func (s *legacyLearningStore) item(id string) store.LearningItemRecord {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.items[id]
}

// auditedSpyLearningStore 在最小 Store 之外实现 Phase 9 可选接口，用来验证真实 Store
// 路径优先走审计写入口，而不是继续调用旧的基础写入方法。
type auditedSpyLearningStore struct {
	*legacyLearningStore
	auditedSaves       []sdk.CognitiveAuditOptions
	auditedStatusCalls []sdk.CognitiveAuditOptions
	seqCalls           []legacySeqCall
}

type legacySeqCall struct {
	ConversationID string
	EventID        string
	Role           string
}

func (s *auditedSpyLearningStore) FindConversationMessageSeq(conversationID, eventID, role string) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.seqCalls = append(s.seqCalls, legacySeqCall{ConversationID: conversationID, EventID: eventID, Role: role})
	return 17, nil
}

func (s *auditedSpyLearningStore) SaveLearningItemAudited(item store.LearningItemRecord, opts sdk.CognitiveAuditOptions) (string, sdk.CognitiveMutationResult, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.auditedSaves = append(s.auditedSaves, opts)
	result := sdk.CognitiveMutationResult{
		Domain: "learning", Action: opts.Action, Scope: item.Scope,
		BeforeStatus: "", AfterStatus: item.Status, CrossScope: opts.CrossScope, DryRun: opts.DryRun,
	}
	for _, existing := range s.items {
		if existing.Scope == item.Scope && existing.Kind == item.Kind && existing.Content == item.Content {
			result.TargetID = existing.ID
			return existing.ID, result, nil
		}
	}
	s.nextID++
	if item.ID == "" {
		item.ID = fmt.Sprintf("audited_%d", s.nextID)
	}
	result.TargetID = item.ID
	if opts.DryRun {
		return item.ID, result, nil
	}
	s.items[item.ID] = item
	result.Applied = true
	return item.ID, result, nil
}

func (s *auditedSpyLearningStore) SetLearningStatusAudited(id, status string, opts sdk.CognitiveAuditOptions) (sdk.CognitiveMutationResult, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.auditedStatusCalls = append(s.auditedStatusCalls, opts)
	item, ok := s.items[id]
	if !ok {
		return sdk.CognitiveMutationResult{}, fmt.Errorf("learning item %q not found", id)
	}
	cross := opts.CrossScope
	if opts.Scope != "" && opts.Scope != item.Scope {
		if !opts.CrossScope || !opts.ActorIsAdmin {
			return sdk.CognitiveMutationResult{}, fmt.Errorf("cross-scope cognitive writes require an administrator")
		}
		cross = true
	}
	result := sdk.CognitiveMutationResult{
		Domain: "learning", Action: opts.Action, Scope: item.Scope, TargetID: item.ID,
		BeforeStatus: item.Status, AfterStatus: status, CrossScope: cross, DryRun: opts.DryRun,
	}
	if opts.DryRun {
		return result, nil
	}
	item.Status = status
	s.items[id] = item
	result.Applied = true
	return result, nil
}

func TestLearningPrefersOptionalAuditedStoreMethods(t *testing.T) {
	base := newLegacyLearningStore()
	st := &auditedSpyLearningStore{legacyLearningStore: base}
	p := learning.NewWithStore(st, learning.Config{}, nil, nil)
	teach := learningTool(t, p, "learning_teach")
	review := learningTool(t, p, "learning_review")
	conv := sdk.ConversationID("qq:group:audited-spy")
	admin := sdk.Actor{ID: "audited-admin-full", IsAdmin: true}
	call := sdk.ToolCall{Conversation: sdk.Conversation{ID: conv}, Actor: admin, EventID: "evt-audited-spy"}

	res, err := execGovernanceTool(t, teach, call, `{"kind":"expression","content":"审计写入口优先"}`)
	if err != nil || !strings.HasPrefix(res.Text, "已学习 audited_1") {
		t.Fatalf("audited teach path: res=%q err=%v", res.Text, err)
	}
	if len(st.auditedSaves) != 1 || len(base.savedRecords()) != 0 {
		t.Fatalf("teach did not prefer audited save: audited=%d basic=%d", len(st.auditedSaves), len(base.savedRecords()))
	}
	saveOpts := st.auditedSaves[0]
	if saveOpts.Action != "teach" || saveOpts.Scope != string(conv) || saveOpts.ActorID != string(admin.ID) ||
		saveOpts.SourceEventID != "evt-audited-spy" || saveOpts.SourceMessageSeq != 17 {
		t.Fatalf("audited save options mismatch: %+v", saveOpts)
	}
	if len(st.seqCalls) != 1 || st.seqCalls[0] != (legacySeqCall{
		ConversationID: string(conv), EventID: "evt-audited-spy", Role: "user",
	}) {
		t.Fatalf("source seq lookup mismatch: %+v", st.seqCalls)
	}
	if item := base.item("audited_1"); item.WriteSource != "manual_teach" || item.SourceMessageSeq != 17 {
		t.Fatalf("audited saved item metadata mismatch: %+v", item)
	}

	if _, err := execGovernanceTool(t, review, call, `{"action":"approve","id":"audited_1"}`); err != nil {
		t.Fatalf("audited review path: %v", err)
	}
	if len(st.auditedStatusCalls) != 1 || len(base.statusCalls()) != 0 {
		t.Fatalf("review did not prefer audited status update: audited=%d basic=%d", len(st.auditedStatusCalls), len(base.statusCalls()))
	}
	statusOpts := st.auditedStatusCalls[0]
	if statusOpts.Action != "review" || statusOpts.ActorID != string(admin.ID) || statusOpts.Scope != string(conv) {
		t.Fatalf("audited review options mismatch: %+v", statusOpts)
	}
	if item := base.item("audited_1"); item.Status != store.LearningStatusActive {
		t.Fatalf("audited status update did not persist: %+v", item)
	}
}

func TestLearningLegacyFakeStoreFallbackForAutoExtraction(t *testing.T) {
	st := newLegacyLearningStore()
	observedAt := time.Date(2026, 9, 5, 9, 0, 0, 0, time.UTC)
	writeAt := observedAt.Add(time.Minute)
	clock := &fakeLearningClock{now: writeAt}
	llm := &scriptedLearningLLM{replies: []scriptedReply{{
		text: `{"items":[{"kind":"expression","content":"旧式存储自动条目","confidence":0.9}]}`,
	}}}
	p := learning.NewWithClock(st, learning.Config{SampleEvery: 1}, llm, clock, nil)
	conv := sdk.ConversationID("qq:group:legacy-fake-auto")
	ev := messageEvent(conv, "这是一条触发旧式存储自动抽取的消息")
	ev.ID = sdk.EventID("evt-legacy-auto")
	ev.Actor.ID = sdk.ActorID("legacy-auto-actor")
	ev.OccurredAt = observedAt

	p.(sdk.Observer).Observe(context.Background(), ev)
	waitForLearningCounter(t, p, "extract_ok", 1)
	records := st.savedRecords()
	if len(records) != 1 {
		t.Fatalf("legacy save calls=%d, want 1: %+v", len(records), records)
	}
	rec := records[0]
	if rec.Scope != string(conv) || rec.SourceEventID != string(ev.ID) || rec.SourceMessageSeq != 0 ||
		rec.WriteSource != "auto_extract" || !rec.ObservedAt.Equal(observedAt) ||
		!rec.UpdatedAt.Equal(writeAt) || rec.Status != store.LearningStatusActive {
		t.Fatalf("legacy auto extraction record mismatch: %+v", rec)
	}
	if err := p.(sdk.Stopper).Stop(context.Background()); err != nil {
		t.Fatalf("Stop: %v", err)
	}
}

func TestLearningLegacyFakeStoreFallbackForTeachAndReview(t *testing.T) {
	st := newLegacyLearningStore()
	p := learning.NewWithStore(st, learning.Config{}, nil, nil)
	teach := learningTool(t, p, "learning_teach")
	review := learningTool(t, p, "learning_review")
	conv := sdk.ConversationID("qq:group:legacy-fake-tools")
	call := sdk.ToolCall{
		Conversation: sdk.Conversation{ID: conv},
		Actor:        sdk.Actor{ID: "legacy-admin"},
		EventID:      "evt-legacy-teach",
	}

	res, err := execGovernanceTool(t, teach, call, `{"kind":"jargon","content":"旧式工具教学"}`)
	if err != nil || !strings.HasPrefix(res.Text, "已学习 legacy_1") {
		t.Fatalf("legacy teach: res=%q err=%v", res.Text, err)
	}
	records := st.savedRecords()
	if len(records) != 1 {
		t.Fatalf("legacy teach saves=%d, want 1", len(records))
	}
	rec := records[0]
	if rec.WriteSource != "manual_teach" || rec.SourceEventID != "evt-legacy-teach" ||
		rec.SourceMessageSeq != 0 || rec.ObservedAt.IsZero() || rec.UpdatedAt.IsZero() {
		t.Fatalf("legacy teach metadata mismatch: %+v", rec)
	}

	dryRes, err := execGovernanceTool(t, teach, call, `{"content":"旧式 dry_run 不写入","dry_run":true}`)
	if err != nil {
		t.Fatalf("legacy teach dry_run: %v", err)
	}
	var preview sdk.CognitiveMutationResult
	if err := json.Unmarshal([]byte(dryRes.Text), &preview); err != nil || !preview.DryRun || preview.Applied {
		t.Fatalf("legacy teach dry_run preview=%+v decodeErr=%v text=%q", preview, err, dryRes.Text)
	}
	if len(st.savedRecords()) != 1 {
		t.Fatalf("legacy dry_run reached SaveLearningItem: %+v", st.savedRecords())
	}

	listRes, err := execGovernanceTool(t, review, call, `{"action":"list","status":"active"}`)
	if err != nil || !strings.Contains(listRes.Text, "旧式工具教学") {
		t.Fatalf("legacy review list: res=%q err=%v", listRes.Text, err)
	}
	if _, err := execGovernanceTool(t, review, call, `{"action":"archive","id":"legacy_1"}`); err != nil {
		t.Fatalf("legacy review archive: %v", err)
	}
	if item := st.item("legacy_1"); item.Status != store.LearningStatusArchived {
		t.Fatalf("legacy archive item=%+v", item)
	}
	if calls := st.statusCalls(); len(calls) != 1 || calls[0].Status != store.LearningStatusArchived {
		t.Fatalf("legacy status calls=%+v", calls)
	}
	if _, err := execGovernanceTool(t, review, call, `{"action":"delete","id":"legacy_1"}`); err == nil {
		t.Fatal("legacy delete without confirm must be rejected")
	}
	if calls := st.statusCalls(); len(calls) != 1 {
		t.Fatalf("unconfirmed legacy delete called SetLearningStatus: %+v", calls)
	}
	if _, err := execGovernanceTool(t, review, call, `{"action":"delete","id":"legacy_1","dry_run":true}`); err != nil {
		t.Fatalf("legacy delete dry_run: %v", err)
	}
	if calls := st.statusCalls(); len(calls) != 1 {
		t.Fatalf("legacy delete dry_run called SetLearningStatus: %+v", calls)
	}
	if _, err := execGovernanceTool(t, review, call, `{"action":"delete","id":"legacy_1","confirm":true}`); err != nil {
		t.Fatalf("legacy confirmed delete: %v", err)
	}
	if item := st.item("legacy_1"); item.Status != store.LearningStatusDeleted {
		t.Fatalf("legacy delete item=%+v", item)
	}
	if calls := st.statusCalls(); len(calls) != 2 || calls[1].Status != store.LearningStatusDeleted {
		t.Fatalf("legacy status calls after delete=%+v", calls)
	}
	if _, err := execGovernanceTool(t, teach, sdk.ToolCall{
		Conversation: sdk.Conversation{ID: conv}, Actor: sdk.Actor{ID: "legacy-user"},
	}, `{"content":"legacy cross denied","cross_scope":true}`); err == nil {
		t.Fatal("legacy fake non-admin cross_scope must be rejected before store write")
	}
	if len(st.savedRecords()) != 1 {
		t.Fatalf("rejected legacy cross-scope reached store: %+v", st.savedRecords())
	}
}
