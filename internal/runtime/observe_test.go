package runtime_test

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"icarosu/internal/config"
	"icarosu/internal/logger"
	"icarosu/internal/plugins/adapter/onebot"
	webuiplugin "icarosu/internal/plugins/interface/webui"
	"icarosu/internal/runtime"
	"icarosu/internal/sdk"
)

// writeCoreConfig 生成一个带 WebUI 监听 :0 与 OneBot 配置的临时 core.yaml。
func writeCoreConfig(t *testing.T, baseURL string, onebotCfg onebot.Config, webuiCfg webuiplugin.Config) string {
	t.Helper()
	dir := t.TempDir()
	core := config.Default()
	core.Store.DSN = ""
	core.Providers = map[string]config.ProviderConfig{
		"deepseek": {
			BaseURL: baseURL,
			APIKey:  "dummy-provider-key-value",
			Models:  []config.ProviderModel{{Name: "deepseek-chat", Kind: "llm"}},
		},
	}
	core.LLM.Provider = "deepseek"
	core.LLM.Model = "deepseek-chat"
	core.VLM = config.VLMConfig{}
	core.Log.Level = "debug"
	core.ProvidersFile = ""
	core.PluginsDir = ""

	providers := `providers:
  deepseek:
    base_url: "` + baseURL + `"
    api_key: "dummy-provider-key-value"
    models:
      - name: "deepseek-chat"
        kind: "llm"
llm:
  provider: "deepseek"
  model: "deepseek-chat"
  temperature: 0.5
  max_tokens: 100
  timeout_seconds: 5
`
	if err := os.WriteFile(filepath.Join(dir, "providers.yaml"), []byte(providers), 0o644); err != nil {
		t.Fatalf("write providers: %v", err)
	}
	coreText := `version: 1
providers_file: "providers.yaml"
plugins_dir: ""
log:
  level: "debug"
store:
  driver: "sqlite"
  dsn: ""
queue:
  workers: 2
  buffer: 16
plugins:
  adapter.onebot:
    enabled: ` + boolLiteral(onebotCfg.Enabled) + `
    ws_url: "` + onebotCfg.WSURL + `"
    access_token: "` + onebotCfg.AccessToken + `"
    admin_ids: []
  interface.webui:
    addr: "` + webuiCfg.Addr + `"
    token: "` + webuiCfg.Token + `"
`
	path := filepath.Join(dir, "core.yaml")
	if err := os.WriteFile(path, []byte(coreText), 0o644); err != nil {
		t.Fatalf("write core: %v", err)
	}
	return path
}

func boolLiteral(v bool) string {
	if v {
		return "true"
	}
	return "false"
}

