package webui_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"math"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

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
	statuses  []sdk.AdapterStatus
	actions   []string
	lastID    string
	patch     map[string]any
	actionErr error
	configErr error
}

func (f *fakeAdapters) AdapterStatuses() []sdk.AdapterStatus { return f.statuses }
func (f *fakeAdapters) StartAdapter(ctx context.Context, id string) error {
	f.actions = append(f.actions, "start:"+id)
	return f.actionErr
}
func (f *fakeAdapters) StopAdapter(ctx context.Context, id string) error {
	f.actions = append(f.actions, "stop:"+id)
	return f.actionErr
}
func (f *fakeAdapters) RestartAdapter(ctx context.Context, id string) error {
	f.actions = append(f.actions, "restart:"+id)
	return f.actionErr
}
func (f *fakeAdapters) UpdateAdapterConfig(ctx context.Context, id string, patch map[string]any) (sdk.AdapterStatus, error) {
	f.actions = append(f.actions, "config:"+id)
	f.lastID = id
	f.patch = patch
	if f.configErr != nil {
		return sdk.AdapterStatus{}, f.configErr
	}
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

type fakeCognitiveView struct {
	fakeView
	emotion       sdk.EmotionState
	working       sdk.WorkingSet
	learning      []sdk.LearningItem
	emotionErr    error
	workingErr    error
	learningErr   error
	lastConv      sdk.ConversationID
	lastScope     string
	lastStatus    string
	lastLimit     int
	emotionCalls  int
	workingCalls  int
	learningCalls int
}

func (v *fakeCognitiveView) Emotion(ctx context.Context, convID sdk.ConversationID) (sdk.EmotionState, error) {
	v.emotionCalls++
	v.lastConv = convID
	return v.emotion, v.emotionErr
}
func (v *fakeCognitiveView) WorkingSet(ctx context.Context, convID sdk.ConversationID) (sdk.WorkingSet, error) {
	v.workingCalls++
	v.lastConv = convID
	return v.working, v.workingErr
}
func (v *fakeCognitiveView) Learning(ctx context.Context, scope, status string, limit int) ([]sdk.LearningItem, error) {
	v.learningCalls++
	v.lastScope, v.lastStatus, v.lastLimit = scope, status, limit
	return v.learning, v.learningErr
}

type fakeCognitiveAuditView struct {
	*fakeCognitiveView
	audits     []sdk.CognitiveAudit
	auditErr   error
	auditCalls int
	lastFilter sdk.CognitiveAuditFilter
}

func (v *fakeCognitiveAuditView) ListCognitiveAudits(ctx context.Context, filter sdk.CognitiveAuditFilter) ([]sdk.CognitiveAudit, error) {
	v.auditCalls++
	v.lastFilter = filter
	return v.audits, v.auditErr
}

type fakeDiagnosticView struct {
	fakeView
	snapshot        sdk.DiagnosticSnapshot
	diagnosticErr   error
	diagnosticCalls int
	lastRequest     sdk.DiagnosticRequest
}

func (v *fakeDiagnosticView) DiagnosticSnapshot(ctx context.Context, req sdk.DiagnosticRequest) (sdk.DiagnosticSnapshot, error) {
	v.diagnosticCalls++
	v.lastRequest = req
	return v.snapshot, v.diagnosticErr
}

type encodeFailView struct{ fakeView }

func (encodeFailView) RecentLogs(filter sdk.LogFilter) []sdk.LogEntry {
	return []sdk.LogEntry{{Level: "info", Module: "test", Message: "bad field", Fields: map[string]any{"bad": math.NaN()}}}
}

func doRequest(t *testing.T, method, target, token, origin, body string) (*http.Response, []byte) {
	t.Helper()
	req, err := http.NewRequest(method, target, strings.NewReader(body))
	if err != nil {
		t.Fatalf("new request %s %s: %v", method, target, err)
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	if origin != "" {
		req.Header.Set("Origin", origin)
	}
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("%s %s: %v", method, target, err)
	}
	data, err := io.ReadAll(resp.Body)
	resp.Body.Close()
	if err != nil {
		t.Fatalf("read %s %s: %v", method, target, err)
	}
	return resp, data
}

func TestWebUICognitiveEndpoints(t *testing.T) {
	v := &fakeCognitiveView{
		emotion:  sdk.EmotionState{Valence: 0.2, Arousal: 0.3, Dominance: 0.4, Intensity: 0.5, Label: "calm"},
		working:  sdk.WorkingSet{ConversationID: "conv-1", Summary: "rolling summary"},
		learning: []sdk.LearningItem{{ID: "learn-1", Scope: "qq:group:1", Status: "active"}},
	}
	p := webui.NewWithConfig(v, webui.Config{Addr: "127.0.0.1:0", Token: "secret"}, nil).(*webui.Plugin)
	srv := httptest.NewServer(p.Handler())
	defer srv.Close()

	resp, body := doRequest(t, http.MethodGet, srv.URL+"/api/emotion?conversation_id=%20conv-1%20", "secret", "", "")
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET emotion: status %d body %s", resp.StatusCode, body)
	}
	var emotion sdk.EmotionState
	if err := json.Unmarshal(body, &emotion); err != nil || emotion.Label != "calm" || v.lastConv != "conv-1" {
		t.Fatalf("unexpected emotion: %+v err=%v conv=%q", emotion, err, v.lastConv)
	}

	resp, body = doRequest(t, http.MethodGet, srv.URL+"/api/memory/working?conversation_id=conv-1", "secret", "", "")
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET working set: status %d body %s", resp.StatusCode, body)
	}
	var working sdk.WorkingSet
	if err := json.Unmarshal(body, &working); err != nil || working.Summary != "rolling summary" || v.lastConv != "conv-1" {
		t.Fatalf("unexpected working set: %+v err=%v conv=%q", working, err, v.lastConv)
	}

	resp, body = doRequest(t, http.MethodGet, srv.URL+"/api/learning?scope=%20qq%3Agroup%3A1%20&status=%20active%20&limit=999", "secret", "", "")
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET learning: status %d body %s", resp.StatusCode, body)
	}
	var learning []sdk.LearningItem
	if err := json.Unmarshal(body, &learning); err != nil || len(learning) != 1 || v.lastScope != "qq:group:1" || v.lastStatus != "active" || v.lastLimit != 200 {
		t.Fatalf("unexpected learning result=%+v err=%v scope=%q status=%q limit=%d", learning, err, v.lastScope, v.lastStatus, v.lastLimit)
	}

	resp, body = doRequest(t, http.MethodGet, srv.URL+"/api/learning", "secret", "", "")
	if resp.StatusCode != http.StatusOK || v.lastLimit != 50 || v.lastScope != "" || v.lastStatus != "" {
		t.Fatalf("learning defaults: status=%d body=%s limit=%d scope=%q status=%q", resp.StatusCode, body, v.lastLimit, v.lastScope, v.lastStatus)
	}
	v.learning = nil
	resp, body = doRequest(t, http.MethodGet, srv.URL+"/api/learning", "secret", "", "")
	if resp.StatusCode != http.StatusOK || strings.TrimSpace(string(body)) != "[]" {
		t.Fatalf("nil learning items must encode as []: status=%d body=%q", resp.StatusCode, body)
	}
	for _, status := range []string{"superseded", "deleted"} {
		resp, body = doRequest(t, http.MethodGet, srv.URL+"/api/learning?status="+status, "secret", "", "")
		if resp.StatusCode != http.StatusOK || v.lastStatus != status {
			t.Fatalf("GET learning status=%s: status=%d body=%s last=%q", status, resp.StatusCode, body, v.lastStatus)
		}
	}

	for _, path := range []string{
		"/api/emotion",
		"/api/memory/working",
		"/api/learning?status=bogus",
		"/api/learning?limit=0",
		"/api/learning?limit=abc",
	} {
		resp, body = doRequest(t, http.MethodGet, srv.URL+path, "secret", "", "")
		if resp.StatusCode != http.StatusBadRequest {
			t.Fatalf("GET %s: expected 400, got %d body %s", path, resp.StatusCode, body)
		}
	}
}

