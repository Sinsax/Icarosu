package admin_test

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"icarosu/internal/plugins/interface/admin"
	"icarosu/internal/sdk"
)

type fakeView struct{}

func (fakeView) PluginStatuses() []sdk.PluginStatus {
	return []sdk.PluginStatus{{ID: "persona.default", Health: sdk.Healthy()}}
}
func (fakeView) PluginManual(id string) (string, bool) { return "manual for " + id, true }
func (fakeView) ToolManual(name string) (string, bool) { return "tool manual for " + name, true }
func (fakeView) ToolSchema(name string) (json.RawMessage, bool) {
	return json.RawMessage("{\"type\":\"object\"}"), true
}
func (fakeView) Metrics() map[string]int64             { return map[string]int64{"turns_total": 1} }
func (fakeView) Health(ctx context.Context) sdk.Health { return sdk.Healthy() }
func (fakeView) RecentTraces(limit int) []sdk.Trace {
	return []sdk.Trace{{TurnID: "t1"}}
}

type fullView struct{ fakeView }

func (fullView) ModuleReports(ctx context.Context) []sdk.ModuleReport {
	return []sdk.ModuleReport{{ID: "core.kernel", Kind: "core", Status: "running", Health: sdk.Healthy()}}
}
func (fullView) RecentLogs(filter sdk.LogFilter) []sdk.LogEntry {
	return []sdk.LogEntry{{Level: "info", Module: "kernel", Line: "kernel line"}}
}
func (fullView) AdapterStatuses() []sdk.AdapterStatus {
	return []sdk.AdapterStatus{{ID: "onebot", State: "stopped"}}
}
func (fullView) StartAdapter(ctx context.Context, id string) error   { return nil }
func (fullView) StopAdapter(ctx context.Context, id string) error    { return nil }
func (fullView) RestartAdapter(ctx context.Context, id string) error { return nil }
func (fullView) UpdateAdapterConfig(ctx context.Context, id string, patch map[string]any) (sdk.AdapterStatus, error) {
	return sdk.AdapterStatus{ID: id}, nil
}

type cognitiveView struct {
	fakeView
	emotion       sdk.EmotionState
	working       sdk.WorkingSet
	learning      []sdk.LearningItem
	memories      []sdk.MemoryItem
	lastConv      sdk.ConversationID
	lastScope     string
	lastStatus    string
	lastQuery     string
	lastKind      string
	lastLimit     int
	lastFilter    sdk.MemoryRecallFilter
	emotionCalls  int
	workingCalls  int
	learningCalls int
	recallCalls   int
	filteredCalls int
}

func (v *cognitiveView) Emotion(ctx context.Context, convID sdk.ConversationID) (sdk.EmotionState, error) {
	v.emotionCalls++
	v.lastConv = convID
	return v.emotion, nil
}
func (v *cognitiveView) WorkingSet(ctx context.Context, convID sdk.ConversationID) (sdk.WorkingSet, error) {
	v.workingCalls++
	v.lastConv = convID
	return v.working, nil
}
func (v *cognitiveView) Learning(ctx context.Context, scope, status string, limit int) ([]sdk.LearningItem, error) {
	v.learningCalls++
	v.lastScope, v.lastStatus, v.lastLimit = scope, status, limit
	return v.learning, nil
}
func (v *cognitiveView) RecallMemories(ctx context.Context, scope, query, kind string, limit int) ([]sdk.MemoryItem, error) {
	v.recallCalls++
	v.lastScope, v.lastQuery, v.lastKind, v.lastLimit = scope, query, kind, limit
	return v.memories, nil
}
func (v *cognitiveView) RecallMemoriesFiltered(ctx context.Context, filter sdk.MemoryRecallFilter) ([]sdk.MemoryItem, error) {
	v.filteredCalls++
	v.lastFilter = filter
	return v.memories, nil
}

type legacyMemoryView struct{ fakeView }

func (legacyMemoryView) RecallMemories(ctx context.Context, scope, query, kind string, limit int) ([]sdk.MemoryItem, error) {
	return nil, nil
}

func toolsByName(t *testing.T, p *admin.Plugin) map[string]sdk.Tool {
	t.Helper()
	byName := map[string]sdk.Tool{}
	for _, tool := range p.Tools() {
		byName[tool.Name] = tool
	}
	return byName
}

func TestAdminTools(t *testing.T) {
	p := admin.New(fakeView{}, nil).(*admin.Plugin)
	tools := p.Tools()
	if len(tools) != 15 {
		t.Fatalf("expected 15 tools, got %d", len(tools))
	}
	for _, tool := range tools {
		if !tool.AdminOnly {
			t.Fatalf("admin tool %q must be AdminOnly", tool.Name)
		}
		var schema map[string]any
		if err := json.Unmarshal(tool.Schema, &schema); err != nil {
			t.Fatalf("admin tool %q schema is not valid JSON: %v", tool.Name, err)
		}
		if schema["type"] != "object" {
			t.Fatalf("admin tool %q schema type = %v, want object", tool.Name, schema["type"])
		}
	}
	byName := toolsByName(t, p)
	for _, name := range []string{"memory_correct", "memory_forget", "memory_restore", "learning_correct"} {
		if _, ok := byName[name]; !ok {
			t.Fatalf("missing governance tool %q", name)
		}
	}
	res, err := byName["admin_plugins"].Execute(context.Background(), sdk.ToolCall{})
	if err != nil || !strings.Contains(res.Text, "persona.default") {
		t.Fatalf("admin_plugins: %v %q", err, res.Text)
	}
	res, err = byName["read_manual"].Execute(context.Background(), sdk.ToolCall{Arguments: []byte(`{"target":"tool:time_now"}`)})
	if err != nil || !strings.Contains(res.Text, "tool manual") {
		t.Fatalf("read_manual: %v %q", err, res.Text)
	}
	// 不支持可选视图时返回错误。
	if _, err := byName["admin_modules"].Execute(context.Background(), sdk.ToolCall{}); err == nil {
		t.Fatal("expected module view error")
	}
	if _, err := byName["admin_emotion"].Execute(context.Background(), sdk.ToolCall{Arguments: []byte(`{"conversation_id":"c1"}`)}); err == nil {
		t.Fatal("expected cognitive view error")
	}
	if _, err := byName["admin_memory_recall"].Execute(context.Background(), sdk.ToolCall{Arguments: []byte(`{"query":"x"}`)}); err == nil {
		t.Fatal("expected memory recall view error")
	}
}

