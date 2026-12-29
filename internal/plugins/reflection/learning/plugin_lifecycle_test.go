package learning_test

import (
	"context"
	"testing"
	"time"

	"icarosu/internal/plugins/reflection/learning"
	"icarosu/internal/sdk"
	"icarosu/internal/store"
)

func learningActionReply(text string) []sdk.Action {
	return []sdk.Action{{Parts: []sdk.Part{{Type: sdk.PartText, Text: text}}}}
}

func learningTrace(conv sdk.ConversationID, tools ...sdk.TraceTool) *sdk.Trace {
	return &sdk.Trace{ConversationID: conv, Tools: tools}
}

func TestLearningAfterTurnFeedbackUpdatesConfidenceAndArchives(t *testing.T) {
	st := openLearningTestStore(t)
	at := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)
	clock := &fakeLearningClock{now: at}
	conv := sdk.ConversationID("qq:group:feedback")
	save := func(content string, confidence float64, hints []string) string {
		t.Helper()
		id, err := st.SaveLearningItem(store.LearningItemRecord{
			Scope: string(conv), Kind: "skill", Title: content, Content: content,
			Trigger: content, ToolHints: hints, Confidence: confidence,
			Status: store.LearningStatusActive, CreatedAt: at,
		})
		if err != nil {
			t.Fatalf("save %s: %v", content, err)
		}
		return id
	}
	successID := save("成功技能", 0.6, []string{"shell"})
	failureID := save("失败技能", 0.4, []string{"deploy_check"})

	p := newStoredLearningPluginWithClock(st, learning.Config{MinConfidence: 0.5, PromoteAfterSuccess: 2}, nil, clock)
	turn := &sdk.Turn{
		ID:      "turn-feedback-1",
		Event:   messageEvent(conv, "请执行部署检查"),
		Actions: learningActionReply("已执行"),
		Trace:   learningTrace(conv, sdk.TraceTool{Name: "shell", OK: true}, sdk.TraceTool{Name: "deploy_check", OK: false}),
	}
	turn.Trace.TurnID = turn.ID
	clock.Set(at.Add(time.Minute))
	if err := p.(sdk.TurnHook).AfterTurn(context.Background(), turn, sdk.TurnResult{TurnID: turn.ID, Trace: turn.Trace}); err != nil {
		t.Fatalf("AfterTurn first: %v", err)
	}

	success, err := st.GetLearningItem(successID)
	if err != nil {
		t.Fatalf("get success item: %v", err)
	}
	if success.Confidence != 0.7 || success.UseCount != 1 || success.SuccessCount != 1 ||
		success.FailureCount != 0 || success.Status != store.LearningStatusActive || !success.LastUsedAt.Equal(at.Add(time.Minute)) {
		t.Fatalf("success feedback mismatch: %+v", success)
	}
	failed, err := st.GetLearningItem(failureID)
	if err != nil {
		t.Fatalf("get failed item: %v", err)
	}
	if failed.Confidence != 0.25 || failed.UseCount != 1 || failed.FailureCount != 1 ||
		failed.Status != store.LearningStatusActive || !failed.LastUsedAt.Equal(at.Add(time.Minute)) {
		t.Fatalf("first failure feedback mismatch: %+v", failed)
	}

	// 第二次失败把 confidence 压到 0.2 以下，自动归档；成功技能未在本轮工具链中出现，不应再更新。
	clock.Set(at.Add(2 * time.Minute))
	second := &sdk.Turn{
		ID:      "turn-feedback-2",
		Event:   messageEvent(conv, "再检查一次"),
		Actions: learningActionReply("失败"),
		Trace:   learningTrace(conv, sdk.TraceTool{Name: "deploy_check", OK: false}),
	}
	second.Trace.TurnID = second.ID
	if err := p.(sdk.TurnHook).AfterTurn(context.Background(), second, sdk.TurnResult{TurnID: second.ID, Trace: second.Trace}); err != nil {
		t.Fatalf("AfterTurn second: %v", err)
	}
	failed, err = st.GetLearningItem(failureID)
	if err != nil {
		t.Fatalf("get archived item: %v", err)
	}
	if failed.Confidence != 0.1 || failed.UseCount != 2 || failed.FailureCount != 2 ||
		failed.Status != store.LearningStatusArchived || !failed.LastUsedAt.Equal(at.Add(2*time.Minute)) {
		t.Fatalf("second failure did not archive item: %+v", failed)
	}
	success, _ = st.GetLearningItem(successID)
	if success.UseCount != 1 || success.Confidence != 0.7 {
		t.Fatalf("unmatched success item changed on failure turn: %+v", success)
	}
}