func TestWebUICognitiveEndpointsRejectUnsupportedMethods(t *testing.T) {
	v := &fakeCognitiveView{}
	p := webui.NewWithConfig(v, webui.Config{Addr: "127.0.0.1:0", Token: "secret"}, nil).(*webui.Plugin)
	srv := httptest.NewServer(p.Handler())
	defer srv.Close()

	for _, path := range []string{"/api/emotion?conversation_id=c", "/api/memory/working?conversation_id=c", "/api/learning", "/api/cognition/audits", "/api/cognition/diagnostics"} {
		resp, body := doRequest(t, http.MethodPost, srv.URL+path, "secret", srv.URL, `{}`)
		if resp.StatusCode != http.StatusMethodNotAllowed || resp.Header.Get("Allow") != "GET, HEAD" {
			t.Fatalf("POST %s: status=%d allow=%q body=%s", path, resp.StatusCode, resp.Header.Get("Allow"), body)
		}
		if !strings.Contains(string(body), "method not allowed") {
			t.Fatalf("POST %s: unexpected body %s", path, body)
		}
	}
}

func TestWebUICognitiveEndpointsUnavailable(t *testing.T) {
	p := webui.NewWithConfig(fakeView{}, webui.Config{Addr: "127.0.0.1:0", Token: "secret"}, nil).(*webui.Plugin)
	srv := httptest.NewServer(p.Handler())
	defer srv.Close()

	for _, path := range []string{"/api/emotion?conversation_id=c", "/api/memory/working?conversation_id=c", "/api/learning"} {
		resp, body := doRequest(t, http.MethodGet, srv.URL+path, "secret", "", "")
		if resp.StatusCode != http.StatusNotImplemented || !strings.Contains(string(body), "cognitive view is not available") {
			t.Fatalf("GET %s: status=%d body=%s", path, resp.StatusCode, body)
		}
	}
	resp, body := doRequest(t, http.MethodGet, srv.URL+"/api/cognition/audits", "secret", "", "")
	if resp.StatusCode != http.StatusNotImplemented || !strings.Contains(string(body), "cognitive audit view is not available") {
		t.Fatalf("GET cognitive audits without view: status=%d body=%s", resp.StatusCode, body)
	}
}

