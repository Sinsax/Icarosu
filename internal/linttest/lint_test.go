package linttest

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"icarosu/bundles/standard"
	"icarosu/internal/sdk"
)

func TestBundlePluginIDsUnique(t *testing.T) {
	seen := make(map[string]bool)
	for _, p := range standard.Plugins() {
		id := p.ID()
		if id == "" {
			t.Fatalf("plugin %T has empty id", p)
		}
		if seen[id] {
			t.Fatalf("duplicate plugin id %q", id)
		}
		seen[id] = true
	}
}

func TestBundlePluginIDsWellFormed(t *testing.T) {
	re := regexp.MustCompile(`^[a-z][a-z0-9]*\.[a-z][a-z0-9]*$`)
	for _, p := range standard.Plugins() {
		if !re.MatchString(p.ID()) {
			t.Fatalf("plugin id %q does not match <kind>.<name>", p.ID())
		}
	}
}

func TestStandardBundleExcludesAdapters(t *testing.T) {
	for _, p := range standard.Plugins() {
		if strings.HasPrefix(p.ID(), "adapter.") {
			t.Fatalf("standard bundle must not include adapter %q", p.ID())
		}
	}
}

var secretPattern = regexp.MustCompile(`(?i)(sk-[A-Za-z0-9_-]{16,}|(api[_-]?key|access[_-]?token|token|secret|password|passwd)\s*[:=]\s*["'][^"']{6,}["'])`)

var privateIPPattern = regexp.MustCompile(`\b(?:10\.[0-9]{1,3}\.[0-9]{1,3}\.[0-9]{1,3}|192\.168\.[0-9]{1,3}\.[0-9]{1,3}|172\.(?:1[6-9]|2[0-9]|3[01])\.[0-9]{1,3}\.[0-9]{1,3})\b`)

func isIgnoredScanPath(path string) bool {
	clean := filepath.ToSlash(filepath.Clean(path))
	for _, ignored := range []string{
		"configs/config.yaml",
		"configs/config.yaml.bak",
		"configs/llm.local.yaml",
		"configs/core.yaml",
		"configs/providers.yaml",
	} {
		if clean == ignored {
			return true
		}
	}
	if strings.HasPrefix(clean, "configs/plugins/") && (strings.HasSuffix(clean, ".yaml") || strings.HasSuffix(clean, ".yml")) {
		return true
	}
	return false
}

func TestNoHardcodedSecrets(t *testing.T) {
	root := filepath.Join("..", "..")
	err := filepath.WalkDir(root, func(path string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			switch d.Name() {
			case ".git", ".go", "node_modules", "data", "MaiBot", ".tmp":
				return filepath.SkipDir
			}
			if strings.HasPrefix(d.Name(), ".config-") {
				return filepath.SkipDir
			}
			return nil
		}
		ext := filepath.Ext(path)
		if ext != ".go" && ext != ".yaml" && ext != ".yml" && ext != ".json" {
			return nil
		}
		if strings.HasSuffix(path, "_test.go") {
			return nil
		}
		rel, err := filepath.Rel(root, path)
		if err != nil {
			return err
		}
		if isIgnoredScanPath(rel) {
			return nil
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		if secretPattern.Match(data) {
			t.Errorf("possible hardcoded secret in %s", path)
		}
		if privateIPPattern.Match(data) {
			t.Errorf("possible private IP address in %s", path)
		}
		return nil
	})
	if err != nil {
		t.Fatalf("walk: %v", err)
	}
}

var _ sdk.Plugin = standard.Plugins()[0]
