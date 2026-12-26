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

func TestAdminTools(t *testing.T) {
	p := admin.New(fakeView{}, nil).(*admin.Plugin)
	tools := p.Tools()
	if len(tools) != 7 {
		t.Fatalf("expected 7 tools, got %d", len(tools))
	}
	for _, tool := range tools {
		if !tool.AdminOnly {
			t.Fatalf("admin tool %q must be AdminOnly", tool.Name)
		}
	}
	res, err := tools[1].Execute(context.Background(), sdk.ToolCall{})
	if err != nil {
		t.Fatalf("Execute: %v", err)
	}
	if !strings.Contains(res.Text, "persona.default") {
		t.Fatalf("unexpected result: %q", res.Text)
	}
	res, err = tools[2].Execute(context.Background(), sdk.ToolCall{Arguments: []byte("{\"target\":\"tool:time_now\"}")})
	if err != nil || !strings.Contains(res.Text, "tool manual") {
		t.Fatalf("read_manual: %v %q", err, res.Text)
	}
	// 不支持可选视图时返回错误。
	if _, err := tools[3].Execute(context.Background(), sdk.ToolCall{}); err == nil {
		t.Fatal("expected module view error")
	}
}

func TestAdminObservabilityTools(t *testing.T) {
	p := admin.New(fullView{}, nil).(*admin.Plugin)
	byName := map[string]sdk.Tool{}
	for _, tool := range p.Tools() {
		byName[tool.Name] = tool
	}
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
	if report := p.Report(ctx); report.Counters["tool_modules_calls"] != 1 || report.Details["tools"] != 7 {
		t.Fatalf("unexpected report: %+v", report)
	}
}
