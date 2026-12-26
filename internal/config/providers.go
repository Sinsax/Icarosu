package config

import (
	"fmt"
	"strings"
)

func providerHasModel(p ProviderConfig, model, kind string) bool {
	for _, m := range p.Models {
		if m.Name == model && m.Kind == kind {
			return true
		}
	}
	return false
}

func resolveProvider(kind, providerName, model string, providers map[string]ProviderConfig) (string, string, error) {
	if providerName == "" {
		return "", "", fmt.Errorf("%s.provider must not be empty", kind)
	}
	p, ok := providers[providerName]
	if !ok {
		return "", "", fmt.Errorf("%s.provider %q is not defined in providers", kind, providerName)
	}
	if strings.TrimSpace(p.BaseURL) == "" {
		return "", "", fmt.Errorf("provider %q base_url must not be empty", providerName)
	}
	if model == "" {
		return "", "", fmt.Errorf("%s.model must not be empty", kind)
	}
	if len(p.Models) > 0 && !providerHasModel(p, model, kind) {
		return "", "", fmt.Errorf("provider %q does not list %s model %q (kind %q)", providerName, kind, model, kind)
	}
	return p.BaseURL, p.APIKey, nil
}

func validateLLM(cfg LLMConfig, providers map[string]ProviderConfig) error {
	if cfg.Provider == "" {
		return fmt.Errorf("llm.provider must not be empty")
	}
	if cfg.Model == "" {
		return fmt.Errorf("llm.model must not be empty")
	}
	if cfg.BaseURL == "" {
		return fmt.Errorf("llm.base_url is empty: provider %q is not resolved", cfg.Provider)
	}
	if cfg.MaxTokens <= 0 {
		return fmt.Errorf("llm.max_tokens must be > 0")
	}
	if cfg.TimeoutSeconds <= 0 {
		return fmt.Errorf("llm.timeout_seconds must be > 0")
	}
	if cfg.Temperature < 0 {
		return fmt.Errorf("llm.temperature must be >= 0")
	}
	if providers != nil {
		if _, ok := providers[cfg.Provider]; !ok {
			return fmt.Errorf("llm.provider %q is not defined in providers", cfg.Provider)
		}
		if _, _, err := resolveProvider("llm", cfg.Provider, cfg.Model, providers); err != nil {
			return err
		}
	}
	return nil
}

func validateVLM(cfg VLMConfig, providers map[string]ProviderConfig) error {
	if cfg.Provider == "" && cfg.Model == "" && cfg.BaseURL == "" {
		return nil // 未配置 VLM：关闭图片理解
	}
	if cfg.Provider == "" {
		return fmt.Errorf("vlm.provider must not be empty when vlm is configured")
	}
	if cfg.Model == "" {
		return fmt.Errorf("vlm.model must not be empty")
	}
	if cfg.BaseURL == "" {
		return fmt.Errorf("vlm.base_url is empty: provider %q is not resolved", cfg.Provider)
	}
	if cfg.TimeoutSeconds <= 0 {
		return fmt.Errorf("vlm.timeout_seconds must be > 0")
	}
	if providers != nil {
		if _, ok := providers[cfg.Provider]; !ok {
			return fmt.Errorf("vlm.provider %q is not defined in providers", cfg.Provider)
		}
		if _, _, err := resolveProvider("vlm", cfg.Provider, cfg.Model, providers); err != nil {
			return err
		}
	}
	return nil
}