func TestLearningAfterTurnValidatesCandidateSkillAgainstToolChain(t *testing.T) {
	st := openLearningTestStore(t)
	at := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)
	clock := &fakeLearningClock{now: at}
	conv := sdk.ConversationID("qq:group:candidate-feedback")
	id, err := st.SaveLearningItem(store.LearningItemRecord{
		Scope: string(conv), Kind: "skill", Title: "部署", Content: "先 shell 再 deploy_check",
		Trigger: "部署流程", ToolHints: []string{"shell", "deploy_check"},
		Confidence: 0.5, Status: store.LearningStatusCandidate, CreatedAt: at,
	})
	if err != nil {
		t.Fatalf("save candidate: %v", err)
	}
	p := newStoredLearningPluginWithClock(st, learning.Config{MinConfidence: 0.5, PromoteAfterSuccess: 2}, nil, clock)
	run := func(turnID, reply string, tools ...sdk.TraceTool) {
		t.Helper()
		turn := &sdk.Turn{
			ID:      sdk.TurnID(turnID),
			Event:   messageEvent(conv, "按部署流程执行"),
			Actions: learningActionReply(reply),
			Trace:   learningTrace(conv, tools...),
		}
		turn.Trace.TurnID = turn.ID
		if err := p.(sdk.TurnHook).AfterTurn(context.Background(), turn, sdk.TurnResult{TurnID: turn.ID, Trace: turn.Trace}); err != nil {
			t.Fatalf("AfterTurn %s: %v", turnID, err)
		}
	}

	clock.Set(at.Add(time.Minute))
	run("candidate-1", "完成", sdk.TraceTool{Name: "shell", OK: true}, sdk.TraceTool{Name: "deploy_check", OK: true})
	got, _ := st.GetLearningItem(id)
	if got.Status != store.LearningStatusCandidate || got.SuccessCount != 1 || got.Confidence != 0.6 || !got.LastUsedAt.Equal(at.Add(time.Minute)) {
		t.Fatalf("candidate after one validation = %+v", got)
	}

	clock.Set(at.Add(2 * time.Minute))
	run("candidate-2", "完成", sdk.TraceTool{Name: "shell", OK: true}, sdk.TraceTool{Name: "deploy_check", OK: true})
	got, _ = st.GetLearningItem(id)
	if got.Status != store.LearningStatusActive || got.SuccessCount != 2 || got.UseCount != 2 ||
		got.Confidence != 0.7 || !got.LastUsedAt.Equal(at.Add(2*time.Minute)) {
		t.Fatalf("candidate did not promote after successful chain validations: %+v", got)
	}

	// 已晋升技能重新进入上下文；匹配工具链中出现失败时记负反馈。
	clock.Set(at.Add(3 * time.Minute))
	run("candidate-failure", "失败", sdk.TraceTool{Name: "shell", OK: true}, sdk.TraceTool{Name: "deploy_check", OK: false})
	got, _ = st.GetLearningItem(id)
	if got.Status != store.LearningStatusActive || got.FailureCount != 1 || got.Confidence != 0.55 ||
		!got.LastUsedAt.Equal(at.Add(3*time.Minute)) {
		t.Fatalf("active skill failure feedback mismatch: %+v", got)
	}
}

