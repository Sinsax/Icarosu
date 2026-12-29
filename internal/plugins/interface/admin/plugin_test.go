package admin_test

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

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
	emotionCalls  int
	workingCalls  int
	learningCalls int
	recallCalls   int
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
	if len(tools) != 11 {
		t.Fatalf("expected 11 tools, got %d", len(tools))
	}
	for _, tool := range tools {
		if !tool.AdminOnly {
			t.Fatalf("admin tool %q must be AdminOnly", tool.Name)
		}
	}
	byName := toolsByName(t, p)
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
	if report := p.Report(ctx); report.Counters["tool_modules_calls"] != 1 || report.Details["tools"] != 11 {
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

	res, err = byName["admin_memory_recall"].Execute(ctx, sdk.ToolCall{Arguments: []byte(`{"scope":" qq:group:1 ","query":" deploy ","kind":" skill ","limit":999}`)})
	if err != nil || !strings.Contains(res.Text, "deploy checklist") || v.lastScope != "qq:group:1" || v.lastQuery != "deploy" || v.lastKind != "skill" || v.lastLimit != 100 {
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
	if report.Details["tools"] != 11 || report.Counters["tool_emotion_calls"] != 3 || report.Counters["tool_working_set_calls"] != 3 || report.Counters["tool_learning_calls"] != 1 || report.Counters["tool_memory_recall_calls"] != 3 {
		t.Fatalf("unexpected cognitive report: %+v", report)
	}
}