func TestAdminObservabilityTools(t *testing.T) {
	p := admin.New(fullView{}, nil).(*admin.Plugin)
	byName := toolsByName(t, p)
	ctx := context.Background()
	res, err := byName["admin_modules"].Execute(ctx, sdk.ToolCall{})
	if err != nil || !strings.Contains(res.Text, "core.kernel") {
		t.Fatalf("admin_modules: %v %q", err, res.Text)
	}
	res, err = byName["admin_logs"].Execute(ctx, sdk.ToolCall{Arguments: []byte(`{"limit":10,"module":"kernel"}`)})
	if err != nil || !strings.Contains(res.Text, "kernel line") {
		t.Fatalf("admin_logs: %v %q", err, res.Text)
	}
	res, err = byName["admin_adapters"].Execute(ctx, sdk.ToolCall{})
	if err != nil || !strings.Contains(res.Text, "onebot") {
		t.Fatalf("admin_adapters: %v %q", err, res.Text)
	}
	res, err = byName["admin_status"].Execute(ctx, sdk.ToolCall{})
	if err != nil || !strings.Contains(res.Text, "modules") {
		t.Fatalf("admin_status: %v %q", err, res.Text)
	}
	if report := p.Report(ctx); report.Counters["tool_modules_calls"] != 1 || report.Details["tools"] != 15 {
		t.Fatalf("unexpected report: %+v", report)
	}
}

func TestAdminCognitiveTools(t *testing.T) {
	v := &cognitiveView{
		emotion:  sdk.EmotionState{Valence: 0.25, Label: "calm"},
		working:  sdk.WorkingSet{ConversationID: "conv-1", Summary: "summary"},
		learning: []sdk.LearningItem{{ID: "learn-1", Scope: "qq:group:1", Status: "active"}},
		memories: []sdk.MemoryItem{{ID: "mem-1", Scope: "qq:group:1", Content: "deploy checklist"}},
	}
	p := admin.New(v, nil).(*admin.Plugin)
	byName := toolsByName(t, p)
	ctx := context.Background()

	res, err := byName["admin_emotion"].Execute(ctx, sdk.ToolCall{Arguments: []byte(`{"conversation_id":" conv-1 "}`)})
	if err != nil || !strings.Contains(res.Text, "calm") || v.lastConv != "conv-1" || v.emotionCalls != 1 {
		t.Fatalf("admin_emotion: result=%q err=%v lastConv=%q calls=%d", res.Text, err, v.lastConv, v.emotionCalls)
	}
	res, err = byName["admin_working_set"].Execute(ctx, sdk.ToolCall{Arguments: []byte(`{"conversation_id":"conv-1"}`)})
	if err != nil || !strings.Contains(res.Text, "summary") || v.lastConv != "conv-1" || v.workingCalls != 1 {
		t.Fatalf("admin_working_set: result=%q err=%v lastConv=%q calls=%d", res.Text, err, v.lastConv, v.workingCalls)
	}

	res, err = byName["admin_learning"].Execute(ctx, sdk.ToolCall{Arguments: []byte(`{"scope":" qq:group:1 ","status":" active "}`)})
	if err != nil || !strings.Contains(res.Text, "learn-1") || v.lastScope != "qq:group:1" || v.lastStatus != "active" || v.lastLimit != 50 {
		t.Fatalf("admin_learning default: result=%q err=%v scope=%q status=%q limit=%d", res.Text, err, v.lastScope, v.lastStatus, v.lastLimit)
	}
	res, err = byName["admin_learning"].Execute(ctx, sdk.ToolCall{Arguments: []byte(`{"limit":999}`)})
	if err != nil || !strings.Contains(res.Text, "learn-1") || v.lastLimit != 200 {
		t.Fatalf("admin_learning cap: result=%q err=%v limit=%d", res.Text, err, v.lastLimit)
	}
	v.learning = nil
	res, err = byName["admin_learning"].Execute(ctx, sdk.ToolCall{})
	if err != nil || res.Text != "[]" {
		t.Fatalf("admin_learning nil result: %q %v", res.Text, err)
	}

	res, err = byName["admin_memory_recall"].Execute(ctx, sdk.ToolCall{Arguments: []byte(`{"scope":" qq:group:1 ","query":" deploy ","kind":" fact ","limit":999}`)})
	if err != nil || !strings.Contains(res.Text, "deploy checklist") || v.lastScope != "qq:group:1" || v.lastQuery != "deploy" || v.lastKind != "fact" || v.lastLimit != 100 {
		t.Fatalf("admin_memory_recall: result=%q err=%v scope=%q query=%q kind=%q limit=%d", res.Text, err, v.lastScope, v.lastQuery, v.lastKind, v.lastLimit)
	}
	res, err = byName["admin_memory_recall"].Execute(ctx, sdk.ToolCall{Arguments: []byte(`{"query":"deploy"}`)})
	if err != nil || v.lastLimit != 10 {
		t.Fatalf("admin_memory_recall default limit: result=%q err=%v limit=%d", res.Text, err, v.lastLimit)
	}
	v.memories = nil
	res, err = byName["admin_memory_recall"].Execute(ctx, sdk.ToolCall{Arguments: []byte(`{"query":"deploy"}`)})
	if err != nil || res.Text != "[]" {
		t.Fatalf("admin_memory_recall nil result: %q %v", res.Text, err)
	}

	// 出现 status/since/until 时改走结构化过滤视图，并严格透传解析后的条件。
	res, err = byName["admin_memory_recall"].Execute(ctx, sdk.ToolCall{Arguments: []byte(`{"scope":" qq:group:1 ","query":" deploy ","kind":" profile ","status":" ARCHIVED ","since":"2026-06-01T01:02:03Z","until":"2026-06-02T01:02:03Z","limit":999}`)})
	since := time.Date(2026, 6, 1, 1, 2, 3, 0, time.UTC)
	until := time.Date(2026, 6, 2, 1, 2, 3, 0, time.UTC)
	if err != nil || v.filteredCalls != 1 || v.lastFilter.Scope != "qq:group:1" || v.lastFilter.Query != "deploy" || v.lastFilter.Kind != "profile" || v.lastFilter.Status != "archived" || !v.lastFilter.Since.Equal(since) || !v.lastFilter.Until.Equal(until) || v.lastFilter.Limit != 100 {
		t.Fatalf("admin_memory_recall filtered: result=%q err=%v filteredCalls=%d filter=%+v", res.Text, err, v.filteredCalls, v.lastFilter)
	}
}

