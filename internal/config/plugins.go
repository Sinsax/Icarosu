package config

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"gopkg.in/yaml.v3"
)

// Plugin 读取插件配置：先查 core 的 plugins.<id>，再查外部插件目录。
// 找不到时返回 found=false，由调用方使用插件自己的 DefaultConfig()。
func (c *Config) Plugin(id string, dst any) (bool, error) {
	if c == nil {
		return false, nil
	}
	node, ok := c.Plugins[id]
	if !ok {
		node, ok = c.External[id]
	}
	if !ok {
		return false, nil
	}
	if err := decodePluginNode(id, node, dst); err != nil {
		return true, err
	}
	return true, nil
}

func decodePluginNode(id string, node yaml.Node, dst any) error {
	if err := validatePluginNode(id, node); err != nil {
		return err
	}
	var raw any
	if err := node.Decode(&raw); err != nil {
		return fmt.Errorf("decode plugin %q config: %w", id, err)
	}
	data, err := json.Marshal(raw)
	if err != nil {
		return fmt.Errorf("encode plugin %q config: %w", id, err)
	}
	if err := json.Unmarshal(data, dst); err != nil {
		return fmt.Errorf("decode plugin %q config: %w", id, err)
	}
	return nil
}

func validatePluginNode(id string, node yaml.Node) error {
	if id == "" {
		return fmt.Errorf("plugin id must not be empty")
	}
	n := resolveAlias(&node)
	if n == nil || n.Kind != yaml.MappingNode {
		return fmt.Errorf("plugin %q config must be a mapping", id)
	}
	return nil
}

func resolveAlias(n *yaml.Node) *yaml.Node {
	for n != nil && n.Kind == yaml.AliasNode {
		n = n.Alias
	}
	return n
}

func loadExternalPlugins(cfg *Config, dir string) error {
	entries, err := os.ReadDir(dir)
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return fmt.Errorf("read plugins dir %q: %w", dir, err)
	}
	cfg.External = make(map[string]yaml.Node)
	for _, entry := range entries {
		if entry.IsDir() {
			continue
		}
		name := entry.Name()
		if strings.HasPrefix(name, ".") || !strings.HasSuffix(name, ".yaml") {
			continue
		}
		id := strings.TrimSuffix(name, ".yaml")
		if id == "" {
			return fmt.Errorf("plugin config file %q has empty id", name)
		}
		path := filepath.Join(dir, name)
		data, err := os.ReadFile(path)
		if err != nil {
			return fmt.Errorf("read plugin config %q: %w", path, err)
		}
		root, err := parseRoot(data, path)
		if err != nil {
			return err
		}
		node := *root
		if err := validatePluginNode(id, node); err != nil {
			return fmt.Errorf("%s: %w", path, err)
		}
		cfg.External[id] = node
	}
	return nil
}