func TestServeRuntimeWebUILogsModulesAndAdapterPersistence(t *testing.T) {
	llmSrv := mockLLMServer(t, "你好")
	corePath := writeCoreConfig(t,
		llmSrv.URL,
		onebot.Config{Enabled: false, WSURL: "ws://127.0.0.1:6700", AccessToken: "initial-token-value"},
		webuiplugin.Config{Addr: "127.0.0.1:0", Token: "webui-token-value"},
	)
	cfg, err := config.Load(corePath)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	var logOut bytes.Buffer
	rt, err := runtime.New(cfg, runtime.Options{
		Adapter:    runtime.AdapterNone,
		WebUI:      true,
		LogWriter:  &logOut,
		ConfigPath: corePath,
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	if err := rt.Start(context.Background()); err != nil {
		t.Fatalf("Start: %v", err)
	}
	defer func() { _ = rt.Stop(context.Background()) }()

	addr := rt.WebUIAddr()
	if !strings.HasPrefix(addr, "127.0.0.1:") || strings.HasSuffix(addr, ":0") {
		t.Fatalf("unexpected webui addr: %q", addr)
	}
	base := "http://" + addr

	getJSON := func(path string, dst any) {
		t.Helper()
		req, _ := http.NewRequest(http.MethodGet, base+path, nil)
		req.Header.Set("Authorization", "Bearer webui-token-value")
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatalf("GET %s: %v", path, err)
		}
		defer resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			body, _ := io.ReadAll(resp.Body)
			t.Fatalf("GET %s: status %d body %s", path, resp.StatusCode, body)
		}
		if err := json.NewDecoder(resp.Body).Decode(dst); err != nil {
			t.Fatalf("decode %s: %v", path, err)
		}
	}

	// Ask 仍可正常工作。
	res, err := rt.Ask(context.Background(), "在吗")
	if err != nil {
		t.Fatalf("Ask: %v", err)
	}
	if res.Text != "你好" {
		t.Fatalf("unexpected ask reply: %+v", res)
	}

	var modules []sdk.ModuleReport
	getJSON("/api/modules", &modules)
	byID := map[string]sdk.ModuleReport{}
	for _, m := range modules {
		byID[m.ID] = m
	}
	for _, id := range []string{"core.kernel", "service.llm", "adapter.onebot", "interface.webui", "persona.default", "drive.attention"} {
		if _, ok := byID[id]; !ok {
			t.Fatalf("missing module report %q in %+v", id, modules)
		}
	}
	if byID["service.llm"].Counters["requests_total"] < 1 {
		t.Fatalf("expected llm request counter: %+v", byID["service.llm"])
	}
	if byID["adapter.onebot"].Details["state"] != "stopped" {
		t.Fatalf("expected onebot stopped: %+v", byID["adapter.onebot"])
	}
	if byID["interface.webui"].Details["addr"] != addr {
		t.Fatalf("unexpected webui report: %+v", byID["interface.webui"])
	}
	if byID["persona.default"].Counters["provides"] < 1 {
		t.Fatalf("expected persona provides counter: %+v", byID["persona.default"])
	}

	var status map[string]any
	getJSON("/api/status", &status)
	for _, key := range []string{"modules", "adapters", "logs", "metrics", "plugins"} {
		if _, ok := status[key]; !ok {
			t.Fatalf("status missing %q", key)
		}
	}

	var logs []sdk.LogEntry
	getJSON("/api/logs?limit=500&level=info", &logs)
	if len(logs) == 0 {
		t.Fatal("expected runtime logs via /api/logs")
	}
	foundLLM := false
	for _, e := range logs {
		if e.Module == "llm" {
			foundLLM = true
		}
		if strings.Contains(e.Line, "dummy-provider-key-value") || strings.Contains(e.Line, "initial-token-value") {
			t.Fatalf("log leaked secret: %s", e.Line)
		}
	}
	if !foundLLM {
		t.Fatalf("expected llm module log, got %+v", logs)
	}
	if !strings.Contains(logOut.String(), "runtime started") {
		t.Fatalf("expected text logs on LogWriter, got %q", logOut.String())
	}

	var adapters []sdk.AdapterStatus
	getJSON("/api/adapters", &adapters)
	if len(adapters) != 1 || adapters[0].ID != "onebot" || adapters[0].State != "stopped" {
		t.Fatalf("unexpected adapters: %+v", adapters)
	}
	if adapters[0].Config["access_token"] != "***" {
		t.Fatalf("access token must be redacted: %+v", adapters[0].Config)
	}

	// 更新配置并持久化：token 保持（"***"），ws_url 更新，enabled=true。
	put := func(path, body string) (*http.Response, []byte) {
		t.Helper()
		req, _ := http.NewRequest(http.MethodPut, base+path, strings.NewReader(body))
		req.Header.Set("Authorization", "Bearer webui-token-value")
		req.Header.Set("Content-Type", "application/json")
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatalf("PUT %s: %v", path, err)
		}
		defer resp.Body.Close()
		data, _ := io.ReadAll(resp.Body)
		return resp, data
	}
	resp, body := put("/api/adapters/onebot/config", `{"ws_url":"ws://127.0.0.1:7000","access_token":"***","enabled":true,"admin_ids":[123456789]}`)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("PUT config: status %d body %s", resp.StatusCode, body)
	}
	var updated sdk.AdapterStatus
	if err := json.Unmarshal(body, &updated); err != nil {
		t.Fatalf("decode updated: %v", err)
	}
	if !updated.Enabled || updated.Config["ws_url"] != "ws://127.0.0.1:7000" || updated.Config["access_token"] != "***" {
		t.Fatalf("unexpected updated adapter: %+v", updated)
	}

	// 重新加载 core.yaml 验证持久化与 token 保留。
	reloaded, err := config.Load(corePath)
	if err != nil {
		t.Fatalf("reload config: %v", err)
	}
	gotCfg := onebot.DefaultConfig()
	if found, err := reloaded.Plugin("adapter.onebot", &gotCfg); err != nil || !found {
		t.Fatalf("reload adapter config: found=%v err=%v", found, err)
	}
	if !gotCfg.Enabled || gotCfg.WSURL != "ws://127.0.0.1:7000" || gotCfg.AccessToken != "initial-token-value" || len(gotCfg.AdminIDs) != 1 || gotCfg.AdminIDs[0] != 123456789 {
		t.Fatalf("unexpected persisted config: %+v", gotCfg)
	}
	raw, _ := os.ReadFile(corePath)
	if strings.Contains(string(raw), "webui-token-value") == false {
		t.Fatalf("webui config should be preserved")
	}
	if !strings.Contains(string(raw), `addr: "127.0.0.1:0"`) {
		t.Fatalf("webui addr should be preserved: %s", raw)
	}

	// 停止适配器并写回 enabled=false。
	req, _ := http.NewRequest(http.MethodPost, base+"/api/adapters/onebot/stop", strings.NewReader("{}"))
	req.Header.Set("Authorization", "Bearer webui-token-value")
	stopResp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("POST stop: %v", err)
	}
	stopResp.Body.Close()
	if stopResp.StatusCode != http.StatusOK {
		t.Fatalf("POST stop: status %d", stopResp.StatusCode)
	}
	reloaded, err = config.Load(corePath)
	if err != nil {
		t.Fatalf("reload after stop: %v", err)
	}
	gotCfg = onebot.DefaultConfig()
	if _, err := reloaded.Plugin("adapter.onebot", &gotCfg); err != nil {
		t.Fatalf("reload adapter config after stop: %v", err)
	}
	if gotCfg.Enabled {
		t.Fatalf("expected enabled=false after stop, got %+v", gotCfg)
	}
}

