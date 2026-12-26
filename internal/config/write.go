package config

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"

	"gopkg.in/yaml.v3"
)

// UpdatePluginConfig 将 plugins.<id> 的配置写回 core.yaml。
// 只修改目标插件段，保留其他配置、注释与键顺序；写入使用临时文件 + rename。
func UpdatePluginConfig(path, id string, value any) error {
	if path == "" {
		return fmt.Errorf("config path is empty")
	}
	if id == "" {
		return fmt.Errorf("plugin id is empty")
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return fmt.Errorf("read config %q: %w", path, err)
	}
	var doc yaml.Node
	if err := yaml.Unmarshal(data, &doc); err != nil {
		return fmt.Errorf("parse config %q: %w", path, err)
	}
	if len(doc.Content) == 0 || doc.Content[0].Kind != yaml.MappingNode {
		return fmt.Errorf("config %q root must be a mapping", path)
	}
	root := doc.Content[0]

	newNode, err := valueToNode(value)
	if err != nil {
		return fmt.Errorf("encode plugin %q config: %w", id, err)
	}

	pluginsNode := findMappingValue(root, "plugins")
	if pluginsNode == nil {
		pluginsNode = &yaml.Node{Kind: yaml.MappingNode, Tag: "!!map"}
		root.Content = append(root.Content,
			&yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: "plugins"},
			pluginsNode,
		)
	}
	if pluginsNode.Kind != yaml.MappingNode {
		return fmt.Errorf("plugins section must be a mapping")
	}

	replaced := false
	for i := 0; i+1 < len(pluginsNode.Content); i += 2 {
		if pluginsNode.Content[i].Value == id {
			pluginsNode.Content[i+1] = newNode
			replaced = true
			break
		}
	}
	if !replaced {
		pluginsNode.Content = append(pluginsNode.Content,
			&yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: id},
			newNode,
		)
	}

	out, err := yaml.Marshal(&doc)
	if err != nil {
		return fmt.Errorf("marshal config %q: %w", path, err)
	}
	return writeAtomic(path, out)
}

func valueToNode(value any) (*yaml.Node, error) {
	// 先编码为 JSON（复用插件的 json tag），再按 YAML 解析为节点，
	// 这样整数（如 QQ 号）不会经过 float64 丢失精度或变成科学计数法。
	data, err := json.Marshal(value)
	if err != nil {
		return nil, err
	}
	var doc yaml.Node
	if err := yaml.Unmarshal(data, &doc); err != nil {
		return nil, err
	}
	if len(doc.Content) == 0 {
		return &yaml.Node{Kind: yaml.MappingNode, Tag: "!!map"}, nil
	}
	node := doc.Content[0]
	if node.Kind == yaml.DocumentNode && len(node.Content) > 0 {
		node = node.Content[0]
	}
	normalizeNodeStyle(node)
	return node, nil
}

// normalizeNodeStyle 让 JSON 解析出的节点以块状 YAML 输出，并去掉键/字符串的多余引号，
// 便于阅读与手工编辑。
func normalizeNodeStyle(n *yaml.Node) {
	if n == nil {
		return
	}
	n.Style &^= yaml.FlowStyle
	if n.Kind == yaml.ScalarNode && n.Style == yaml.DoubleQuotedStyle {
		n.Style = 0
	}
	for _, child := range n.Content {
		normalizeNodeStyle(child)
	}
}

func writeAtomic(path string, data []byte) error {
	dir := filepath.Dir(path)
	tmp, err := os.CreateTemp(dir, ".core-*.yaml")
	if err != nil {
		return fmt.Errorf("create temp config: %w", err)
	}
	tmpName := tmp.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(tmpName)
		}
	}()
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("write temp config: %w", err)
	}
	if err := tmp.Chmod(0o600); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("chmod temp config: %w", err)
	}
	if err := tmp.Close(); err != nil {
		return fmt.Errorf("close temp config: %w", err)
	}
	if err := os.Rename(tmpName, path); err != nil {
		return fmt.Errorf("replace config %q: %w", path, err)
	}
	cleanup = false
	return nil
}
