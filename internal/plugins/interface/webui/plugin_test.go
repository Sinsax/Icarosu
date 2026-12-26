package webui_test

import (
	"bytes"
	"context"
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"icarosu/internal/logger"
	"icarosu/internal/plugins/interface/webui"
	"icarosu/internal/sdk"
)

type fakeView struct {
	logs []sdk.LogEntry
}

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
	return []sdk.Trace{{TurnID: "t1", Decision: sdk.Decision{Kind: sdk.DecisionReply}}}
}
func (v fakeView) ModuleReports(ctx context.Context) []sdk.ModuleReport {
	return []sdk.ModuleReport{{ID: "core.kernel", Kind: "core", Status: "running", Health: sdk.Healthy()}}
}
func (v fakeView) RecentLogs(filter sdk.LogFilter) []sdk.LogEntry {
	if filter.Module != "" {
		var out []sdk.LogEntry
		for _, e := range v.logs {
			if e.Module == filter.Module {
				out = append(out, e)
			}
		}
		return out
	}
	return v.logs
}

type fakeAdapters struct {
	statuses []sdk.AdapterStatus
	actions  []string
	lastID   string
	patch    map[string]any
}

func (f *fakeAdapters) AdapterStatuses() []sdk.AdapterStatus { return f.statuses }
func (f *fakeAdapters) StartAdapter(ctx context.Context, id string) error {
	f.actions = append(f.actions, "start:"+id)
	return nil
}
func (f *fakeAdapters) StopAdapter(ctx context.Context, id string) error {
	f.actions = append(f.actions, "stop:"+id)
	return nil
}
func (f *fakeAdapters) RestartAdapter(ctx context.Context, id string) error {
	f.actions = append(f.actions, "restart:"+id)
	return nil
}
func (f *fakeAdapters) UpdateAdapterConfig(ctx context.Context, id string, patch map[string]any) (sdk.AdapterStatus, error) {
	f.actions = append(f.actions, "config:"+id)
	f.lastID = id
	f.patch = patch
	return sdk.AdapterStatus{ID: id, State: "running", Enabled: true}, nil
}

type fullView struct {
	fakeView
	adapters *fakeAdapters
}

func (v fullView) AdapterStatuses() []sdk.AdapterStatus { return v.adapters.AdapterStatuses() }
func (v fullView) StartAdapter(ctx context.Context, id string) error {
	return v.adapters.StartAdapter(ctx, id)
}
func (v fullView) StopAdapter(ctx context.Context, id string) error {
	return v.adapters.StopAdapter(ctx, id)
}
func (v fullView) RestartAdapter(ctx context.Context, id string) error {
	return v.adapters.RestartAdapter(ctx, id)
}
func (v fullView) UpdateAdapterConfig(ctx context.Context, id string, patch map[string]any) (sdk.AdapterStatus, error) {
	return v.adapters.UpdateAdapterConfig(ctx, id, patch)
}

func TestWebUIRejectsWritesWithoutToken(t *testing.T) {
	p := webui.New(fakeView{}, nil).(*webui.Plugin)
	srv := httptest.NewServer(p.Handler())
	defer srv.Close()

	req, _ := http.NewRequest(http.MethodPost, srv.URL+"/api/adapters/onebot/start", strings.NewReader(`{}`))
	req.Header.Set("Content-Type", "application/json")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("POST: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("expected 403 without token, got %d", resp.StatusCode)
	}
}

func TestWebUIStartReportsListenError(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	defer ln.Close()

	p := webui.NewWithConfig(fakeView{}, webui.Config{Addr: ln.Addr().String(), Token: "secret"}, nil).(*webui.Plugin)
	if err := p.Start(context.Background()); err == nil {
		t.Fatal("expected listen error")
	}
}

func TestWebUIRequiresTokenOnNonLoopback(t *testing.T) {
	p := webui.NewWithConfig(fakeView{}, webui.Config{Addr: "0.0.0.0:0"}, nil).(*webui.Plugin)
	if err := p.Start(context.Background()); err == nil {
		t.Fatal("expected non-loopback token error")
	}
}