func TestAdminMemoryRecallAdvancedFilterValidation(t *testing.T) {
	v := &cognitiveView{memories: []sdk.MemoryItem{{ID: "mem-1"}}}
	p := admin.New(v, nil).(*admin.Plugin)
	recall := toolsByName(t, p)["admin_memory_recall"]
	ctx := context.Background()

	for _, raw := range []string{
		`{"query":"deploy","status":"bogus"}`,
		`{"query":"deploy","since":"yesterday"}`,
		`{"query":"deploy","until":"2026-06-01"}`,
		`{"query":"deploy","since":"2026-06-02T00:00:00Z","until":"2026-06-01T00:00:00Z"}`,
	} {
		if _, err := recall.Execute(ctx, sdk.ToolCall{Arguments: []byte(raw)}); err == nil {
			t.Fatalf("advanced filters must reject %s", raw)
		}
	}
	if v.filteredCalls != 0 {
		t.Fatalf("invalid filters reached view: calls=%d", v.filteredCalls)
	}

	// 即使过滤值留空，只要高级字段出现在参数里，也不能静默走旧接口。
	if _, err := recall.Execute(ctx, sdk.ToolCall{Arguments: []byte(`{"query":"deploy","status":""}`)}); err != nil || v.filteredCalls != 1 {
		t.Fatalf("empty status should remain a filtered recall: err=%v calls=%d", err, v.filteredCalls)
	}

	legacy := admin.New(legacyMemoryView{}, nil).(*admin.Plugin)
	legacyRecall := toolsByName(t, legacy)["admin_memory_recall"]
	if _, err := legacyRecall.Execute(ctx, sdk.ToolCall{Arguments: []byte(`{"query":"deploy"}`)}); err != nil {
		t.Fatalf("legacy recall view should remain compatible: %v", err)
	}
	if _, err := legacyRecall.Execute(ctx, sdk.ToolCall{Arguments: []byte(`{"query":"deploy","status":"active"}`)}); err == nil || !strings.Contains(err.Error(), "filtered view") {
		t.Fatalf("legacy view must reject advanced filters explicitly: %v", err)
	}
}

func TestAdminCognitiveToolValidationAndCounters(t *testing.T) {
	v := &cognitiveView{}
	p := admin.New(v, nil).(*admin.Plugin)
	byName := toolsByName(t, p)
	ctx := context.Background()

	for _, name := range []string{"admin_emotion", "admin_working_set"} {
		if _, err := byName[name].Execute(ctx, sdk.ToolCall{Arguments: []byte(`{}`)}); err == nil {
			t.Fatalf("%s must require conversation_id", name)
		}
		if _, err := byName[name].Execute(ctx, sdk.ToolCall{Arguments: []byte(`{"conversation_id":"   "}`)}); err == nil {
			t.Fatalf("%s must reject blank conversation_id", name)
		}
	}
	if _, err := byName["admin_memory_recall"].Execute(ctx, sdk.ToolCall{Arguments: []byte(`{}`)}); err == nil {
		t.Fatal("admin_memory_recall must require query")
	}
	if _, err := byName["admin_memory_recall"].Execute(ctx, sdk.ToolCall{Arguments: []byte(`{"query":"  "}`)}); err == nil {
		t.Fatal("admin_memory_recall must reject blank query")
	}

	_, _ = byName["admin_emotion"].Execute(ctx, sdk.ToolCall{Arguments: []byte(`{"conversation_id":"c1"}`)})
	_, _ = byName["admin_working_set"].Execute(ctx, sdk.ToolCall{Arguments: []byte(`{"conversation_id":"c1"}`)})
	_, _ = byName["admin_learning"].Execute(ctx, sdk.ToolCall{})
	_, _ = byName["admin_memory_recall"].Execute(ctx, sdk.ToolCall{Arguments: []byte(`{"query":"x"}`)})
	report := p.Report(ctx)
	if report.Details["tools"] != 15 || report.Counters["tool_emotion_calls"] != 3 || report.Counters["tool_working_set_calls"] != 3 || report.Counters["tool_learning_calls"] != 1 || report.Counters["tool_memory_recall_calls"] != 3 {
		t.Fatalf("unexpected cognitive report: %+v", report)
	}
}