func TestWebUICognitiveAuditsEndpoint(t *testing.T) {
	v := &fakeCognitiveAuditView{
		fakeCognitiveView: &fakeCognitiveView{},
		audits: []sdk.CognitiveAudit{{
			ID:         7,
			Domain:     "learning",
			Action:     "learning.correct",
			Scope:      "scope-1",
			TargetID:   "target-1",
			ActorRef:   "abcdef123456",
			Reason:     "<script>alert(1)</script>",
			CrossScope: true,
			CreatedAt:  time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC),
		}},
	}
	p := webui.NewWithConfig(v, webui.Config{Addr: "127.0.0.1:0", Token: "secret"}, nil).(*webui.Plugin)
	srv := httptest.NewServer(p.Handler())
	defer srv.Close()

	resp, body := doRequest(t, http.MethodGet,
		srv.URL+"/api/cognition/audits?domain=%20Learning%20&scope=%20scope-1%20&target_id=%20target-1%20&cross_scope=true&limit=999",
		"secret", "", "")
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET cognitive audits: status=%d body=%s", resp.StatusCode, body)
	}
	var audits []sdk.CognitiveAudit
	if err := json.Unmarshal(body, &audits); err != nil || len(audits) != 1 || audits[0].ID != 7 || audits[0].Scope != "scope-1" {
		t.Fatalf("unexpected audits: %+v err=%v body=%s", audits, err, body)
	}
	if v.lastFilter.Domain != "learning" || v.lastFilter.Scope != "scope-1" || v.lastFilter.TargetID != "target-1" || v.lastFilter.Limit != 200 {
		t.Fatalf("unexpected audit filter: %+v", v.lastFilter)
	}
	if v.lastFilter.CrossScope == nil || !*v.lastFilter.CrossScope {
		t.Fatalf("expected cross_scope=true filter, got %+v", v.lastFilter.CrossScope)
	}
	if strings.Contains(string(body), "<script>") {
		t.Fatalf("audit JSON must escape HTML-sensitive values: %s", body)
	}
	for header, want := range map[string]string{
		"X-Content-Type-Options": "nosniff",
		"Referrer-Policy":        "no-referrer",
		"X-Frame-Options":        "DENY",
		"Cache-Control":          "no-store",
		"Content-Type":           "application/json; charset=utf-8",
	} {
		if got := resp.Header.Get(header); got != want {
			t.Fatalf("%s = %q, want %q", header, got, want)
		}
	}

	v.audits = nil
	resp, body = doRequest(t, http.MethodGet, srv.URL+"/api/cognition/audits", "secret", "", "")
	if resp.StatusCode != http.StatusOK || strings.TrimSpace(string(body)) != "[]" {
		t.Fatalf("nil audits must encode as []: status=%d body=%q", resp.StatusCode, body)
	}
	if v.lastFilter.Limit != 50 || v.lastFilter.Domain != "" || v.lastFilter.Scope != "" || v.lastFilter.TargetID != "" || v.lastFilter.CrossScope != nil {
		t.Fatalf("unexpected audit defaults: %+v", v.lastFilter)
	}

	resp, body = doRequest(t, http.MethodGet, srv.URL+"/api/cognition/audits?cross_scope=false", "secret", "", "")
	if resp.StatusCode != http.StatusOK || v.lastFilter.CrossScope == nil || *v.lastFilter.CrossScope {
		t.Fatalf("expected cross_scope=false filter: status=%d body=%s filter=%+v", resp.StatusCode, body, v.lastFilter)
	}

	getResp, getBody := doRequest(t, http.MethodGet, srv.URL+"/api/cognition/audits?domain=memory&limit=5", "secret", "", "")
	headResp, headBody := doRequest(t, http.MethodHead, srv.URL+"/api/cognition/audits?domain=memory&limit=5", "secret", "", "")
	if getResp.StatusCode != http.StatusOK || headResp.StatusCode != getResp.StatusCode {
		t.Fatalf("GET/HEAD status mismatch: GET=%d HEAD=%d", getResp.StatusCode, headResp.StatusCode)
	}
	if len(headBody) != 0 {
		t.Fatalf("HEAD must not return a body: %q", headBody)
	}
	for _, header := range []string{"Content-Type", "Cache-Control", "X-Content-Type-Options", "Referrer-Policy", "X-Frame-Options"} {
		if getResp.Header.Get(header) != headResp.Header.Get(header) {
			t.Fatalf("GET/HEAD %s mismatch: GET=%q HEAD=%q", header, getResp.Header.Get(header), headResp.Header.Get(header))
		}
	}
	if strings.TrimSpace(string(getBody)) != "[]" {
		t.Fatalf("unexpected GET audit body: %q", getBody)
	}

	for _, tc := range []struct {
		path string
		want string
	}{
		{"/api/cognition/audits?domain=super-secret-domain", "invalid cognitive audit domain"},
		{"/api/cognition/audits?scope=" + strings.Repeat("a", 257), "invalid cognitive audit scope"},
		{"/api/cognition/audits?scope=bad%00scope", "invalid cognitive audit scope"},
		{"/api/cognition/audits?scope=%0A", "invalid cognitive audit scope"},
		{"/api/cognition/audits?target_id=" + strings.Repeat("a", 257), "invalid cognitive audit target_id"},
		{"/api/cognition/audits?target_id=bad%00id", "invalid cognitive audit target_id"},
		{"/api/cognition/audits?target_id=id%0D", "invalid cognitive audit target_id"},
		{"/api/cognition/audits?limit=0", "limit must be a positive integer"},
		{"/api/cognition/audits?limit=-1", "limit must be a positive integer"},
		{"/api/cognition/audits?limit=abc", "limit must be a positive integer"},
		{"/api/cognition/audits?cross_scope=maybe", "cross_scope must be a boolean"},
		{"/api/cognition/audits?cross_scope=yes", "cross_scope must be a boolean"},
	} {
		resp, body = doRequest(t, http.MethodGet, srv.URL+tc.path, "secret", "", "")
		var got map[string]string
		if err := json.Unmarshal(body, &got); err != nil || resp.StatusCode != http.StatusBadRequest || got["error"] != tc.want {
			t.Fatalf("GET %s: status=%d body=%s err=%v", tc.path, resp.StatusCode, body, err)
		}
		if strings.Contains(string(body), "super-secret-domain") || strings.Contains(string(body), strings.Repeat("a", 32)) {
			t.Fatalf("invalid query input leaked in error for %s: %s", tc.path, body)
		}
	}

	resp, _ = doRequest(t, http.MethodGet, srv.URL+"/api/cognition/audits", "", "", "")
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("missing token must be 401: %d", resp.StatusCode)
	}
	resp, _ = doRequest(t, http.MethodGet, srv.URL+"/api/cognition/audits", "wrong", "", "")
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("wrong token must be 401: %d", resp.StatusCode)
	}
	getBadResp, _ := doRequest(t, http.MethodGet, srv.URL+"/api/cognition/audits?limit=0", "secret", "", "")
	headBadResp, headBadBody := doRequest(t, http.MethodHead, srv.URL+"/api/cognition/audits?limit=0", "secret", "", "")
	if getBadResp.StatusCode != http.StatusBadRequest || headBadResp.StatusCode != getBadResp.StatusCode || len(headBadBody) != 0 {
		t.Fatalf("GET/HEAD invalid query mismatch: GET=%d HEAD=%d body=%q", getBadResp.StatusCode, headBadResp.StatusCode, headBadBody)
	}
	for _, method := range []string{http.MethodPost, http.MethodPut, http.MethodPatch, http.MethodDelete} {
		resp, _ = doRequest(t, method, srv.URL+"/api/cognition/audits", "secret", srv.URL, `{}`)
		if resp.StatusCode != http.StatusMethodNotAllowed || resp.Header.Get("Allow") != "GET, HEAD" {
			t.Fatalf("%s cognitive audits must be 405 with Allow: status=%d allow=%q", method, resp.StatusCode, resp.Header.Get("Allow"))
		}
	}
}