func TestLearningAfterTurnSkillExtractionGuardsInflightAndIntersectsHints(t *testing.T) {
	st := openLearningTestStore(t)
	gate := make(chan struct{})
	llm := &scriptedLearningLLM{
		replies: []scriptedReply{
			{text: `{"items":[{"kind":"skill","title":"部署技能","content":"先 shell 再 deploy_check","trigger":"部署流程","tool_hints":["shell","bad tool","deploy_check"],"confidence":0.9}]}`},
			{text: `{"items":[{"kind":"skill","title":"其他技能","content":"使用 alpha 再 beta","trigger":"其他流程","tool_hints":["not_in_chain","bad tool"],"confidence":0.8}]}`},
		},
		gate: gate,
	}
	conv := sdk.ConversationID("qq:group:skill-extract")
	p := newStoredLearningPlugin(st, learning.Config{MinConfidence: 0.5}, llm)

	run := func(turnID, eventText string, tools ...sdk.TraceTool) {
		t.Helper()
		turn := &sdk.Turn{
			ID:      sdk.TurnID(turnID),
			Event:   messageEvent(conv, eventText),
			Actions: learningActionReply("完成"),
			Trace:   learningTrace(conv, tools...),
		}
		turn.Trace.TurnID = turn.ID
		if err := p.(sdk.TurnHook).AfterTurn(context.Background(), turn, sdk.TurnResult{TurnID: turn.ID, Trace: turn.Trace}); err != nil {
			t.Fatalf("AfterTurn %s: %v", turnID, err)
		}
	}

	// 少于两个成功工具、或链中任一工具失败，都不能抽取技能。
	run("single", "请部署服务", sdk.TraceTool{Name: "shell", OK: true})
	run("failed-chain", "请部署服务", sdk.TraceTool{Name: "shell", OK: true}, sdk.TraceTool{Name: "deploy_check", OK: false})
	time.Sleep(40 * time.Millisecond)
	if llm.Calls() != 0 {
		t.Fatalf("incomplete chain triggered skill extraction: calls=%d", llm.Calls())
	}

	run("success-1", "请按部署流程执行", sdk.TraceTool{Name: "shell", OK: true}, sdk.TraceTool{Name: "deploy_check", OK: true})
	waitForLearning(t, 2*time.Second, func() bool { return llm.Calls() == 1 }, "first skill extraction to start")
	// 同会话已有技能抽取在途，后续成功链不能并发抽取。
	run("success-inflight", "请按部署流程执行", sdk.TraceTool{Name: "shell", OK: true}, sdk.TraceTool{Name: "deploy_check", OK: true})
	time.Sleep(40 * time.Millisecond)
	if llm.Calls() != 1 {
		t.Fatalf("skill inflight guard allowed concurrent extraction: calls=%d", llm.Calls())
	}
	close(gate)
	waitForLearningCounter(t, p, "skill_extract_ok", 1)
	waitForLearning(t, 2*time.Second, func() bool {
		return p.(sdk.Reporter).Report(context.Background()).Details["inflight"] == 0
	}, "skill inflight to clear")

	items := learningItems(t, st, string(conv))
	if len(items) != 1 {
		t.Fatalf("extracted skills=%d, want 1: %+v", len(items), items)
	}
	extracted := items[0]
	if extracted.Status != store.LearningStatusCandidate || extracted.Content != "先 shell 再 deploy_check" {
		t.Fatalf("unexpected extracted skill: %+v", extracted)
	}
	if len(extracted.ToolHints) != 2 || extracted.ToolHints[0] != "shell" || extracted.ToolHints[1] != "deploy_check" {
		t.Fatalf("skill hints were not intersected with successful chain: %+v", extracted.ToolHints)
	}

	// 模型未给出链内工具提示时，回退为完整成功链并清理非法工具名。
	run("success-2", "请执行其他流程", sdk.TraceTool{Name: "alpha_tool", OK: true}, sdk.TraceTool{Name: "beta_tool", OK: true})
	waitForLearningCounter(t, p, "skill_extract_ok", 2)
	items = learningItems(t, st, string(conv))
	if len(items) != 2 {
		t.Fatalf("extracted skills after second chain=%d, want 2: %+v", len(items), items)
	}
	var fallback store.LearningItemRecord
	for _, item := range items {
		if item.Content == "使用 alpha 再 beta" {
			fallback = item
		}
	}
	if len(fallback.ToolHints) != 2 || fallback.ToolHints[0] != "alpha_tool" || fallback.ToolHints[1] != "beta_tool" {
		t.Fatalf("fallback tool hints mismatch: %+v", fallback.ToolHints)
	}
	if err := p.(sdk.Stopper).Stop(context.Background()); err != nil {
		t.Fatalf("Stop: %v", err)
	}
}