type governanceView struct {
	cognitiveView

	memoryCorrectResult   sdk.CognitiveMutationResult
	memoryForgetResult    sdk.CognitiveMutationResult
	memoryRestoreResult   sdk.CognitiveMutationResult
	learningCorrectResult sdk.CognitiveMutationResult

	lastMemoryCorrect   sdk.MemoryGovernanceRequest
	lastMemoryForget    sdk.MemoryTargetRequest
	lastMemoryRestore   sdk.MemoryTargetRequest
	lastLearningCorrect sdk.LearningCorrectionRequest

	memoryCorrectCalls   int
	memoryForgetCalls    int
	memoryRestoreCalls   int
	learningCorrectCalls int
}

func newGovernanceView() *governanceView {
	return &governanceView{
		cognitiveView: cognitiveView{
			learning: []sdk.LearningItem{{ID: "learn-1"}},
			memories: []sdk.MemoryItem{{ID: "mem-1"}},
		},
		memoryCorrectResult: sdk.CognitiveMutationResult{
			Domain: "memory", Action: "correct", Scope: "qq:group:1", TargetID: "mem-1",
			RelatedID: "mem-2", SupersedesID: "mem-1", BeforeStatus: "active", AfterStatus: "active",
			DryRun: true, AuditID: 101,
		},
		memoryForgetResult: sdk.CognitiveMutationResult{
			Domain: "memory", Action: "forget", Scope: "qq:group:1", TargetID: "mem-1",
			BeforeStatus: "active", AfterStatus: "deleted", DryRun: true, AuditID: 102,
		},
		memoryRestoreResult: sdk.CognitiveMutationResult{
			Domain: "memory", Action: "restore", Scope: "qq:group:1", TargetID: "mem-1",
			BeforeStatus: "deleted", AfterStatus: "active", DryRun: true, AuditID: 103,
		},
		learningCorrectResult: sdk.CognitiveMutationResult{
			Domain: "learning", Action: "correct", Scope: "qq:group:1", TargetID: "learn-1",
			RelatedID: "learn-2", SupersedesID: "learn-1", BeforeStatus: "active", AfterStatus: "active",
			DryRun: true, AuditID: 104,
		},
	}
}

func (v *governanceView) CorrectMemory(ctx context.Context, req sdk.MemoryGovernanceRequest) (sdk.CognitiveMutationResult, error) {
	v.memoryCorrectCalls++
	v.lastMemoryCorrect = req
	return v.memoryCorrectResult, nil
}

func (v *governanceView) ForgetMemory(ctx context.Context, req sdk.MemoryTargetRequest) (sdk.CognitiveMutationResult, error) {
	v.memoryForgetCalls++
	v.lastMemoryForget = req
	return v.memoryForgetResult, nil
}

func (v *governanceView) RestoreMemory(ctx context.Context, req sdk.MemoryTargetRequest) (sdk.CognitiveMutationResult, error) {
	v.memoryRestoreCalls++
	v.lastMemoryRestore = req
	return v.memoryRestoreResult, nil
}

func (v *governanceView) CorrectLearning(ctx context.Context, req sdk.LearningCorrectionRequest) (sdk.CognitiveMutationResult, error) {
	v.learningCorrectCalls++
	v.lastLearningCorrect = req
	return v.learningCorrectResult, nil
}

func (v *governanceView) resultFor(tool string) sdk.CognitiveMutationResult {
	switch tool {
	case "memory_correct":
		return v.memoryCorrectResult
	case "memory_forget":
		return v.memoryForgetResult
	case "memory_restore":
		return v.memoryRestoreResult
	case "learning_correct":
		return v.learningCorrectResult
	default:
		return sdk.CognitiveMutationResult{}
	}
}

func decodeCognitiveMutationResult(t *testing.T, text string) sdk.CognitiveMutationResult {
	t.Helper()
	var got sdk.CognitiveMutationResult
	if err := json.Unmarshal([]byte(text), &got); err != nil {
		t.Fatalf("decode governance result %q: %v", text, err)
	}
	return got
}