func TestWebUICognitiveAuditInternalErrorDoesNotLeak(t *testing.T) {
	secret := "internal-secret-audit-db-path-/private/core.db"
	v := &fakeCognitiveAuditView{
		fakeCognitiveView: &fakeCognitiveView{},
		auditErr:          errors.New(secret),
	}
	p := webui.NewWithConfig(v, webui.Config{Addr: "127.0.0.1:0", Token: "secret"}, nil).(*webui.Plugin)
	srv := httptest.NewServer(p.Handler())
	defer srv.Close()

	resp, body := doRequest(t, http.MethodGet, srv.URL+"/api/cognition/audits?domain=memory", "secret", "", "")
	var got map[string]string
	if err := json.Unmarshal(body, &got); err != nil || resp.StatusCode != http.StatusInternalServerError ||
		got["error"] != "cognitive audits are unavailable" || strings.Contains(string(body), secret) {
		t.Fatalf("audit error leaked or malformed: status=%d body=%s err=%v", resp.StatusCode, body, err)
	}
}

func TestWebUICognitiveDiagnosticsEndpoint(t *testing.T) {
	generatedAt := time.Date(2026, 2, 3, 4, 5, 6, 0, time.UTC)
	v := &fakeDiagnosticView{
		fakeView: fakeView{},
		snapshot: sdk.DiagnosticSnapshot{
			GeneratedAt:  generatedAt,
			ScopeRef:     "scope_abc123",
			HealthStatus: "degraded",
			Metrics:      map[string]int64{"summary_failures_total": 2, "memory_recall_zero_total": 1},
			Summary:      &sdk.SummaryHealth{SchemaVersion: 1, SummaryUpTo: 42, LastFailureCode: "timeout"},
			LatestTrace: &sdk.DiagnosticTrace{
				TurnRef:         "turn_abc123",
				ConversationRef: "conv_abc123",
				ActorRef:        "actor_abc123",
				Decision:        sdk.DecisionReply,
				Attention:       &sdk.TraceAttention{Mode: "shadow", FinalDecision: sdk.DecisionReply, WouldDecision: sdk.DecisionReply},
				MemoryRecall: &sdk.TraceMemoryRecall{
					QueryHash:  "qhash",
					Candidates: []sdk.TraceMemoryCandidate{{ID: "mem-1", Selected: true, FilterReason: "<script>alert(1)</script>"}},
				},
			},
			Audits: []sdk.CognitiveAudit{{
				ID:       9,
				Domain:   "memory",
				Action:   "memory.correct",
				Reason:   "<script>alert(1)</script>",
				ActorRef: "actor_abc123",
			}},
			Omitted:   []string{"chat_body"},
			Missing:   []string{"latest_trace"},
			Truncated: true,
		},
	}
	p := webui.NewWithConfig(v, webui.Config{Addr: "127.0.0.1:0", Token: "secret"}, nil).(*webui.Plugin)
	srv := httptest.NewServer(p.Handler())
	defer srv.Close()

	resp, body := doRequest(t, http.MethodGet, srv.URL+"/api/cognition/diagnostics", "secret", "", "")
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET diagnostics: status=%d body=%s", resp.StatusCode, body)
	}
	var got sdk.DiagnosticSnapshot
	if err := json.Unmarshal(body, &got); err != nil {
		t.Fatalf("decode diagnostic snapshot: %v body=%s", err, body)
	}
	if !got.GeneratedAt.Equal(generatedAt) || got.HealthStatus != "degraded" || len(got.Audits) != 1 ||
		got.LatestTrace == nil || got.LatestTrace.Attention == nil || got.LatestTrace.MemoryRecall == nil {
		t.Fatalf("unexpected diagnostic snapshot: %+v", got)
	}
	if v.lastRequest.ConversationID != "" || v.lastRequest.AuditLimit != 20 {
		t.Fatalf("default diagnostic request = %+v, want empty conversation and limit 20", v.lastRequest)
	}
	if strings.Contains(string(body), "<script>") {
		t.Fatalf("diagnostic JSON must escape HTML-sensitive values: %s", body)
	}
	for header, want := range map[string]string{
		"X-Content-Type-Options": "nosniff",
		"Referrer-Policy":        "no-referrer",
		"X-Frame-Options":        "DENY",
		"Cache-Control":          "no-store",
		"Content-Type":           "application/json; charset=utf-8",
	} {
		if h := resp.Header.Get(header); h != want {
			t.Fatalf("%s = %q, want %q", header, h, want)
		}
	}

	resp, body = doRequest(t, http.MethodGet,
		srv.URL+"/api/cognition/diagnostics?conversation_id=%20conv-diag%20&audit_limit=25", "secret", "", "")
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET filtered diagnostics: status=%d body=%s", resp.StatusCode, body)
	}
	if v.lastRequest.ConversationID != "conv-diag" || v.lastRequest.AuditLimit != 25 {
		t.Fatalf("filtered diagnostic request = %+v", v.lastRequest)
	}

	resp, body = doRequest(t, http.MethodGet, srv.URL+"/api/cognition/diagnostics?audit_limit=999", "secret", "", "")
	if resp.StatusCode != http.StatusOK || v.lastRequest.AuditLimit != 999 {
		t.Fatalf("audit_limit must be passed through for view-side truncation marker: status=%d request=%+v body=%s", resp.StatusCode, v.lastRequest, body)
	}

	getResp, getBody := doRequest(t, http.MethodGet, srv.URL+"/api/cognition/diagnostics?audit_limit=5", "secret", "", "")
	headResp, headBody := doRequest(t, http.MethodHead, srv.URL+"/api/cognition/diagnostics?audit_limit=5", "secret", "", "")
	if getResp.StatusCode != headResp.StatusCode || getResp.StatusCode != http.StatusOK {
		t.Fatalf("GET/HEAD status mismatch: GET=%d HEAD=%d", getResp.StatusCode, headResp.StatusCode)
	}
	if len(headBody) != 0 {
		t.Fatalf("HEAD must not return a body: %q", headBody)
	}
	for _, header := range []string{"Content-Type", "Cache-Control", "X-Content-Type-Options", "Referrer-Policy", "X-Frame-Options"} {
		if getResp.Header.Get(header) != headResp.Header.Get(header) {
			t.Fatalf("GET/HEAD %s mismatch: GET=%q HEAD=%q", header, getResp.Header.Get(header), headResp.Header.Get(header))
		}
	}
	if !strings.Contains(string(getBody), "scope_abc123") {
		t.Fatalf("unexpected GET diagnostics body: %s", getBody)
	}

	invalidSecret := "super-secret-diagnostic-query"
	for _, tc := range []struct {
		path string
		want string
		leak string
	}{
		{"/api/cognition/diagnostics?conversation_id=" + strings.Repeat("a", 257), "invalid conversation_id", strings.Repeat("a", 32)},
		{"/api/cognition/diagnostics?conversation_id=" + strings.Repeat(invalidSecret, 12), "invalid conversation_id", invalidSecret},
		{"/api/cognition/diagnostics?conversation_id=bad%00id", "invalid conversation_id", "bad"},
		{"/api/cognition/diagnostics?conversation_id=bad%0Aid", "invalid conversation_id", "bad"},
		{"/api/cognition/diagnostics?conversation_id=bad%09id", "invalid conversation_id", "bad"},
		{"/api/cognition/diagnostics?audit_limit=0", "audit_limit must be a positive integer", "0"},
		{"/api/cognition/diagnostics?audit_limit=-1", "audit_limit must be a positive integer", "-1"},
		{"/api/cognition/diagnostics?audit_limit=abc", "audit_limit must be a positive integer", "abc"},
		{"/api/cognition/diagnostics?audit_limit=1.5", "audit_limit must be a positive integer", "1.5"},
	} {
		resp, body = doRequest(t, http.MethodGet, srv.URL+tc.path, "secret", "", "")
		var gotErr map[string]string
		if err := json.Unmarshal(body, &gotErr); err != nil || resp.StatusCode != http.StatusBadRequest || gotErr["error"] != tc.want {
			t.Fatalf("GET %s: status=%d body=%s err=%v", tc.path, resp.StatusCode, body, err)
		}
		if strings.Contains(string(body), tc.leak) {
			t.Fatalf("invalid query input %q leaked in error for %s: %s", tc.leak, tc.path, body)
		}
	}

	getBadResp, _ := doRequest(t, http.MethodGet, srv.URL+"/api/cognition/diagnostics?audit_limit=0", "secret", "", "")
	headBadResp, headBadBody := doRequest(t, http.MethodHead, srv.URL+"/api/cognition/diagnostics?audit_limit=0", "secret", "", "")
	if getBadResp.StatusCode != http.StatusBadRequest || headBadResp.StatusCode != getBadResp.StatusCode || len(headBadBody) != 0 {
		t.Fatalf("GET/HEAD invalid query mismatch: GET=%d HEAD=%d body=%q", getBadResp.StatusCode, headBadResp.StatusCode, headBadBody)
	}

	resp, _ = doRequest(t, http.MethodGet, srv.URL+"/api/cognition/diagnostics", "", "", "")
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("missing token must be 401: %d", resp.StatusCode)
	}
	resp, _ = doRequest(t, http.MethodGet, srv.URL+"/api/cognition/diagnostics", "wrong", "", "")
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("wrong token must be 401: %d", resp.StatusCode)
	}

	callsBefore := v.diagnosticCalls
	for _, method := range []string{http.MethodPost, http.MethodPut, http.MethodPatch, http.MethodDelete} {
		resp, body = doRequest(t, method, srv.URL+"/api/cognition/diagnostics", "secret", srv.URL, `{}`)
		if resp.StatusCode != http.StatusMethodNotAllowed || resp.Header.Get("Allow") != "GET, HEAD" ||
			!strings.Contains(string(body), "method not allowed") {
			t.Fatalf("%s diagnostics must be 405 with Allow: status=%d allow=%q body=%s", method, resp.StatusCode, resp.Header.Get("Allow"), body)
		}
	}
	if v.diagnosticCalls != callsBefore {
		t.Fatalf("rejected write methods must not call DiagnosticView: calls=%d want=%d", v.diagnosticCalls, callsBefore)
	}
	resp, _ = doRequest(t, http.MethodPost, srv.URL+"/api/cognition/diagnostics", "secret", "http://evil.example", `{}`)
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("cross-origin write must be rejected by same-origin boundary: %d", resp.StatusCode)
	}

	open := webui.NewWithConfig(&fakeDiagnosticView{fakeView: fakeView{}}, webui.Config{Addr: "127.0.0.1:0"}, nil).(*webui.Plugin)
	openSrv := httptest.NewServer(open.Handler())
	defer openSrv.Close()
	resp, _ = doRequest(t, http.MethodGet, openSrv.URL+"/api/cognition/diagnostics", "", "", "")
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("tokenless loopback GET diagnostics must stay available: %d", resp.StatusCode)
	}
	resp, _ = doRequest(t, http.MethodPost, openSrv.URL+"/api/cognition/diagnostics", "", openSrv.URL, `{}`)
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("tokenless loopback POST diagnostics must be 403: %d", resp.StatusCode)
	}
}