func TestWebUIStartUsesActualAddrAndHealth(t *testing.T) {
	p := webui.NewWithConfig(fakeView{}, webui.Config{Addr: "127.0.0.1:0"}, nil).(*webui.Plugin)
	if h := p.Health(context.Background()); h.Status != sdk.HealthDegraded {
		t.Fatalf("expected degraded before start, got %+v", h)
	}
	if err := p.Start(context.Background()); err != nil {
		t.Fatalf("Start: %v", err)
	}
	defer func() { _ = p.Stop(context.Background()) }()
	addr := p.Addr()
	if !strings.HasPrefix(addr, "127.0.0.1:") || strings.HasSuffix(addr, ":0") {
		t.Fatalf("expected actual listen addr, got %q", addr)
	}
	if h := p.Health(context.Background()); h.Status != sdk.HealthOK {
		t.Fatalf("expected healthy after start, got %+v", h)
	}
	resp, err := http.Get("http://" + addr + "/healthz")
	if err != nil {
		t.Fatalf("GET healthz: %v", err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200, got %d", resp.StatusCode)
	}
	report := p.Report(context.Background())
	if report.Counters["requests_total"] < 1 || report.Details["addr"] != addr {
		t.Fatalf("unexpected report: %+v", report)
	}
}

func TestWebUIEndpoints(t *testing.T) {
	view := fakeView{logs: []sdk.LogEntry{
		{Level: "info", Module: "kernel", Line: "kernel line"},
		{Level: "error", Module: "llm", Line: "llm failed"},
	}}
	p := webui.New(view, nil).(*webui.Plugin)
	srv := httptest.NewServer(p.Handler())
	defer srv.Close()

	resp, err := http.Get(srv.URL + "/api/plugins")
	if err != nil {
		t.Fatalf("GET plugins: %v", err)
	}
	defer resp.Body.Close()
	var plugins []sdk.PluginStatus
	if err := json.NewDecoder(resp.Body).Decode(&plugins); err != nil {
		t.Fatalf("decode plugins: %v", err)
	}
	if len(plugins) != 1 || plugins[0].ID != "persona.default" {
		t.Fatalf("unexpected plugins: %+v", plugins)
	}

	resp2, err := http.Get(srv.URL + "/api/traces?limit=5")
	if err != nil {
		t.Fatalf("GET traces: %v", err)
	}
	defer resp2.Body.Close()
	var traces []sdk.Trace
	if err := json.NewDecoder(resp2.Body).Decode(&traces); err != nil {
		t.Fatalf("decode traces: %v", err)
	}
	if len(traces) != 1 || traces[0].TurnID != "t1" {
		t.Fatalf("unexpected traces: %+v", traces)
	}

	resp3, err := http.Get(srv.URL + "/api/modules")
	if err != nil {
		t.Fatalf("GET modules: %v", err)
	}
	defer resp3.Body.Close()
	var modules []sdk.ModuleReport
	if err := json.NewDecoder(resp3.Body).Decode(&modules); err != nil {
		t.Fatalf("decode modules: %v", err)
	}
	if len(modules) != 1 || modules[0].ID != "core.kernel" {
		t.Fatalf("unexpected modules: %+v", modules)
	}

	resp4, err := http.Get(srv.URL + "/api/logs?module=llm")
	if err != nil {
		t.Fatalf("GET logs: %v", err)
	}
	defer resp4.Body.Close()
	var logs []sdk.LogEntry
	if err := json.NewDecoder(resp4.Body).Decode(&logs); err != nil {
		t.Fatalf("decode logs: %v", err)
	}
	if len(logs) != 1 || logs[0].Module != "llm" {
		t.Fatalf("unexpected logs: %+v", logs)
	}

	resp5, err := http.Get(srv.URL + "/api/status")
	if err != nil {
		t.Fatalf("GET status: %v", err)
	}
	defer resp5.Body.Close()
	var status map[string]any
	if err := json.NewDecoder(resp5.Body).Decode(&status); err != nil {
		t.Fatalf("decode status: %v", err)
	}
	for _, key := range []string{"health", "plugins", "modules", "adapters", "metrics", "traces", "logs"} {
		if _, ok := status[key]; !ok {
			t.Fatalf("status missing %q: %+v", key, status)
		}
	}
}

func TestWebUIAdapterControl(t *testing.T) {
	adapters := &fakeAdapters{statuses: []sdk.AdapterStatus{{ID: "onebot", State: "stopped"}}}
	p := webui.NewWithConfig(fullView{adapters: adapters}, webui.Config{Addr: "127.0.0.1:0", Token: "secret"}, nil).(*webui.Plugin)
	srv := httptest.NewServer(p.Handler())
	defer srv.Close()

	do := func(method, path, body string) *http.Response {
		t.Helper()
		req, _ := http.NewRequest(method, srv.URL+path, strings.NewReader(body))
		req.Header.Set("Authorization", "Bearer secret")
		req.Header.Set("Content-Type", "application/json")
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatalf("%s %s: %v", method, path, err)
		}
		return resp
	}

	resp := do(http.MethodGet, "/api/adapters", "")
	var statuses []sdk.AdapterStatus
	if err := json.NewDecoder(resp.Body).Decode(&statuses); err != nil {
		t.Fatalf("decode adapters: %v", err)
	}
	resp.Body.Close()
	if len(statuses) != 1 || statuses[0].ID != "onebot" {
		t.Fatalf("unexpected adapters: %+v", statuses)
	}

	for _, action := range []string{"start", "stop", "restart"} {
		resp := do(http.MethodPost, "/api/adapters/onebot/"+action, "{}")
		resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("POST %s: status %d", action, resp.StatusCode)
		}
	}

	resp = do(http.MethodPut, "/api/adapters/onebot/config", `{"ws_url":"ws://127.0.0.1:7000","enabled":true}`)
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("PUT config: status %d", resp.StatusCode)
	}
	var updated sdk.AdapterStatus
	if err := json.NewDecoder(resp.Body).Decode(&updated); err != nil {
		t.Fatalf("decode updated: %v", err)
	}
	if updated.ID != "onebot" || updated.State != "running" {
		t.Fatalf("unexpected updated status: %+v", updated)
	}
	if adapters.lastID != "onebot" || adapters.patch["ws_url"] != "ws://127.0.0.1:7000" || adapters.patch["enabled"] != true {
		t.Fatalf("unexpected patch: %+v", adapters.patch)
	}
	want := []string{"start:onebot", "stop:onebot", "restart:onebot", "config:onebot"}
	if len(adapters.actions) != len(want) {
		t.Fatalf("unexpected actions: %v", adapters.actions)
	}
	for i := range want {
		if adapters.actions[i] != want[i] {
			t.Fatalf("unexpected actions: %v", adapters.actions)
		}
	}
	if adapters := p.Report(context.Background()); adapters.Counters["adapter_controls_total"] < 4 {
		t.Fatalf("expected adapter control counter, got %+v", adapters.Counters)
	}
}