func TestAdminGovernanceDryRunDefaultScopeAndResponse(t *testing.T) {
	tests := []struct {
		name   string
		args   string
		verify func(t *testing.T, v *governanceView)
	}{
		{
			name: "memory_correct",
			args: `{"target_id":"mem-1","content":"  corrected  ","reason":"fix typo","dry_run":true}`,
			verify: func(t *testing.T, v *governanceView) {
				req := v.lastMemoryCorrect
				if v.memoryCorrectCalls != 1 || req.Scope != "conv-default" || req.TargetID != "mem-1" ||
					req.Content != "corrected" || req.Reason != "fix typo" || req.ActorID != "actor-1" ||
					req.ActorIsAdmin || req.CrossScope || !req.DryRun || req.Confirm {
					t.Fatalf("unexpected memory_correct request: calls=%d req=%+v", v.memoryCorrectCalls, req)
				}
			},
		},
		{
			name: "memory_forget",
			args: `{"id":"mem-1","reason":"privacy","dry_run":true}`,
			verify: func(t *testing.T, v *governanceView) {
				req := v.lastMemoryForget
				if v.memoryForgetCalls != 1 || req.Scope != "conv-default" || req.TargetID != "mem-1" ||
					req.Reason != "privacy" || req.ActorID != "actor-1" || req.ActorIsAdmin ||
					req.CrossScope || !req.DryRun || req.Confirm {
					t.Fatalf("unexpected memory_forget request: calls=%d req=%+v", v.memoryForgetCalls, req)
				}
			},
		},
		{
			name: "memory_restore",
			args: `{"target_id":"mem-1","reason":"undo","dry_run":true}`,
			verify: func(t *testing.T, v *governanceView) {
				req := v.lastMemoryRestore
				if v.memoryRestoreCalls != 1 || req.Scope != "conv-default" || req.TargetID != "mem-1" ||
					req.Reason != "undo" || req.ActorID != "actor-1" || req.ActorIsAdmin ||
					req.CrossScope || !req.DryRun || req.Confirm {
					t.Fatalf("unexpected memory_restore request: calls=%d req=%+v", v.memoryRestoreCalls, req)
				}
			},
		},
		{
			name: "learning_correct",
			args: `{"id":"learn-1","title":" keep this ","dry_run":true}`,
			verify: func(t *testing.T, v *governanceView) {
				req := v.lastLearningCorrect
				if v.learningCorrectCalls != 1 || req.Scope != "conv-default" || req.TargetID != "learn-1" ||
					req.Title != " keep this " || req.Content != "" || req.ActorID != "actor-1" ||
					req.ActorIsAdmin || req.CrossScope || !req.DryRun || req.Confirm {
					t.Fatalf("unexpected learning_correct request: calls=%d req=%+v", v.learningCorrectCalls, req)
				}
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			v := newGovernanceView()
			p := admin.New(v, nil).(*admin.Plugin)
			call := sdk.ToolCall{
				Arguments:    []byte(tt.args),
				Conversation: sdk.Conversation{ID: "  conv-default  "},
				Actor:        sdk.Actor{ID: "actor-1"},
			}
			res, err := toolsByName(t, p)[tt.name].Execute(context.Background(), call)
			if err != nil {
				t.Fatalf("%s dry_run failed: %v", tt.name, err)
			}
			tt.verify(t, v)
			got := decodeCognitiveMutationResult(t, res.Text)
			want := v.resultFor(tt.name)
			if got != want {
				t.Fatalf("%s response mismatch: got %+v want %+v", tt.name, got, want)
			}
		})
	}
}

func TestAdminGovernanceConfirmPassesThroughAndTrimsScope(t *testing.T) {
	tests := []struct {
		name   string
		args   string
		verify func(t *testing.T, v *governanceView)
	}{
		{
			name: "memory_correct",
			args: `{"target_id":"mem-1","id":" mem-1 ","scope":"  qq:group:explicit  ","content":"fixed","confirm":true}`,
			verify: func(t *testing.T, v *governanceView) {
				req := v.lastMemoryCorrect
				if v.memoryCorrectCalls != 1 || req.Scope != "qq:group:explicit" || req.TargetID != "mem-1" ||
					req.Content != "fixed" || req.DryRun || !req.Confirm {
					t.Fatalf("unexpected confirmed memory_correct request: calls=%d req=%+v", v.memoryCorrectCalls, req)
				}
			},
		},
		{
			name: "memory_forget",
			args: `{"target_id":"mem-1","scope":"  qq:group:explicit  ","reason":"remove","confirm":true}`,
			verify: func(t *testing.T, v *governanceView) {
				req := v.lastMemoryForget
				if v.memoryForgetCalls != 1 || req.Scope != "qq:group:explicit" || req.TargetID != "mem-1" ||
					req.Reason != "remove" || req.DryRun || !req.Confirm {
					t.Fatalf("unexpected confirmed memory_forget request: calls=%d req=%+v", v.memoryForgetCalls, req)
				}
			},
		},
		{
			name: "memory_restore",
			args: `{"id":"mem-1","scope":"  qq:group:explicit  ","confirm":true}`,
			verify: func(t *testing.T, v *governanceView) {
				req := v.lastMemoryRestore
				if v.memoryRestoreCalls != 1 || req.Scope != "qq:group:explicit" || req.TargetID != "mem-1" ||
					req.DryRun || !req.Confirm {
					t.Fatalf("unexpected confirmed memory_restore request: calls=%d req=%+v", v.memoryRestoreCalls, req)
				}
			},
		},
		{
			name: "learning_correct",
			args: `{"target_id":"learn-1","id":"learn-1","scope":"  qq:group:explicit  ","confirm":true}`,
			verify: func(t *testing.T, v *governanceView) {
				req := v.lastLearningCorrect
				if v.learningCorrectCalls != 1 || req.Scope != "qq:group:explicit" || req.TargetID != "learn-1" ||
					req.Content != "" || req.DryRun || !req.Confirm {
					t.Fatalf("unexpected confirmed learning_correct request: calls=%d req=%+v", v.learningCorrectCalls, req)
				}
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			v := newGovernanceView()
			p := admin.New(v, nil).(*admin.Plugin)
			call := sdk.ToolCall{
				Arguments:    []byte(tt.args),
				Conversation: sdk.Conversation{ID: "qq:group:explicit"},
				Actor:        sdk.Actor{ID: "actor-2"},
			}
			res, err := toolsByName(t, p)[tt.name].Execute(context.Background(), call)
			if err != nil {
				t.Fatalf("%s confirmed call failed: %v", tt.name, err)
			}
			tt.verify(t, v)
			if !json.Valid([]byte(res.Text)) {
				t.Fatalf("%s returned invalid JSON: %q", tt.name, res.Text)
			}
		})
	}
}

