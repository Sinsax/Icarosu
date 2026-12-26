package webui_test

import (
	"context"
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"icarosu/internal/plugins/interface/webui"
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
	return []sdk.Trace{{TurnID: "t1", Decision: sdk.Decision{Kind: sdk.DecisionReply}}}
}

func TestWebUIRejectsWritesWithoutToken(t *testing.T) {
	p := webui.New(fakeView{}, nil).(*webui.Plugin)
	srv := httptest.NewServer(p.Handler())
	defer srv.Close()

	req, _ := http.NewRequest(http.MethodPost, srv.URL+"/api/plugins/toggle", strings.NewReader(`{"id":"x","enabled":true}`))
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

	p := webui.NewWithConfig(fakeView{}, webui.Config{Enabled: true, Addr: ln.Addr().String(), Token: "secret"}, nil).(*webui.Plugin)
	if err := p.Start(context.Background()); err == nil {
		t.Fatal("expected listen error")
	}
}

func TestWebUIRequiresTokenOnNonLoopback(t *testing.T) {
	p := webui.NewWithConfig(fakeView{}, webui.Config{Enabled: true, Addr: "0.0.0.0:0"}, nil).(*webui.Plugin)
	if err := p.Start(context.Background()); err == nil {
		t.Fatal("expected non-loopback token error")
	}
}

func TestWebUIEndpoints(t *testing.T) {
	p := webui.New(fakeView{}, nil).(*webui.Plugin)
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
}

func TestWebUIRemovedWriteEndpoints(t *testing.T) {
	p := webui.NewWithConfig(fakeView{}, webui.Config{Enabled: true, Addr: "127.0.0.1:8081", Token: "secret"}, nil).(*webui.Plugin)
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
