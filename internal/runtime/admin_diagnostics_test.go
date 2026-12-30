package runtime_test

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"path/filepath"
	"strings"
	"testing"

	"icarosu/internal/config"
	localadapter "icarosu/internal/plugins/adapter/local"
	"icarosu/internal/plugins/adapter/onebot"
	webuiplugin "icarosu/internal/plugins/interface/webui"
	"icarosu/internal/runtime"
	"icarosu/internal/sdk"
)

func TestRuntimeDiagnosticSnapshotEndpointIsReadOnlyAndSanitized(t *testing.T) {
	llmSrv := mockLLMServer(t, "诊断回复")
	corePath := writeCoreConfig(t,
		llmSrv.URL,
		onebot.Config{Enabled: false, WSURL: "ws://127.0.0.1:6700"},
		webuiplugin.Config{Addr: "127.0.0.1:0", Token: "diag-webui-secret"},
	)
	cfg, err := config.Load(corePath)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	cfg.Store.DSN = filepath.Join(t.TempDir(), "diagnostics.db")
	rt, err := runtime.New(cfg, runtime.Options{Adapter: runtime.AdapterNone, WebUI: true, LogWriter: io.Discard, ConfigPath: corePath})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	if err := rt.Start(context.Background()); err != nil {
		t.Fatalf("Start: %v", err)
	}
	defer func() { _ = rt.Stop(context.Background()) }()
	if _, err := rt.Ask(context.Background(), "请生成一次诊断快照"); err != nil {
		t.Fatalf("Ask: %v", err)
	}

	path := "/api/cognition/diagnostics?conversation_id=" + url.QueryEscape(string(localadapter.ConvID)) + "&audit_limit=10"
	req, _ := http.NewRequest(http.MethodGet, "http://"+rt.WebUIAddr()+path, nil)
	req.Header.Set("Authorization", "Bearer diag-webui-secret")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("GET diagnostics: %v", err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET diagnostics status=%d body=%s", resp.StatusCode, body)
	}
	var snapshot sdk.DiagnosticSnapshot
	if err := json.Unmarshal(body, &snapshot); err != nil {
		t.Fatalf("decode diagnostic snapshot: %v body=%s", err, body)
	}
	if snapshot.ScopeRef == "" || snapshot.ScopeRef == string(localadapter.ConvID) ||
		snapshot.LatestTrace == nil || snapshot.LatestTrace.ConversationRef == string(localadapter.ConvID) {
		t.Fatalf("snapshot leaked full conversation identifier: %+v", snapshot)
	}
	if len(snapshot.Omitted) == 0 || snapshot.Metrics["memory_summary_failures_total"] < 0 {
		t.Fatalf("snapshot omission/metrics missing: omitted=%v metrics=%v", snapshot.Omitted, snapshot.Metrics)
	}
	for _, sensitive := range []string{string(localadapter.ConvID), "diag-webui-secret", "请生成一次诊断快照"} {
		if strings.Contains(string(body), sensitive) {
			t.Fatalf("diagnostic snapshot leaked sensitive string %q: %s", sensitive, body)
		}
	}

	for _, method := range []string{http.MethodPost, http.MethodPut, http.MethodPatch, http.MethodDelete} {
		req, _ := http.NewRequest(method, "http://"+rt.WebUIAddr()+path, strings.NewReader(`{}`))
		req.Header.Set("Authorization", "Bearer diag-webui-secret")
		req.Header.Set("Origin", "http://"+rt.WebUIAddr())
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatalf("%s diagnostics: %v", method, err)
		}
		body, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		if resp.StatusCode != http.StatusMethodNotAllowed || resp.Header.Get("Allow") != "GET, HEAD" {
			t.Fatalf("%s diagnostics status=%d allow=%q body=%s", method, resp.StatusCode, resp.Header.Get("Allow"), body)
		}
	}
}
