package archtest

import (
	"os/exec"
	"strings"
	"testing"
)

func imports(t *testing.T, pkg string) []string {
	t.Helper()
	out, err := exec.Command("go", "list", "-f", "{{range .Imports}}{{.}}\n{{end}}", pkg).Output()
	if err != nil {
		t.Fatalf("go list %s: %v", pkg, err)
	}
	var imports []string
	for _, line := range strings.Split(string(out), "\n") {
		line = strings.TrimSpace(line)
		if line != "" {
			imports = append(imports, line)
		}
	}
	return imports
}

func packages(t *testing.T, pattern string) []string {
	t.Helper()
	out, err := exec.Command("go", "list", pattern).Output()
	if err != nil {
		t.Fatalf("go list %s: %v", pattern, err)
	}
	var pkgs []string
	for _, line := range strings.Split(string(out), "\n") {
		line = strings.TrimSpace(line)
		if line != "" {
			pkgs = append(pkgs, line)
		}
	}
	return pkgs
}

func TestSDKHasNoProjectImports(t *testing.T) {
	for _, imp := range imports(t, "icarosu/internal/sdk") {
		if strings.HasPrefix(imp, "icarosu/internal") {
			t.Fatalf("sdk must not import project packages, got %q", imp)
		}
	}
}

func TestKernelDoesNotImportPlugins(t *testing.T) {
	for _, imp := range imports(t, "icarosu/internal/kernel") {
		if strings.HasPrefix(imp, "icarosu/internal/plugins") {
			t.Fatalf("kernel must not import plugins, got %q", imp)
		}
	}
}

func TestOneBotClientStaysInsideOneBotAdapter(t *testing.T) {
	const internal = "icarosu/internal/plugins/adapter/onebot/internal/qq"
	for _, pkg := range packages(t, "icarosu/...") {
		if strings.HasPrefix(pkg, "icarosu/internal/plugins/adapter/onebot") {
			continue
		}
		for _, imp := range imports(t, pkg) {
			if imp == internal {
				t.Fatalf("%s must not import onebot internal client, got %q", pkg, imp)
			}
		}
	}
}

func TestFirstPartyPluginsDoNotImportKernelOrOtherPlugins(t *testing.T) {
	for _, self := range packages(t, "icarosu/internal/plugins/...") {
		if strings.HasSuffix(self, "/internal/async") {
			continue
		}
		for _, imp := range imports(t, self) {
			if strings.HasPrefix(imp, "icarosu/internal/kernel") {
				t.Fatalf("%s must not import kernel, got %q", self, imp)
			}
			if strings.HasPrefix(imp, "icarosu/internal/plugins/") && imp != self {
				// 插件内部共享工具包（reflection/internal/async）允许被同族插件引用。
				if strings.Contains(imp, "/internal/") {
					continue
				}
				t.Fatalf("%s must not import other plugins, got %q", self, imp)
			}
		}
	}
}
