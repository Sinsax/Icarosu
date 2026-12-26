package runtime

import (
	"context"
	"encoding/json"

	"icarosu/internal/kernel"
	"icarosu/internal/llm"
	"icarosu/internal/logger"
	"icarosu/internal/meme"
	"icarosu/internal/sdk"
	"icarosu/internal/store"
	"icarosu/internal/vlm"
)

// adminView 把内核、服务、适配器与日志统一暴露给 WebUI/Admin 插件。
type adminView struct {
	kernel   *kernel.Kernel
	llm      *llm.Client
	vlm      *vlm.Client
	store    *store.Store
	memes    *meme.Store
	logs     *logger.Buffer
	adapters *adapterManager
}

func (v *adminView) PluginStatuses() []sdk.PluginStatus { return v.kernel.PluginStatuses() }
func (v *adminView) PluginManual(id string) (string, bool) {
	return v.kernel.PluginManual(id)
}
func (v *adminView) ToolManual(name string) (string, bool) { return v.kernel.ToolManual(name) }
func (v *adminView) ToolSchema(name string) (json.RawMessage, bool) {
	return v.kernel.ToolSchema(name)
}
func (v *adminView) Health(ctx context.Context) sdk.Health { return v.kernel.Health(ctx) }
func (v *adminView) RecentTraces(limit int) []sdk.Trace    { return v.kernel.RecentTraces(limit) }

func (v *adminView) Metrics() map[string]int64 {
	metrics := map[string]int64{}
	for k, val := range v.kernel.Metrics() {
		metrics[k] = val
	}
	if v.llm != nil {
		stats := v.llm.Stats()
		metrics["llm_requests_total"] = stats.Requests
		metrics["llm_tokens_total"] = stats.Tokens
		metrics["llm_errors_total"] = stats.Errors
	}
	if v.vlm != nil {
		report := v.vlm.Report(context.Background())
		metrics["vlm_requests_total"] = report.Counters["requests_total"]
		metrics["vlm_errors_total"] = report.Counters["errors_total"]
	}
	return metrics
}

func (v *adminView) ModuleReports(ctx context.Context) []sdk.ModuleReport {
	reports := v.kernel.ModuleReports(ctx)
	if v.llm != nil {
		reports = append(reports, v.llm.Report(ctx))
	}
	if v.vlm != nil {
		reports = append(reports, v.vlm.Report(ctx))
	}
	if v.store != nil {
		reports = append(reports, v.store.Report(ctx))
	}
	if v.memes != nil {
		reports = append(reports, v.memes.Report(ctx))
	}
	return reports
}

func (v *adminView) RecentLogs(filter sdk.LogFilter) []sdk.LogEntry {
	if v.logs == nil {
		return []sdk.LogEntry{}
	}
	entries := v.logs.RecentEntries(filter.Limit, filter.Level, filter.Module, filter.Search)
	out := make([]sdk.LogEntry, 0, len(entries))
	for _, e := range entries {
		out = append(out, sdk.LogEntry{
			Time:    e.Time,
			Level:   e.Level,
			Module:  e.Module,
			Message: e.Message,
			Line:    e.Line,
			Fields:  e.Fields,
		})
	}
	return out
}

func (v *adminView) AdapterStatuses() []sdk.AdapterStatus {
	if v.adapters == nil {
		return []sdk.AdapterStatus{}
	}
	return v.adapters.AdapterStatuses()
}

func (v *adminView) StartAdapter(ctx context.Context, id string) error {
	if v.adapters == nil {
		return errNoAdapterController
	}
	return v.adapters.StartAdapter(ctx, id)
}

func (v *adminView) StopAdapter(ctx context.Context, id string) error {
	if v.adapters == nil {
		return errNoAdapterController
	}
	return v.adapters.StopAdapter(ctx, id)
}

func (v *adminView) RestartAdapter(ctx context.Context, id string) error {
	if v.adapters == nil {
		return errNoAdapterController
	}
	return v.adapters.RestartAdapter(ctx, id)
}

func (v *adminView) UpdateAdapterConfig(ctx context.Context, id string, patch map[string]any) (sdk.AdapterStatus, error) {
	if v.adapters == nil {
		return sdk.AdapterStatus{}, errNoAdapterController
	}
	return v.adapters.UpdateAdapterConfig(ctx, id, patch)
}

var _ sdk.AdminView = (*adminView)(nil)
var _ sdk.ModuleView = (*adminView)(nil)
var _ sdk.LogSource = (*adminView)(nil)
var _ sdk.AdapterController = (*adminView)(nil)
