package runtime_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"icarosu/internal/config"
	"icarosu/internal/runtime"
)

func mockLLMServer(t *testing.T, reply string) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/chat/completions" {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"choices": []map[string]any{
				{"message": map[string]any{"role": "assistant", "content": reply}},
			},
			"usage": map[string]any{"total_tokens": 12},
		})
	}))
	t.Cleanup(srv.Close)
	return srv
}

func testConfig(t *testing.T, baseURL string) *config.Config {
	t.Helper()
	cfg := config.Default()
	cfg.Store.DSN = ""
	provider := cfg.Providers["deepseek"]
	provider.BaseURL = baseURL
	cfg.Providers["deepseek"] = provider
	cfg.LLM.BaseURL = baseURL
	cfg.VLM.Provider = ""
	cfg.VLM.BaseURL = ""
	cfg.VLM.Model = ""
	return cfg
}

func TestAskReturnsReplyAndDecision(t *testing.T) {
	srv := mockLLMServer(t, "你好呀")
	cfg := testConfig(t, srv.URL)

	rt, err := runtime.New(cfg, runtime.Options{Adapter: runtime.AdapterLocal})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	if err := rt.Start(context.Background()); err != nil {
		t.Fatalf("Start: %v", err)
	}
	defer func() { _ = rt.Stop(context.Background()) }()

	res, err := rt.Ask(context.Background(), "在吗")
	if err != nil {
		t.Fatalf("Ask: %v", err)
	}
	if res.Text != "你好呀" {
		t.Fatalf("unexpected reply: %+v", res)
	}
	if res.Decision.Kind != "reply" || res.Decision.Reason != "local" {
		t.Fatalf("unexpected decision: %+v", res.Decision)
	}
	if res.TurnID == "" {
		t.Fatal("TurnID should not be empty")
	}
}

func TestLocalAdapterStreamsReply(t *testing.T) {
	srv := mockLLMServer(t, "本地回复")
	cfg := testConfig(t, srv.URL)
	var out strings.Builder
	rt, err := runtime.New(cfg, runtime.Options{
		Adapter: runtime.AdapterLocal,
		In:      strings.NewReader("你好\n"),
		Out:     &out,
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	if err := rt.Start(context.Background()); err != nil {
		t.Fatalf("Start: %v", err)
	}
	select {
	case <-rt.LocalAdapter().Done():
	case <-time.After(2 * time.Second):
		t.Fatal("local adapter did not finish on EOF")
	}
	if err := rt.Stop(context.Background()); err != nil {
		t.Fatalf("Stop: %v", err)
	}
	if !strings.Contains(out.String(), "本地回复") {
		t.Fatalf("expected local reply in output, got %q", out.String())
	}
}

func TestAskRejectsEmptyText(t *testing.T) {
	srv := mockLLMServer(t, "x")
	rt, err := runtime.New(testConfig(t, srv.URL), runtime.Options{Adapter: runtime.AdapterNone})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	if err := rt.Start(context.Background()); err != nil {
		t.Fatalf("Start: %v", err)
	}
	defer func() { _ = rt.Stop(context.Background()) }()
	if _, err := rt.Ask(context.Background(), "   "); err == nil {
		t.Fatal("expected error for empty ask text")
	}
}
