package cli_test

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"icarosu/internal/cli"
)

func runCLI(t *testing.T, args []string, stdin string) (int, string, string) {
	t.Helper()
	var out, errBuf bytes.Buffer
	code := cli.Run(context.Background(), args, strings.NewReader(stdin), &out, &errBuf)
	return code, out.String(), errBuf.String()
}

func mockServer(t *testing.T, reply string) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"choices": []map[string]any{
				{"message": map[string]any{"role": "assistant", "content": reply}},
			},
		})
	}))
	t.Cleanup(srv.Close)
	return srv
}

func prepareConfig(t *testing.T, srvURL string) string {
	t.Helper()
	dir := t.TempDir()
	code, out, errOut := runCLI(t, []string{"config", "init", "--dir", dir}, "")
	if code != 0 {
		t.Fatalf("config init failed: code=%d out=%q err=%q", code, out, errOut)
	}
	corePath := filepath.Join(dir, "core.yaml")
	providersPath := filepath.Join(dir, "providers.yaml")
	core, err := os.ReadFile(corePath)
	if err != nil {
		t.Fatalf("read core: %v", err)
	}
	// 使用临时数据库路径并关闭 webui，避免测试期间监听端口。
	coreText := strings.Replace(string(core), `dsn: "data/bot.db"`, `dsn: ""`, 1)
	if err := os.WriteFile(corePath, []byte(coreText), 0o644); err != nil {
		t.Fatalf("write core: %v", err)
	}
	providers, err := os.ReadFile(providersPath)
	if err != nil {
		t.Fatalf("read providers: %v", err)
	}
	providersText := strings.Replace(string(providers), "https://api.deepseek.com/v1", srvURL, 1)
	providersText = strings.Replace(providersText, `api_key: ""`, `api_key: "dummy-provider-key-value"`, 1)
	if err := os.WriteFile(providersPath, []byte(providersText), 0o644); err != nil {
		t.Fatalf("write providers: %v", err)
	}
	return corePath
}

func TestConfigInitAndValidate(t *testing.T) {
	dir := t.TempDir()
	code, out, errOut := runCLI(t, []string{"config", "init", "--dir", dir}, "")
	if code != 0 {
		t.Fatalf("config init: code=%d out=%q err=%q", code, out, errOut)
	}
	for _, rel := range []string{"core.yaml", "providers.yaml", "plugins/README.md"} {
		if _, err := os.Stat(filepath.Join(dir, rel)); err != nil {
			t.Fatalf("missing generated file %s: %v", rel, err)
		}
	}
	// 已存在时不覆盖。
	if err := os.WriteFile(filepath.Join(dir, "core.yaml"), []byte("custom"), 0o644); err != nil {
		t.Fatalf("write core: %v", err)
	}
	code, out, _ = runCLI(t, []string{"config", "init", "--dir", dir}, "")
	if code != 0 || !strings.Contains(out, "skip") {
		t.Fatalf("expected skip on existing files: code=%d out=%q", code, out)
	}
	data, _ := os.ReadFile(filepath.Join(dir, "core.yaml"))
	if string(data) != "custom" {
		t.Fatal("existing file should not be overwritten without --force")
	}
	code, out, _ = runCLI(t, []string{"config", "init", "--dir", dir, "--force"}, "")
	if code != 0 || !strings.Contains(out, "wrote") {
		t.Fatalf("expected overwrite with --force: code=%d out=%q", code, out)
	}

	corePath := filepath.Join(dir, "core.yaml")
	code, out, errOut = runCLI(t, []string{"config", "validate", "--config", corePath}, "")
	if code != 0 || !strings.Contains(out, "config valid") {
		t.Fatalf("config validate: code=%d out=%q err=%q", code, out, errOut)
	}
}

func TestConfigValidateRejectsOldConfig(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "config.yaml")
	if err := os.WriteFile(path, []byte("version: 12\nbot:\n  name: old\n"), 0o644); err != nil {
		t.Fatalf("write: %v", err)
	}
	code, _, errOut := runCLI(t, []string{"config", "validate", "--config", path}, "")
	if code == 0 || !strings.Contains(errOut, "version 12") {
		t.Fatalf("expected version error, code=%d err=%q", code, errOut)
	}
}

func TestConfigShowRedactsSecrets(t *testing.T) {
	srv := mockServer(t, "ok")
	corePath := prepareConfig(t, srv.URL)
	code, out, errOut := runCLI(t, []string{"config", "show", "--config", corePath}, "")
	if code != 0 {
		t.Fatalf("config show: code=%d err=%q", code, errOut)
	}
	if strings.Contains(out, "dummy-provider-key-value") {
		t.Fatalf("config show leaked api key: %s", out)
	}
	if !strings.Contains(out, "***") {
		t.Fatalf("config show should redact secret: %s", out)
	}
	code, out, errOut = runCLI(t, []string{"config", "show", "--config", corePath, "--json"}, "")
	if code != 0 {
		t.Fatalf("config show --json: code=%d err=%q", code, errOut)
	}
	if strings.Contains(out, "dummy-provider-key-value") || !strings.Contains(out, "***") {
		t.Fatalf("config show --json redaction failed: %s", out)
	}
}

func TestAskJSON(t *testing.T) {
	srv := mockServer(t, "mock reply")
	corePath := prepareConfig(t, srv.URL)
	code, out, errOut := runCLI(t, []string{"ask", "--config", corePath, "--json", "你好"}, "")
	if code != 0 {
		t.Fatalf("ask: code=%d out=%q err=%q", code, out, errOut)
	}
	var res struct {
		Text     string `json:"text"`
		Decision struct {
			Kind   string `json:"kind"`
			Reason string `json:"reason"`
		} `json:"decision"`
		TurnID string `json:"turn_id"`
	}
	if err := json.Unmarshal([]byte(strings.TrimSpace(out)), &res); err != nil {
		t.Fatalf("decode ask json: %v (%q)", err, out)
	}
	if res.Text != "mock reply" || res.Decision.Kind != "reply" || res.TurnID == "" {
		t.Fatalf("unexpected ask result: %+v", res)
	}
}