func TestRuntimeNewWithExplicitLoggerStillExposesLogs(t *testing.T) {
	llmSrv := mockLLMServer(t, "ok")
	cfg := testConfig(t, llmSrv.URL)
	var out bytes.Buffer
	log, _ := logger.NewRuntime("info", &out, 100)
	rt, err := runtime.New(cfg, runtime.Options{Adapter: runtime.AdapterNone, Logger: log})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	if rt.Logs() != nil {
		t.Fatalf("expected nil logs when caller supplies logger, got %v", rt.Logs())
	}
}

func TestRuntimeRejectsOneBotAdapterMode(t *testing.T) {
	llmSrv := mockLLMServer(t, "ok")
	cfg := testConfig(t, llmSrv.URL)
	if _, err := runtime.New(cfg, runtime.Options{Adapter: runtime.AdapterMode("onebot")}); err == nil {
		t.Fatal("expected unsupported adapter mode error")
	}
}

func TestRuntimeWebUIStartsWithDisabledOneBot(t *testing.T) {
	llmSrv := mockLLMServer(t, "ok")
	corePath := writeCoreConfig(t,
		llmSrv.URL,
		onebot.Config{Enabled: false, WSURL: "ws://127.0.0.1:6700"},
		webuiplugin.Config{Addr: "127.0.0.1:0"},
	)
	cfg, err := config.Load(corePath)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	// 不显式指定 Adapter：WebUI 模式默认 AdapterNone。
	rt, err := runtime.New(cfg, runtime.Options{WebUI: true, LogWriter: io.Discard, ConfigPath: corePath})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	if err := rt.Start(ctx); err != nil {
		t.Fatalf("Start: %v", err)
	}
	time.Sleep(20 * time.Millisecond)
	statuses := rt.AdapterStatuses()
	if len(statuses) != 1 || statuses[0].State != "stopped" || statuses[0].Connected {
		t.Fatalf("expected stopped onebot: %+v", statuses)
	}
	if err := rt.Stop(context.Background()); err != nil {
		t.Fatalf("Stop: %v", err)
	}
}

func TestDeferEventReinjectedWithoutRepeatingObservers(t *testing.T) {
	llmSrv := mockLLMServer(t, "ok")
	cfg := testConfig(t, llmSrv.URL)
	rt, err := runtime.New(cfg, runtime.Options{Adapter: runtime.AdapterNone, LogWriter: io.Discard})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	if err := rt.Start(context.Background()); err != nil {
		t.Fatalf("Start: %v", err)
	}
	defer func() { _ = rt.Stop(context.Background()) }()

	ev := sdk.Event{
		ID:   "defer-e2e",
		Kind: "message.created",
		Conversation: sdk.Conversation{
			ID:        "qq:group:1",
			AdapterID: "onebot",
			Kind:      "group",
			Metadata:  map[string]string{"native_id": "1"},
		},
		Actor: sdk.Actor{ID: "qq:user:200", Name: "小明"},
		Self:  "qq:user:1",
		Parts: []sdk.Part{{Type: sdk.PartText, Text: "随便聊聊"}},
		Meta:  map[string]string{"defer_attempt": "1"},
	}
	if _, err := rt.HandleEvent(context.Background(), ev); err != nil {
		t.Fatalf("HandleEvent: %v", err)
	}
	reports := rt.ModuleReports(context.Background())
	var tieredReport sdk.ModuleReport
	for _, r := range reports {
		if r.ID == "memory.tiered" {
			tieredReport = r
		}
	}
	if tieredReport.Counters["observed"] != 0 {
		t.Fatalf("deferred retry should not re-run observers, got %+v", tieredReport.Counters)
	}
}