func TestWebUICognitiveDiagnosticsUnavailableAndInternalError(t *testing.T) {
	p := webui.NewWithConfig(fakeView{}, webui.Config{Addr: "127.0.0.1:0", Token: "secret"}, nil).(*webui.Plugin)
	srv := httptest.NewServer(p.Handler())
	defer srv.Close()
	resp, body := doRequest(t, http.MethodGet, srv.URL+"/api/cognition/diagnostics", "secret", "", "")
	if resp.StatusCode != http.StatusNotImplemented ||
		!strings.Contains(string(body), "diagnostic view is not available") {
		t.Fatalf("GET diagnostics without view: status=%d body=%s", resp.StatusCode, body)
	}

	secret := "internal-secret-diagnostic-db-path-/private/core.db"
	v := &fakeDiagnosticView{fakeView: fakeView{}, diagnosticErr: errors.New(secret)}
	ep := webui.NewWithConfig(v, webui.Config{Addr: "127.0.0.1:0", Token: "secret"}, nil).(*webui.Plugin)
	esrv := httptest.NewServer(ep.Handler())
	defer esrv.Close()
	resp, body = doRequest(t, http.MethodGet, esrv.URL+"/api/cognition/diagnostics", "secret", "", "")
	var gotErr map[string]string
	if err := json.Unmarshal(body, &gotErr); err != nil || resp.StatusCode != http.StatusInternalServerError ||
		gotErr["error"] != "diagnostic snapshot is unavailable" || strings.Contains(string(body), secret) {
		t.Fatalf("diagnostic error leaked or malformed: status=%d body=%s err=%v", resp.StatusCode, body, err)
	}
}