func TestWebUIAdapterControlRequiresTokenWhenConfigured(t *testing.T) {
	adapters := &fakeAdapters{statuses: []sdk.AdapterStatus{{ID: "onebot", State: "stopped"}}}
	p := webui.NewWithConfig(fullView{adapters: adapters}, webui.Config{Addr: "127.0.0.1:0", Token: "secret"}, nil).(*webui.Plugin)
	srv := httptest.NewServer(p.Handler())
	defer srv.Close()

	req, _ := http.NewRequest(http.MethodPost, srv.URL+"/api/adapters/onebot/start", strings.NewReader("{}"))
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("POST: %v", err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("expected 401 without token, got %d", resp.StatusCode)
	}

	resp2, err := http.Get(srv.URL + "/api/adapters")
	if err != nil {
		t.Fatalf("GET adapters: %v", err)
	}
	resp2.Body.Close()
	if resp2.StatusCode != http.StatusUnauthorized {
		t.Fatalf("expected 401 for GET adapters without token, got %d", resp2.StatusCode)
	}
}

func TestWebUIRequestCountersAndLogs(t *testing.T) {
	var out bytes.Buffer
	log, _ := logger.NewRuntime("debug", &out, 100)
	p := webui.NewWithConfig(fakeView{}, webui.Config{Addr: "127.0.0.1:0"}, log).(*webui.Plugin)
	srv := httptest.NewServer(p.Handler())
	defer srv.Close()

	resp, err := http.Get(srv.URL + "/api/plugins")
	if err != nil {
		t.Fatalf("GET plugins: %v", err)
	}
	resp.Body.Close()
	report := p.Report(context.Background())
	if report.Counters["requests_total"] != 1 {
		t.Fatalf("expected 1 request, got %+v", report.Counters)
	}
	if !strings.Contains(out.String(), "http request") || !strings.Contains(out.String(), "path=/api/plugins") {
		t.Fatalf("expected request log, got %q", out.String())
	}
}

func TestWebUIRemovedWriteEndpoints(t *testing.T) {
	p := webui.NewWithConfig(fakeView{}, webui.Config{Addr: "127.0.0.1:8081", Token: "secret"}, nil).(*webui.Plugin)
	srv := httptest.NewServer(p.Handler())
	defer srv.Close()

	for _, path := range []string{"/api/plugins/toggle", "/api/plugins/config"} {
		req, _ := http.NewRequest(http.MethodPost, srv.URL+path, strings.NewReader(`{}`))
		req.Header.Set("Authorization", "Bearer secret")
		req.Header.Set("Content-Type", "application/json")
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatalf("POST %s: %v", path, err)
		}
		resp.Body.Close()
		if resp.StatusCode != http.StatusNotFound && resp.StatusCode != http.StatusMethodNotAllowed {
			t.Fatalf("%s should be removed, got %d", path, resp.StatusCode)
		}
	}
}
