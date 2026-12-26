package config

import (
	"strings"

	"gopkg.in/yaml.v3"
)

const redactedValue = "***"

// Redacted 返回脱敏后的配置副本，不修改原配置。
func (c *Config) Redacted() *Config {
	if c == nil {
		return nil
	}
	out := *c
	out.LLM = c.LLM
	if out.LLM.APIKey != "" {
		out.LLM.APIKey = redactedValue
	}
	out.VLM = c.VLM
	if out.VLM.APIKey != "" {
		out.VLM.APIKey = redactedValue
	}
	if c.Providers != nil {
		out.Providers = make(map[string]ProviderConfig, len(c.Providers))
		for name, p := range c.Providers {
			cp := p
			if cp.APIKey != "" {
				cp.APIKey = redactedValue
			}
			if p.Models != nil {
				cp.Models = append([]ProviderModel(nil), p.Models...)
			}
			out.Providers[name] = cp
		}
	}
	if c.Plugins != nil {
		out.Plugins = make(map[string]yaml.Node, len(c.Plugins))
		for id, node := range c.Plugins {
			out.Plugins[id] = redactNode(node)
		}
	}
	if c.External != nil {
		out.External = make(map[string]yaml.Node, len(c.External))
		for id, node := range c.External {
			out.External[id] = redactNode(node)
		}
	}
	return &out
}

func isSensitiveKey(key string) bool {
	normalized := strings.ToLower(strings.ReplaceAll(strings.ReplaceAll(strings.TrimSpace(key), "_", ""), "-", ""))
	switch normalized {
	case "apikey", "accesstoken", "token", "secret", "password", "passwd", "privatekey", "clientsecret":
		return true
	default:
		return false
	}
}

func redactNode(node yaml.Node) yaml.Node {
	out := node
	switch node.Kind {
	case yaml.AliasNode:
		if node.Alias != nil {
			alias := redactNode(*node.Alias)
			out.Alias = &alias
		}
	case yaml.MappingNode:
		out.Content = make([]*yaml.Node, len(node.Content))
		for i := 0; i < len(node.Content); i += 2 {
			key := redactNode(*node.Content[i])
			value := redactNode(*node.Content[i+1])
			if key.Kind == yaml.ScalarNode && isSensitiveKey(key.Value) && value.Kind == yaml.ScalarNode && value.Value != "" {
				value.Value = redactedValue
				value.Tag = "!!str"
				value.Style = 0
			}
			out.Content[i] = &key
			out.Content[i+1] = &value
		}
	case yaml.SequenceNode:
		out.Content = make([]*yaml.Node, len(node.Content))
		for i, child := range node.Content {
			c := redactNode(*child)
			out.Content[i] = &c
		}
	}
	return out
}
