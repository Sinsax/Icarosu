package config_test

import (
	"icarosu/internal/config"
	"os"
	"strings"
	"testing"
)

func TestLoadPluginsSectionDoesNotRewrite(t *testing.T) {
	content := `version: 12
llm_config_file: ""
plugins:
  persona.default:
    name: "测试"
    speaking_style: "短句"
`
	path := writeTempConfig(t, content)
	before, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read: %v", err)
	}
	cfg, err := config.Load(path)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if cfg.Plugins == nil {
		t.Fatal("plugins section not parsed")
	}
	if _, ok := cfg.Plugins["persona.default"]; !ok {
		t.Fatalf("missing persona.default plugin config: %+v", cfg.Plugins)
	}
	after, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read after: %v", err)
	}
	if string(before) != string(after) {
		t.Fatalf("plugins section should not trigger rewrite:\nbefore:\n%s\nafter:\n%s", before, after)
	}
	if !strings.Contains(string(after), "plugins:") {
		t.Fatalf("plugins section lost after load:\n%s", after)
	}
}