func TestWebUIInternalErrorsAreNotLeaked(t *testing.T) {
	secret := "internal-secret-db-path-/private/core.db"
	v := &fakeCognitiveView{
		emotionErr:  errors.New(secret + " emotion"),
		workingErr:  errors.New(secret + " working"),
		learningErr: errors.New(secret + " learning"),
	}
	p := webui.NewWithConfig(v, webui.Config{Addr: "127.0.0.1:0", Token: "secret"}, nil).(*webui.Plugin)
	srv := httptest.NewServer(p.Handler())
	defer srv.Close()

	cases := []struct {
		path string
		want string
	}{
		{"/api/emotion?conversation_id=c", "emotion state is unavailable"},
		{"/api/memory/working?conversation_id=c", "working set is unavailable"},
		{"/api/learning", "learning items are unavailable"},
	}
	for _, tc := range cases {
		resp, body := doRequest(t, http.MethodGet, srv.URL+tc.path, "secret", "", "")
		if resp.StatusCode != http.StatusInternalServerError || !strings.Contains(string(body), tc.want) || strings.Contains(string(body), secret) {
			t.Fatalf("GET %s: status=%d body=%s", tc.path, resp.StatusCode, body)
		}
	}

	adapters := &fakeAdapters{
		statuses:  []sdk.AdapterStatus{{ID: "onebot", State: "stopped"}},
		actionErr: errors.New(secret + " action"),
		configErr: errors.New(secret + " config"),
	}
	ap := webui.NewWithConfig(fullView{adapters: adapters}, webui.Config{Addr: "127.0.0.1:0", Token: "secret"}, nil).(*webui.Plugin)
	asrv := httptest.NewServer(ap.Handler())
	defer asrv.Close()

	resp, body := doRequest(t, http.MethodPost, asrv.URL+"/api/adapters/onebot/start", "secret", asrv.URL, `{}`)
	if resp.StatusCode != http.StatusBadRequest || !strings.Contains(string(body), "adapter action failed") || strings.Contains(string(body), secret) {
		t.Fatalf("adapter action error leaked: status=%d body=%s", resp.StatusCode, body)
	}
	resp, body = doRequest(t, http.MethodPut, asrv.URL+"/api/adapters/onebot/config", "secret", asrv.URL, `{"enabled":true}`)
	if resp.StatusCode != http.StatusBadRequest || !strings.Contains(string(body), "adapter configuration update failed") || strings.Contains(string(body), secret) {
		t.Fatalf("adapter config error leaked: status=%d body=%s", resp.StatusCode, body)
	}
	resp, body = doRequest(t, http.MethodPut, asrv.URL+"/api/adapters/onebot/config", "secret", asrv.URL, `{"enabled":`)
	if resp.StatusCode != http.StatusBadRequest || !strings.Contains(string(body), "invalid JSON body") || strings.Contains(string(body), "unexpected EOF") {
		t.Fatalf("invalid JSON error leaked: status=%d body=%s", resp.StatusCode, body)
	}

	ep := webui.NewWithConfig(encodeFailView{}, webui.Config{Addr: "127.0.0.1:0"}, nil).(*webui.Plugin)
	esrv := httptest.NewServer(ep.Handler())
	defer esrv.Close()
	resp, body = doRequest(t, http.MethodGet, esrv.URL+"/api/logs", "", "", "")
	if resp.StatusCode != http.StatusInternalServerError || !strings.Contains(string(body), "response encoding failed") || strings.Contains(string(body), "NaN") || strings.Contains(string(body), "unsupported value") {
		t.Fatalf("encode error leaked or response malformed: status=%d body=%s", resp.StatusCode, body)
	}
	var encodeErr map[string]string
	if err := json.Unmarshal(body, &encodeErr); err != nil || encodeErr["error"] != "response encoding failed" {
		t.Fatalf("encode failure response must be valid JSON: body=%q err=%v", body, err)
	}
}