func TestAdminGovernanceFullArgumentMapping(t *testing.T) {
	v := newGovernanceView()
	p := admin.New(v, nil).(*admin.Plugin)
	byName := toolsByName(t, p)
	ctx := context.Background()
	call := sdk.ToolCall{
		Conversation: sdk.Conversation{ID: "qq:group:map"},
		Actor:        sdk.Actor{ID: "actor-map"},
	}

	call.Arguments = []byte(`{"target_id":" mem-9 ","id":" mem-9 ","scope":"  qq:group:map  ","content":"  fixed  ","kind":"preference","tags":["ops","stable"],"source":"admin","confidence":0.75,"strength":1.25,"frozen":true,"reason":"repair","source_event_id":"  evt-1  ","source_message_seq":42,"dry_run":true}`)
	if _, err := byName["memory_correct"].Execute(ctx, call); err != nil {
		t.Fatalf("memory_correct full mapping failed: %v", err)
	}
	memReq := v.lastMemoryCorrect
	if v.memoryCorrectCalls != 1 || memReq.Scope != "qq:group:map" || memReq.TargetID != "mem-9" ||
		memReq.Content != "fixed" || memReq.Kind != "preference" || len(memReq.Tags) != 2 ||
		memReq.Tags[0] != "ops" || memReq.Tags[1] != "stable" || memReq.Source != "admin" ||
		memReq.Confidence != 0.75 || memReq.Strength != 1.25 || !memReq.Frozen ||
		memReq.Reason != "repair" || memReq.ActorID != "actor-map" || memReq.ActorIsAdmin ||
		memReq.SourceEventID != "evt-1" || memReq.SourceMessageSeq != 42 ||
		memReq.CrossScope || !memReq.DryRun || memReq.Confirm {
		t.Fatalf("unexpected full memory_correct request: calls=%d req=%+v", v.memoryCorrectCalls, memReq)
	}

	call.Conversation.ID = "qq:group:learn"
	call.Arguments = []byte(`{"target_id":" learn-9 ","id":" learn-9 ","scope":" qq:group:learn ","kind":"skill","title":"Deploy skill","content":"","trigger":"when deploying","tool_hints":["shell","git"],"tags":["ops"],"confidence":0.9,"status":"active","frozen":true,"reason":"clarify","source_event_id":" evt-2 ","source_message_seq":7,"confirm":true}`)
	if _, err := byName["learning_correct"].Execute(ctx, call); err != nil {
		t.Fatalf("learning_correct full mapping failed: %v", err)
	}
	learnReq := v.lastLearningCorrect
	if v.learningCorrectCalls != 1 || learnReq.Scope != "qq:group:learn" || learnReq.TargetID != "learn-9" ||
		learnReq.Kind != "skill" || learnReq.Title != "Deploy skill" || learnReq.Content != "" ||
		learnReq.Trigger != "when deploying" || len(learnReq.ToolHints) != 2 ||
		learnReq.ToolHints[0] != "shell" || learnReq.ToolHints[1] != "git" ||
		len(learnReq.Tags) != 1 || learnReq.Tags[0] != "ops" || learnReq.Confidence != 0.9 ||
		learnReq.Status != "active" || !learnReq.Frozen || learnReq.Reason != "clarify" ||
		learnReq.ActorID != "actor-map" || learnReq.ActorIsAdmin || learnReq.SourceEventID != "evt-2" ||
		learnReq.SourceMessageSeq != 7 || learnReq.CrossScope || learnReq.DryRun || !learnReq.Confirm {
		t.Fatalf("unexpected full learning_correct request: calls=%d req=%+v", v.learningCorrectCalls, learnReq)
	}
}