func TestLearningStopCancelsInflightAndIsIdempotent(t *testing.T) {
	st := openLearningTestStore(t)
	llm := newCancelLearningLLM()
	p := newStoredLearningPlugin(st, learning.Config{SampleEvery: 1}, llm)
	conv := sdk.ConversationID("qq:group:stop-cancel")
	p.(sdk.Observer).Observe(context.Background(), messageEvent(conv, "这是一条会触发抽取的普通消息"))
	select {
	case <-llm.started:
	case <-time.After(2 * time.Second):
		t.Fatal("LLM extraction did not start")
	}
	report := p.(sdk.Reporter).Report(context.Background())
	if report.Details["inflight"] != 1 || report.Details["closed"] != false {
		t.Fatalf("unexpected report before Stop: %+v", report.Details)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	if err := p.(sdk.Stopper).Stop(ctx); err != nil {
		t.Fatalf("Stop: %v", err)
	}
	if err := p.(sdk.Stopper).Stop(context.Background()); err != nil {
		t.Fatalf("repeated Stop: %v", err)
	}
	report = p.(sdk.Reporter).Report(context.Background())
	if report.Details["inflight"] != 0 || report.Details["closed"] != true || report.Counters["sampled"] != 1 {
		t.Fatalf("unexpected report after Stop: details=%+v counters=%+v", report.Details, report.Counters)
	}

	// Stop 之后的成功工具链也不能再启动技能抽取或自定义抽取。
	turn := &sdk.Turn{
		ID:      "after-stop",
		Event:   messageEvent(conv, "请执行两个工具"),
		Actions: learningActionReply("完成"),
		Trace:   learningTrace(conv, sdk.TraceTool{Name: "shell", OK: true}, sdk.TraceTool{Name: "deploy_check", OK: true}),
	}
	if err := p.(sdk.TurnHook).AfterTurn(context.Background(), turn, sdk.TurnResult{TurnID: turn.ID, Trace: turn.Trace}); err != nil {
		t.Fatalf("AfterTurn after Stop: %v", err)
	}
	p.(sdk.Observer).Observe(context.Background(), messageEvent(conv, "停止之后的新普通消息"))
	time.Sleep(40 * time.Millisecond)
	if llm.Calls() != 1 {
		t.Fatalf("background LLM restarted after Stop: calls=%d", llm.Calls())
	}
}

func TestLearningReportAndConfigNormalization(t *testing.T) {
	st := openLearningTestStore(t)
	defaults := learning.DefaultConfig()
	for name, cfg := range map[string]learning.Config{
		"zero":      {},
		"negative":  {SampleEvery: -1, MaxContextItems: -5, MinConfidence: -0.2, PromoteAfterSuccess: -3},
		"too-large": {MinConfidence: 2},
	} {
		p := learning.NewWithStore(st, cfg, nil, nil)
		details := p.(sdk.Reporter).Report(context.Background()).Details
		if details["sample_every"] != defaults.SampleEvery ||
			details["max_context_items"] != defaults.MaxContextItems ||
			details["min_confidence"] != defaults.MinConfidence ||
			details["promote_after_success"] != defaults.PromoteAfterSuccess {
			t.Fatalf("%s config was not normalized: %+v", name, details)
		}
		if details["sampled_conversations"] != 0 || details["inflight"] != 0 || details["closed"] != false {
			t.Fatalf("%s initial report details mismatch: %+v", name, details)
		}
	}

	customCfg := learning.Config{SampleEvery: 3, MaxContextItems: 5, MinConfidence: 0.7, PromoteAfterSuccess: 4}
	custom := learning.NewWithStore(st, customCfg, nil, nil)
	details := custom.(sdk.Reporter).Report(context.Background()).Details
	if details["sample_every"] != 3 || details["max_context_items"] != 5 ||
		details["min_confidence"] != 0.7 || details["promote_after_success"] != 4 {
		t.Fatalf("valid custom config changed: %+v", details)
	}

	gate := make(chan struct{})
	llm := &scriptedLearningLLM{replies: []scriptedReply{{text: `{"items":[]}`}}, gate: gate}
	active := newStoredLearningPlugin(st, learning.Config{SampleEvery: 1}, llm)
	conv := sdk.ConversationID("qq:group:report")
	active.(sdk.Observer).Observe(context.Background(), messageEvent(conv, "用于验证运行中报告的一条普通消息"))
	waitForLearning(t, 2*time.Second, func() bool { return llm.Calls() == 1 }, "report test extraction to start")
	report := active.(sdk.Reporter).Report(context.Background())
	if report.Details["inflight"] != 1 || report.Details["sampled_conversations"] != 1 || report.Counters["sampled"] != 1 {
		t.Fatalf("active report mismatch: details=%+v counters=%+v", report.Details, report.Counters)
	}
	close(gate)
	waitForLearning(t, 2*time.Second, func() bool {
		r := active.(sdk.Reporter).Report(context.Background())
		return r.Details["inflight"] == 0 && r.Counters["extract_ok"] == 1
	}, "report test extraction to finish")
	if err := active.(sdk.Stopper).Stop(context.Background()); err != nil {
		t.Fatalf("Stop report plugin: %v", err)
	}
	if active.(sdk.Reporter).Report(context.Background()).Details["closed"] != true {
		t.Fatal("report did not expose closed state after Stop")
	}
}
