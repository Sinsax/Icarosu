package runtime

import (
	"context"
	"fmt"
	"log/slog"
	"strings"
	"sync"

	"icarosu/internal/config"
	"icarosu/internal/plugins/adapter/onebot"
	"icarosu/internal/sdk"
)

// adapterManager 实现 sdk.AdapterController，管理运行时装配的适配器。
type adapterManager struct {
	mu         sync.Mutex
	configPath string
	logger     *slog.Logger
	onebot     *onebot.Plugin
}

func newAdapterManager(configPath string, log *slog.Logger, ob *onebot.Plugin) *adapterManager {
	return &adapterManager{configPath: configPath, logger: log, onebot: ob}
}

func (m *adapterManager) AdapterStatuses() []sdk.AdapterStatus {
	if m == nil || m.onebot == nil {
		return []sdk.AdapterStatus{}
	}
	return []sdk.AdapterStatus{m.onebot.Status()}
}

func (m *adapterManager) StartAdapter(ctx context.Context, id string) error {
	if m == nil || m.onebot == nil || id != "onebot" {
		return fmt.Errorf("unknown adapter %q", id)
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if err := m.onebot.StartAdapter(ctx); err != nil {
		return err
	}
	return m.persistLocked(m.onebot.Config())
}

func (m *adapterManager) StopAdapter(ctx context.Context, id string) error {
	if m == nil || m.onebot == nil || id != "onebot" {
		return fmt.Errorf("unknown adapter %q", id)
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if err := m.onebot.StopAdapter(ctx); err != nil {
		return err
	}
	return m.persistLocked(m.onebot.Config())
}

func (m *adapterManager) RestartAdapter(ctx context.Context, id string) error {
	if m == nil || m.onebot == nil || id != "onebot" {
		return fmt.Errorf("unknown adapter %q", id)
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if err := m.onebot.RestartAdapter(ctx); err != nil {
		return err
	}
	return m.persistLocked(m.onebot.Config())
}

func (m *adapterManager) UpdateAdapterConfig(ctx context.Context, id string, patch map[string]any) (sdk.AdapterStatus, error) {
	if m == nil || m.onebot == nil || id != "onebot" {
		return sdk.AdapterStatus{}, fmt.Errorf("unknown adapter %q", id)
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	cfg := m.onebot.Config()
	next, err := applyOneBotPatch(cfg, patch)
	if err != nil {
		return m.onebot.Status(), err
	}
	if err := m.onebot.ApplyConfig(next); err != nil {
		return m.onebot.Status(), err
	}
	if err := m.persistLocked(next); err != nil {
		return m.onebot.Status(), err
	}
	return m.onebot.Status(), nil
}

func (m *adapterManager) persistLocked(cfg onebot.Config) error {
	if m.configPath == "" {
		m.logger.Warn("config path is not set; adapter config changes are only in memory")
		return nil
	}
	if err := config.UpdatePluginConfig(m.configPath, "adapter.onebot", cfg); err != nil {
		m.logger.Warn("persist adapter config failed", "path", m.configPath, "error", err)
		return err
	}
	m.logger.Info("adapter config persisted", "path", m.configPath)
	return nil
}

func applyOneBotPatch(cfg onebot.Config, patch map[string]any) (onebot.Config, error) {
	for key, value := range patch {
		switch key {
		case "enabled":
			b, ok := value.(bool)
			if !ok {
				return cfg, fmt.Errorf("enabled must be a boolean")
			}
			cfg.Enabled = b
		case "ws_url":
			s, ok := value.(string)
			if !ok {
				return cfg, fmt.Errorf("ws_url must be a string")
			}
			s = strings.TrimSpace(s)
			if s == "" {
				return cfg, fmt.Errorf("ws_url must not be empty")
			}
			cfg.WSURL = s
		case "access_token":
			s, ok := value.(string)
			if !ok {
				return cfg, fmt.Errorf("access_token must be a string")
			}
			if s != "***" {
				cfg.AccessToken = strings.TrimSpace(s)
			}
		case "admin_ids":
			ids, err := parseAdminIDs(value)
			if err != nil {
				return cfg, err
			}
			cfg.AdminIDs = ids
		}
	}
	return cfg, nil
}

func parseAdminIDs(value any) ([]int64, error) {
	if value == nil {
		return []int64{}, nil
	}
	switch v := value.(type) {
	case []int64:
		return append([]int64(nil), v...), nil
	case []any:
		out := make([]int64, 0, len(v))
		for _, item := range v {
			id, err := parseIDValue(item)
			if err != nil {
				return nil, err
			}
			out = append(out, id)
		}
		return out, nil
	default:
		return nil, fmt.Errorf("admin_ids must be an array of integers")
	}
}

func parseIDValue(value any) (int64, error) {
	switch v := value.(type) {
	case float64:
		if v != float64(int64(v)) {
			return 0, fmt.Errorf("admin_ids must contain integers")
		}
		return int64(v), nil
	case int:
		return int64(v), nil
	case int64:
		return v, nil
	case string:
		var id int64
		if _, err := fmt.Sscanf(strings.TrimSpace(v), "%d", &id); err != nil {
			return 0, fmt.Errorf("invalid admin id %q", v)
		}
		return id, nil
	default:
		return 0, fmt.Errorf("admin_ids must contain integers")
	}
}
