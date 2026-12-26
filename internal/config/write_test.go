package config_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"icarosu/internal/config"
)

func TestUpdatePluginConfigPersistsAndReloads(t *testing.T) {
	dir := newConfigDir(t)
	path := filepath.Join(dir, "core.yaml")
	original, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read core: %v", err)
	}
	// 添加注释，验证写回后保留。
	withComment := strings.Replace(string(original), "plugins:\n", "# keep this comment\nplugins:\n", 1)
	if err := os.WriteFile(path, []byte(withComment), 0o644); err != nil {
		t.Fatalf("write core: %v", err)
	}

	value := map[string]any{
		"enabled":      true,
		"ws_url":       "ws://127.0.0.1:7000",
		"access_token": "token-placeholder",
		"admin_ids":    []int64{123456789},
	}
	if err := config.UpdatePluginConfig(path, "adapter.onebot", value); err != nil {
		t.Fatalf("UpdatePluginConfig: %v", err)
	}

	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read updated: %v", err)
	}
	if !strings.Contains(string(data), "# keep this comment") {
		t.Fatalf("comment lost after update:\n%s", data)
	}
	if strings.Contains(string(data), "echo:") {
		t.Fatalf("unexpected external plugin data: %s", data)
	}

	cfg, err := config.Load(path)
	if err != nil {
		t.Fatalf("reload: %v", err)
	}
	var got struct {
		Enabled     bool    `json:"enabled"`
		WSURL       string  `json:"ws_url"`
		AccessToken string  `json:"access_token"`
		AdminIDs    []int64 `json:"admin_ids"`
	}
	found, err := cfg.Plugin("adapter.onebot", &got)
	if err != nil || !found {
		t.Fatalf("Plugin adapter.onebot: found=%v err=%v", found, err)
	}
	if !got.Enabled || got.WSURL != "ws://127.0.0.1:7000" || got.AccessToken != "token-placeholder" || len(got.AdminIDs) != 1 || got.AdminIDs[0] != 123456789 {
		t.Fatalf("unexpected persisted config: %+v", got)
	}
	// 其他插件配置仍然存在。
	var persona struct {
		Name string `json:"name"`
	}
	if found, err := cfg.Plugin("persona.default", &persona); err != nil || !found || persona.Name != "测试人格" {
		t.Fatalf("persona config changed: found=%v err=%v persona=%+v", found, err, persona)
	}

	// 再次更新同一插件应替换而不是追加。
	if err := config.UpdatePluginConfig(path, "adapter.onebot", map[string]any{
		"enabled":      false,
		"ws_url":       "ws://127.0.0.1:7001",
		"access_token": "",
		"admin_ids":    []int64{},
	}); err != nil {
		t.Fatalf("second update: %v", err)
	}
	cfg, err = config.Load(path)
	if err != nil {
		t.Fatalf("reload second: %v", err)
	}
	if found, err := cfg.Plugin("adapter.onebot", &got); err != nil || !found || got.Enabled || got.WSURL != "ws://127.0.0.1:7001" || got.AccessToken != "" {
		t.Fatalf("unexpected second config: found=%v err=%v %+v", found, err, got)
	}
	data, _ = os.ReadFile(path)
	if strings.Count(string(data), "adapter.onebot:") != 1 {
		t.Fatalf("adapter.onebot should appear once:\n%s", data)
	}
	if strings.Contains(string(data), "e+0") || strings.Contains(string(data), "e+08") {
		t.Fatalf("integers should not be serialized in scientific notation:\n%s", data)
	}
}

func TestUpdatePluginConfigAddsMissingPlugin(t *testing.T) {
	dir := newConfigDir(t)
	path := filepath.Join(dir, "core.yaml")
	if err := config.UpdatePluginConfig(path, "interface.webui", map[string]any{"addr": "127.0.0.1:9090", "token": ""}); err != nil {
		t.Fatalf("UpdatePluginConfig: %v", err)
	}
	cfg, err := config.Load(path)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	var got struct {
		Addr string `json:"addr"`
	}
	if found, err := cfg.Plugin("interface.webui", &got); err != nil || !found || got.Addr != "127.0.0.1:9090" {
		t.Fatalf("unexpected webui config: found=%v err=%v %+v", found, err, got)
	}
}

func TestUpdatePluginConfigDoesNotCorruptOnError(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "core.yaml")
	if err := os.WriteFile(path, []byte("version: 1\nplugins:\n  a:\n    x: 1\n"), 0o644); err != nil {
		t.Fatalf("write: %v", err)
	}
	// 不支持的值类型会导致编码失败。
	if err := config.UpdatePluginConfig(path, "b", map[string]any{"bad": func() {}}); err == nil {
		t.Fatal("expected encode error")
	}
	data, _ := os.ReadFile(path)
	if !strings.Contains(string(data), "x: 1") {
		t.Fatalf("original file should remain intact:\n%s", data)
	}
	entries, _ := os.ReadDir(dir)
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), ".core-") {
			t.Fatalf("temp file left behind: %s", e.Name())
		}
	}
	// 路径不存在时返回错误。
	if err := config.UpdatePluginConfig(filepath.Join(dir, "missing.yaml"), "a", map[string]any{"x": 1}); err == nil {
		t.Fatal("expected missing file error")
	}
}
