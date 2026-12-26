package onebot

import (
	"log/slog"

	"icarosu/internal/plugins/adapter/onebot/internal/qq"
	"icarosu/internal/sdk"
)

// Plugin 把 Adapter 包装成 sdk.Plugin + sdk.AdapterProvider。
type Plugin struct {
	adapter *Adapter
}

// NewClient 创建 OneBot v11 正向 WebSocket 客户端。
func NewClient(url, token string, logger *slog.Logger) Client {
	return qq.NewClient(url, token, logger)
}

func NewPlugin(client Client, logger *slog.Logger) sdk.Plugin {
	return NewPluginWithAdmins(client, nil, logger)
}

func NewPluginWithAdmins(client Client, adminIDs []int64, logger *slog.Logger) sdk.Plugin {
	return &Plugin{adapter: NewWithAdmins(client, adminIDs, logger)}
}

func (p *Plugin) ID() string { return "adapter.onebot" }

func (p *Plugin) Adapter() sdk.Adapter { return p.adapter }

var _ sdk.Plugin = (*Plugin)(nil)
var _ sdk.AdapterProvider = (*Plugin)(nil)