func TestWebUIAuthSameOriginAndPublicRoutes(t *testing.T) {
	adapters := &fakeAdapters{statuses: []sdk.AdapterStatus{{ID: "onebot", State: "stopped"}}}
	open := webui.NewWithConfig(fullView{adapters: adapters}, webui.Config{Addr: "127.0.0.1:0"}, nil).(*webui.Plugin)
	openSrv := httptest.NewServer(open.Handler())
	defer openSrv.Close()

	resp, _ := doRequest(t, http.MethodGet, openSrv.URL+"/api/status", "", "", "")
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("tokenless loopback GET must stay available: %d", resp.StatusCode)
	}
	resp, _ = doRequest(t, http.MethodPost, openSrv.URL+"/api/adapters/onebot/start", "", "", `{}`)
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("tokenless write must be 403: %d", resp.StatusCode)
	}

	p := webui.NewWithConfig(fullView{adapters: adapters}, webui.Config{Addr: "127.0.0.1:0", Token: "secret"}, nil).(*webui.Plugin)
	srv := httptest.NewServer(p.Handler())
	defer srv.Close()

	for _, path := range []string{"/", "/healthz"} {
		resp, _ = doRequest(t, http.MethodGet, srv.URL+path, "", "", "")
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("public route %s must stay reachable: %d", path, resp.StatusCode)
		}
	}
	resp, _ = doRequest(t, http.MethodGet, srv.URL+"/api/status", "", "", "")
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("missing token must be 401: %d", resp.StatusCode)
	}
	resp, _ = doRequest(t, http.MethodGet, srv.URL+"/api/status", "wrong", "", "")
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("wrong token must be 401: %d", resp.StatusCode)
	}
	resp, _ = doRequest(t, http.MethodGet, srv.URL+"/api/status", "secret", "", "")
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("valid token GET must be 200: %d", resp.StatusCode)
	}

	target := srv.URL + "/api/adapters/onebot/start"
	resp, _ = doRequest(t, http.MethodPost, target, "secret", "", `{}`)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("trusted same-host write without Origin must be 200: %d", resp.StatusCode)
	}
	resp, _ = doRequest(t, http.MethodPost, target, "secret", srv.URL, `{}`)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("same-origin write must be 200: %d", resp.StatusCode)
	}
	for _, origin := range []string{
		"http://evil.example",
		"https://" + strings.TrimPrefix(srv.URL, "http://"),
		"null",
		srv.URL + "/path",
		srv.URL + "?x=1",
		"http://user@" + strings.TrimPrefix(srv.URL, "http://"),
	} {
		resp, body := doRequest(t, http.MethodPost, target, "secret", origin, `{}`)
		if resp.StatusCode != http.StatusForbidden || !strings.Contains(string(body), "cross-origin write rejected") {
			t.Fatalf("Origin %q should be rejected: status=%d body=%s", origin, resp.StatusCode, body)
		}
	}
}