func TestAdminGovernanceCrossScopeAuthorization(t *testing.T) {
	tests := []struct {
		name   string
		args   string
		calls  func(*governanceView) int
		verify func(t *testing.T, v *governanceView)
	}{
		{
			name:  "memory_correct",
			args:  `{"target_id":"mem-1","scope":"scope-other","content":"fixed","cross_scope":true,"dry_run":true}`,
			calls: func(v *governanceView) int { return v.memoryCorrectCalls },
			verify: func(t *testing.T, v *governanceView) {
				req := v.lastMemoryCorrect
				if req.Scope != "scope-other" || !req.CrossScope || !req.DryRun || req.ActorID != "admin-1" || !req.ActorIsAdmin {
					t.Fatalf("unexpected cross-scope memory_correct request: %+v", req)
				}
			},
		},
		{
			name:  "memory_forget",
			args:  `{"target_id":"mem-1","scope":"scope-other","cross_scope":true,"dry_run":true}`,
			calls: func(v *governanceView) int { return v.memoryForgetCalls },
			verify: func(t *testing.T, v *governanceView) {
				req := v.lastMemoryForget
				if req.Scope != "scope-other" || !req.CrossScope || !req.DryRun || req.ActorID != "admin-1" || !req.ActorIsAdmin {
					t.Fatalf("unexpected cross-scope memory_forget request: %+v", req)
				}
			},
		},
		{
			name:  "memory_restore",
			args:  `{"target_id":"mem-1","scope":"scope-other","cross_scope":true,"dry_run":true}`,
			calls: func(v *governanceView) int { return v.memoryRestoreCalls },
			verify: func(t *testing.T, v *governanceView) {
				req := v.lastMemoryRestore
				if req.Scope != "scope-other" || !req.CrossScope || !req.DryRun || req.ActorID != "admin-1" || !req.ActorIsAdmin {
					t.Fatalf("unexpected cross-scope memory_restore request: %+v", req)
				}
			},
		},
		{
			name:  "learning_correct",
			args:  `{"target_id":"learn-1","scope":"scope-other","cross_scope":true,"dry_run":true}`,
			calls: func(v *governanceView) int { return v.learningCorrectCalls },
			verify: func(t *testing.T, v *governanceView) {
				req := v.lastLearningCorrect
				if req.Scope != "scope-other" || !req.CrossScope || !req.DryRun || req.ActorID != "admin-1" || !req.ActorIsAdmin {
					t.Fatalf("unexpected cross-scope learning_correct request: %+v", req)
				}
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			v := newGovernanceView()
			p := admin.New(v, nil).(*admin.Plugin)
			tool := toolsByName(t, p)[tt.name]
			call := sdk.ToolCall{
				Arguments:    []byte(tt.args),
				Conversation: sdk.Conversation{ID: "conv-origin"},
				Actor:        sdk.Actor{ID: "user-1", IsAdmin: false},
			}
			if _, err := tool.Execute(context.Background(), call); err == nil || !strings.Contains(err.Error(), "cross-scope") {
				t.Fatalf("non-admin cross-scope call must be rejected: %v", err)
			}
			if got := tt.calls(v); got != 0 {
				t.Fatalf("non-admin cross-scope call reached view: calls=%d", got)
			}

			call.Actor = sdk.Actor{ID: "admin-1", IsAdmin: true}
			res, err := tool.Execute(context.Background(), call)
			if err != nil {
				t.Fatalf("admin cross-scope call failed: %v", err)
			}
			if got := tt.calls(v); got != 1 {
				t.Fatalf("admin cross-scope call count=%d, want 1", got)
			}
			if !json.Valid([]byte(res.Text)) {
				t.Fatalf("admin cross-scope response is not JSON: %q", res.Text)
			}
			tt.verify(t, v)
		})
	}
}

func TestAdminGovernanceValidation(t *testing.T) {
	v := newGovernanceView()
	p := admin.New(v, nil).(*admin.Plugin)
	byName := toolsByName(t, p)
	ctx := context.Background()

	tests := []struct {
		name    string
		tool    string
		args    string
		wantErr string
	}{
		{name: "memory_correct/missing_target", tool: "memory_correct", args: `{"scope":"scope-1","content":"fixed","dry_run":true}`, wantErr: "target_id"},
		{name: "memory_forget/missing_target", tool: "memory_forget", args: `{"scope":"scope-1","dry_run":true}`, wantErr: "target_id"},
		{name: "memory_restore/missing_target", tool: "memory_restore", args: `{"scope":"scope-1","dry_run":true}`, wantErr: "target_id"},
		{name: "learning_correct/missing_target", tool: "learning_correct", args: `{"scope":"scope-1","dry_run":true}`, wantErr: "target_id"},
		{name: "memory_correct/conflicting_target", tool: "memory_correct", args: `{"target_id":"target-a","id":"target-b","scope":"scope-1","content":"fixed","dry_run":true}`, wantErr: "must match"},
		{name: "memory_forget/conflicting_target", tool: "memory_forget", args: `{"target_id":"target-a","id":"target-b","scope":"scope-1","dry_run":true}`, wantErr: "must match"},
		{name: "memory_restore/conflicting_target", tool: "memory_restore", args: `{"target_id":"target-a","id":"target-b","scope":"scope-1","dry_run":true}`, wantErr: "must match"},
		{name: "learning_correct/conflicting_target", tool: "learning_correct", args: `{"target_id":"target-a","id":"target-b","scope":"scope-1","dry_run":true}`, wantErr: "must match"},
		{name: "memory_correct/missing_scope", tool: "memory_correct", args: `{"target_id":"target-a","content":"fixed","dry_run":true}`, wantErr: "scope is required"},
		{name: "memory_forget/missing_scope", tool: "memory_forget", args: `{"target_id":"target-a","dry_run":true}`, wantErr: "scope is required"},
		{name: "memory_restore/missing_scope", tool: "memory_restore", args: `{"target_id":"target-a","dry_run":true}`, wantErr: "scope is required"},
		{name: "learning_correct/missing_scope", tool: "learning_correct", args: `{"target_id":"target-a","dry_run":true}`, wantErr: "scope is required"},
		{name: "memory_correct/missing_confirm", tool: "memory_correct", args: `{"target_id":"target-a","scope":"scope-1","content":"fixed"}`, wantErr: "confirm"},
		{name: "memory_forget/missing_confirm", tool: "memory_forget", args: `{"target_id":"target-a","scope":"scope-1"}`, wantErr: "confirm"},
		{name: "memory_restore/missing_confirm", tool: "memory_restore", args: `{"target_id":"target-a","scope":"scope-1"}`, wantErr: "confirm"},
		{name: "learning_correct/missing_confirm", tool: "learning_correct", args: `{"target_id":"target-a","scope":"scope-1"}`, wantErr: "confirm"},
		{name: "memory_correct/malformed_json", tool: "memory_correct", args: `{"target_id":`, wantErr: "invalid"},
		{name: "memory_forget/malformed_json", tool: "memory_forget", args: `{"target_id":`, wantErr: "invalid"},
		{name: "memory_restore/malformed_json", tool: "memory_restore", args: `{"target_id":`, wantErr: "invalid"},
		{name: "learning_correct/malformed_json", tool: "learning_correct", args: `{"target_id":`, wantErr: "invalid"},
		{name: "memory_correct/wrong_type", tool: "memory_correct", args: `{"target_id":"target-a","scope":"scope-1","content":"fixed","source_message_seq":"many","dry_run":true}`, wantErr: "invalid"},
		{name: "memory_forget/wrong_type", tool: "memory_forget", args: `{"target_id":"target-a","scope":"scope-1","cross_scope":"yes","dry_run":true}`, wantErr: "invalid"},
		{name: "memory_restore/wrong_type", tool: "memory_restore", args: `{"target_id":"target-a","scope":"scope-1","dry_run":[]}`, wantErr: "invalid"},
		{name: "learning_correct/wrong_type", tool: "learning_correct", args: `{"target_id":"target-a","scope":"scope-1","tool_hints":"shell","dry_run":true}`, wantErr: "invalid"},
		{name: "memory_correct/blank_content", tool: "memory_correct", args: `{"target_id":"target-a","scope":"scope-1","content":"   ","dry_run":true}`, wantErr: "content is required"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if _, err := byName[tt.tool].Execute(ctx, sdk.ToolCall{Arguments: []byte(tt.args)}); err == nil || !strings.Contains(err.Error(), tt.wantErr) {
				t.Fatalf("expected error containing %q, got %v", tt.wantErr, err)
			}
		})
	}
	if v.memoryCorrectCalls != 0 || v.memoryForgetCalls != 0 || v.memoryRestoreCalls != 0 || v.learningCorrectCalls != 0 {
		t.Fatalf("invalid governance calls reached view: correct=%d forget=%d restore=%d learning=%d",
			v.memoryCorrectCalls, v.memoryForgetCalls, v.memoryRestoreCalls, v.learningCorrectCalls)
	}
}