func TestAskReadsStdinAndGlobalConfig(t *testing.T) {
	srv := mockServer(t, "stdin reply")
	corePath := prepareConfig(t, srv.URL)
	code, out, errOut := runCLI(t, []string{"--config", corePath, "ask"}, "来自标准输入的问题")
	if code != 0 {
		t.Fatalf("ask stdin: code=%d out=%q err=%q", code, out, errOut)
	}
	if strings.TrimSpace(out) != "stdin reply" {
		t.Fatalf("unexpected stdout: %q", out)
	}
}

func TestChatPipe(t *testing.T) {
	srv := mockServer(t, "chat reply")
	corePath := prepareConfig(t, srv.URL)
	code, out, errOut := runCLI(t, []string{"chat", "--config", corePath}, "你好\n")
	if code != 0 {
		t.Fatalf("chat: code=%d out=%q err=%q", code, out, errOut)
	}
	if !strings.Contains(out, "chat reply") {
		t.Fatalf("expected chat reply in stdout, got %q", out)
	}
}

func TestVersionAndHelp(t *testing.T) {
	code, out, _ := runCLI(t, []string{"version"}, "")
	if code != 0 || !strings.Contains(out, "icarosu") {
		t.Fatalf("version: code=%d out=%q", code, out)
	}
	code, out, _ = runCLI(t, []string{"help"}, "")
	if code != 0 || !strings.Contains(out, "chat") || !strings.Contains(out, "config init") {
		t.Fatalf("help: code=%d out=%q", code, out)
	}
	code, _, errOut := runCLI(t, []string{"unknown"}, "")
	if code != 2 || !strings.Contains(errOut, "unknown command") {
		t.Fatalf("unknown command: code=%d err=%q", code, errOut)
	}
}

type syncBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *syncBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *syncBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

func prepareServeConfig(t *testing.T, srvURL string) string {
	t.Helper()
	corePath := prepareConfig(t, srvURL)
	data, err := os.ReadFile(corePath)
	if err != nil {
		t.Fatalf("read core: %v", err)
	}
	text := strings.Replace(string(data), `addr: "127.0.0.1:8080"`, `addr: "127.0.0.1:0"`, 1)
	if err := os.WriteFile(corePath, []byte(text), 0o644); err != nil {
		t.Fatalf("write core: %v", err)
	}
	return corePath
}

func TestServePrintsSummaryAndExitsOnCancel(t *testing.T) {
	srv := mockServer(t, "ok")
	corePath := prepareServeConfig(t, srv.URL)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	var out, errBuf syncBuffer
	done := make(chan int, 1)
	go func() {
		done <- cli.Run(ctx, []string{"serve", "--config", corePath}, strings.NewReader(""), &out, &errBuf)
	}()
	deadline := time.Now().Add(5 * time.Second)
	for !strings.Contains(out.String(), "Icarosu server started") {
		if time.Now().After(deadline) {
			t.Fatalf("serve did not print summary; stdout=%q stderr=%q", out.String(), errBuf.String())
		}
		time.Sleep(10 * time.Millisecond)
	}
	summary := out.String()
	for _, want := range []string{"config:", corePath, "webui:", "http://127.0.0.1:", "token: not set", "adapters: onebot=stopped", "log:"} {
		if !strings.Contains(summary, want) {
			t.Fatalf("summary missing %q:\n%s", want, summary)
		}
	}
	if strings.Contains(summary, "127.0.0.1:0 ") || strings.Contains(summary, "http://127.0.0.1:0\n") {
		t.Fatalf("summary should show actual listen addr, not :0:\n%s", summary)
	}
	cancel()
	select {
	case code := <-done:
		if code != 0 {
			t.Fatalf("serve exit code = %d; stderr=%q", code, errBuf.String())
		}
	case <-time.After(5 * time.Second):
		t.Fatal("serve did not exit after cancel")
	}
	if !strings.Contains(errBuf.String(), "runtime started") {
		t.Fatalf("expected structured logs on stderr, got %q", errBuf.String())
	}
}

func TestServeRejectsOneBotFlag(t *testing.T) {
	srv := mockServer(t, "ok")
	corePath := prepareServeConfig(t, srv.URL)
	code, out, errOut := runCLI(t, []string{"serve", "--onebot", "--config", corePath}, "")
	if code != 2 {
		t.Fatalf("serve --onebot should fail with code 2, got %d out=%q err=%q", code, out, errOut)
	}
	if !strings.Contains(errOut, "onebot") {
		t.Fatalf("expected unknown flag error, got %q", errOut)
	}
}

func TestServeRequiresWebUITokenOnNonLoopback(t *testing.T) {
	srv := mockServer(t, "ok")
	corePath := prepareServeConfig(t, srv.URL)
	data, _ := os.ReadFile(corePath)
	text := strings.Replace(string(data), `addr: "127.0.0.1:0"`, `addr: "0.0.0.0:0"`, 1)
	if err := os.WriteFile(corePath, []byte(text), 0o644); err != nil {
		t.Fatalf("write core: %v", err)
	}
	code, out, errOut := runCLI(t, []string{"serve", "--config", corePath}, "")
	if code == 0 {
		t.Fatalf("expected serve failure without token on non-loopback, out=%q", out)
	}
	if !strings.Contains(errOut, "token") {
		t.Fatalf("expected token error, got %q", errOut)
	}
}