func TestWebUISecurityHeadersAndReadMethods(t *testing.T) {
	p := webui.NewWithConfig(fakeView{}, webui.Config{Addr: "127.0.0.1:0", Token: "secret"}, nil).(*webui.Plugin)
	srv := httptest.NewServer(p.Handler())
	defer srv.Close()

	resp, _ := doRequest(t, http.MethodGet, srv.URL+"/api/status", "secret", "", "")
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET status: %d", resp.StatusCode)
	}
	for header, want := range map[string]string{
		"X-Content-Type-Options": "nosniff",
		"Referrer-Policy":        "no-referrer",
		"X-Frame-Options":        "DENY",
		"Cache-Control":          "no-store",
	} {
		if got := resp.Header.Get(header); got != want {
			t.Fatalf("%s = %q, want %q", header, got, want)
		}
	}
	resp, _ = doRequest(t, http.MethodGet, srv.URL+"/", "", "", "")
	csp := resp.Header.Get("Content-Security-Policy")
	if resp.StatusCode != http.StatusOK || !strings.Contains(csp, "default-src 'self'") || !strings.Contains(csp, "frame-ancestors 'none'") {
		t.Fatalf("index CSP mismatch: status=%d csp=%q", resp.StatusCode, csp)
	}

	readPaths := []string{
		"/api/status", "/api/plugins", "/api/modules", "/api/logs", "/api/adapters",
		"/api/tools/schema?name=x", "/api/traces", "/api/cognition/audits", "/api/cognition/diagnostics", "/metrics",
	}
	for _, path := range readPaths {
		resp, body := doRequest(t, http.MethodPost, srv.URL+path, "secret", srv.URL, `{}`)
		if resp.StatusCode != http.StatusMethodNotAllowed || resp.Header.Get("Allow") != "GET, HEAD" {
			t.Fatalf("POST %s: status=%d allow=%q body=%s", path, resp.StatusCode, resp.Header.Get("Allow"), body)
		}
	}
}