func TestAdminGovernanceOptionalViewCompatibility(t *testing.T) {
	p := admin.New(legacyMemoryView{}, nil).(*admin.Plugin)
	byName := toolsByName(t, p)
	ctx := context.Background()

	// 旧只读视图仍可执行基础 recall；治理工具是可选扩展，不应被强制要求。
	if _, err := byName["admin_memory_recall"].Execute(ctx, sdk.ToolCall{Arguments: []byte(`{"query":"deploy"}`)}); err != nil {
		t.Fatalf("legacy recall view should remain compatible: %v", err)
	}
	tests := []struct {
		tool string
		args string
		want string
	}{
		{tool: "memory_correct", args: `{"target_id":"mem-1","scope":"scope-1","content":"fixed","dry_run":true}`, want: "memory governance view"},
		{tool: "memory_forget", args: `{"target_id":"mem-1","scope":"scope-1","dry_run":true}`, want: "memory governance view"},
		{tool: "memory_restore", args: `{"target_id":"mem-1","scope":"scope-1","dry_run":true}`, want: "memory governance view"},
		{tool: "learning_correct", args: `{"target_id":"learn-1","scope":"scope-1","dry_run":true}`, want: "learning governance view"},
	}
	for _, tt := range tests {
		if _, err := byName[tt.tool].Execute(ctx, sdk.ToolCall{Arguments: []byte(tt.args)}); err == nil || !strings.Contains(err.Error(), tt.want) {
			t.Fatalf("%s must reject unavailable optional view: %v", tt.tool, err)
		}
	}
}

func TestAdminGovernanceCountersAndReport(t *testing.T) {
	v := newGovernanceView()
	p := admin.New(v, nil).(*admin.Plugin)
	byName := toolsByName(t, p)
	ctx := context.Background()

	calls := []struct {
		tool string
		args string
	}{
		{tool: "memory_correct", args: `{"target_id":"mem-1","scope":"scope-1","content":"fixed","dry_run":true}`},
		{tool: "memory_forget", args: `{"target_id":"mem-1","scope":"scope-1","dry_run":true}`},
		{tool: "memory_restore", args: `{"target_id":"mem-1","scope":"scope-1","dry_run":true}`},
		{tool: "learning_correct", args: `{"target_id":"learn-1","scope":"scope-1","dry_run":true}`},
	}
	for _, tc := range calls {
		call := sdk.ToolCall{
			Arguments:    []byte(tc.args),
			Conversation: sdk.Conversation{ID: "scope-1"},
			Actor:        sdk.Actor{ID: "actor-1"},
		}
		res, err := byName[tc.tool].Execute(ctx, call)
		if err != nil {
			t.Fatalf("%s failed: %v", tc.tool, err)
		}
		if !json.Valid([]byte(res.Text)) {
			t.Fatalf("%s returned non-JSON result: %q", tc.tool, res.Text)
		}
	}

	report := p.Report(ctx)
	if report.Details["tools"] != 15 {
		t.Fatalf("report tools = %v, want 15", report.Details["tools"])
	}
	wantCounters := map[string]int64{
		"tool_memory_correct_calls":   1,
		"tool_memory_forget_calls":    1,
		"tool_memory_restore_calls":   1,
		"tool_learning_correct_calls": 1,
	}
	for name, want := range wantCounters {
		if got := report.Counters[name]; got != want {
			t.Fatalf("counter %s = %d, want %d", name, got, want)
		}
	}
}
