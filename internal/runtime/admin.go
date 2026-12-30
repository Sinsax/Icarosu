package runtime

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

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
	working  sdk.WorkingSetProvider
	emotion  sdk.EmotionProvider
}

// bindCognitiveProviders 在标准包装配完成后绑定唯一的工作区/情绪 Provider。
// 这里只持有接口，不依赖具体插件类型；Kernel 在注册阶段仍会执行单例检查。
func (v *adminView) bindCognitiveProviders(plugins []sdk.Plugin) {
	for _, plugin := range plugins {
		if v.working == nil {
			if provider, ok := plugin.(sdk.WorkingSetProvider); ok {
				v.working = provider
			}
		}
		if v.emotion == nil {
			if provider, ok := plugin.(sdk.EmotionProvider); ok {
				v.emotion = provider
			}
		}
	}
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
	if v.kernel != nil {
		for k, val := range v.kernel.Metrics() {
			metrics[k] = val
		}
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
	if v.kernel != nil {
		addCognitionPluginMetrics(metrics, v.kernel.ModuleReports(context.Background()))
	}
	if v.store != nil {
		if auditMetrics, err := v.store.CognitiveAuditMetrics(); err == nil {
			for key, value := range auditMetrics {
				metrics[key] = value
			}
		}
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

func (v *adminView) WorkingSet(ctx context.Context, convID sdk.ConversationID) (sdk.WorkingSet, error) {
	if v.working == nil || v.store == nil {
		return sdk.WorkingSet{}, errWorkingSetUnavailable
	}
	convID = sdk.ConversationID(strings.TrimSpace(string(convID)))
	if convID == "" {
		return sdk.WorkingSet{}, errConversationIDRequired
	}
	if ctx != nil && ctx.Err() != nil {
		return sdk.WorkingSet{}, ctx.Err()
	}
	if readOnly, ok := v.working.(sdk.WorkingSetReadOnlyView); ok {
		return readOnly.WorkingSetReadOnly(ctx, convID)
	}
	return v.working.WorkingSet(ctx, convID)
}

func (v *adminView) Emotion(ctx context.Context, convID sdk.ConversationID) (sdk.EmotionState, error) {
	if v.emotion == nil {
		return sdk.EmotionState{}, errEmotionUnavailable
	}
	convID = sdk.ConversationID(strings.TrimSpace(string(convID)))
	if convID == "" {
		return sdk.EmotionState{}, errConversationIDRequired
	}
	if ctx != nil && ctx.Err() != nil {
		return sdk.EmotionState{}, ctx.Err()
	}
	return v.emotion.Emotion(ctx, convID)
}

func (v *adminView) Learning(ctx context.Context, scope, status string, limit int) ([]sdk.LearningItem, error) {
	if v.store == nil {
		return nil, errCognitiveStoreUnavailable
	}
	if ctx != nil && ctx.Err() != nil {
		return nil, ctx.Err()
	}
	scope = strings.TrimSpace(scope)
	status = strings.ToLower(strings.TrimSpace(status))
	if status != "" && !store.ValidLearningStatus(status) {
		return nil, fmt.Errorf("invalid learning status %q", status)
	}
	if limit <= 0 {
		limit = 50
	}
	if limit > 200 {
		limit = 200
	}
	records, err := v.store.ListLearningItemsForReview(scope, status, limit)
	if err != nil {
		return nil, err
	}
	items := make([]sdk.LearningItem, 0, len(records))
	for _, record := range records {
		items = append(items, sdk.LearningItem{
			ID:               record.ID,
			Scope:            record.Scope,
			Kind:             record.Kind,
			Title:            record.Title,
			Content:          record.Content,
			Trigger:          record.Trigger,
			ToolHints:        append([]string(nil), record.ToolHints...),
			Tags:             append([]string(nil), record.Tags...),
			Confidence:       record.Confidence,
			Status:           record.Status,
			UseCount:         record.UseCount,
			SuccessCount:     record.SuccessCount,
			FailureCount:     record.FailureCount,
			LastUsedAt:       record.LastUsedAt,
			CreatedAt:        record.CreatedAt,
			Frozen:           record.Frozen,
			SupersedesID:     record.SupersedesID,
			SourceEventID:    record.SourceEventID,
			SourceMessageSeq: record.SourceMessageSeq,
			WriteSource:      record.WriteSource,
			ObservedAt:       record.ObservedAt,
			UpdatedAt:        record.UpdatedAt,
		})
	}
	return items, nil
}

func (v *adminView) RecallMemories(ctx context.Context, scope, query, kind string, limit int) ([]sdk.MemoryItem, error) {
	return v.RecallMemoriesFiltered(ctx, sdk.MemoryRecallFilter{
		Scope: scope,
		Query: query,
		Kind:  kind,
		Limit: limit,
	})
}

// RecallMemoriesFiltered 供管理/调试查询使用：scope 为空时跨会话，status 为空时
// 不限制生命周期状态；回合内 memory_recall 仍由插件强制 scope 与 active 默认值。
func (v *adminView) RecallMemoriesFiltered(ctx context.Context, filter sdk.MemoryRecallFilter) ([]sdk.MemoryItem, error) {
	if v.store == nil {
		return nil, errCognitiveStoreUnavailable
	}
	if ctx != nil && ctx.Err() != nil {
		return nil, ctx.Err()
	}
	limit := filter.Limit
	if limit <= 0 {
		limit = 10
	}
	if limit > 100 {
		limit = 100
	}
	result, err := v.store.SearchMemoryItems(store.MemorySearchOptions{
		Scope:  strings.TrimSpace(filter.Scope),
		Query:  strings.TrimSpace(filter.Query),
		Kind:   strings.TrimSpace(filter.Kind),
		Status: strings.TrimSpace(filter.Status),
		Since:  filter.Since,
		Until:  filter.Until,
		Limit:  limit,
	})
	if err != nil {
		return nil, err
	}
	items := make([]sdk.MemoryItem, 0, len(result.Items))
	for _, record := range result.Items {
		items = append(items, sdk.MemoryItem{
			ID:                record.ID,
			Scope:             record.Scope,
			Kind:              record.Kind,
			Content:           record.Content,
			Tags:              append([]string(nil), record.Tags...),
			Source:            record.Source,
			Confidence:        record.Confidence,
			Strength:          record.Strength,
			UseCount:          record.UseCount,
			SuccessCount:      record.SuccessCount,
			FailureCount:      record.FailureCount,
			EmotionalSalience: record.EmotionalSalience,
			LastUsedAt:        record.LastUsedAt,
			CreatedAt:         record.CreatedAt,
			Status:            record.Status,
			SourceEventID:     record.SourceEventID,
			SourceMessageSeq:  record.SourceMessageSeq,
			WriteSource:       record.WriteSource,
			ObservedAt:        record.ObservedAt,
			UpdatedAt:         record.UpdatedAt,
			Score:             record.Score,
			Snippet:           record.Snippet,
			Frozen:            record.Frozen,
			SupersedesID:      record.SupersedesID,
		})
	}
	return items, nil
}

// CorrectMemory / ForgetMemory / RestoreMemory 委托 store 在单事务内完成业务变更与脱敏审计。
func (v *adminView) CorrectMemory(ctx context.Context, req sdk.MemoryGovernanceRequest) (sdk.CognitiveMutationResult, error) {
	if v.store == nil {
		return sdk.CognitiveMutationResult{}, errCognitiveStoreUnavailable
	}
	if ctx != nil && ctx.Err() != nil {
		return sdk.CognitiveMutationResult{}, ctx.Err()
	}
	return v.store.CorrectMemory(req)
}

func (v *adminView) ForgetMemory(ctx context.Context, req sdk.MemoryTargetRequest) (sdk.CognitiveMutationResult, error) {
	if v.store == nil {
		return sdk.CognitiveMutationResult{}, errCognitiveStoreUnavailable
	}
	if ctx != nil && ctx.Err() != nil {
		return sdk.CognitiveMutationResult{}, ctx.Err()
	}
	return v.store.ForgetMemory(req)
}

func (v *adminView) RestoreMemory(ctx context.Context, req sdk.MemoryTargetRequest) (sdk.CognitiveMutationResult, error) {
	if v.store == nil {
		return sdk.CognitiveMutationResult{}, errCognitiveStoreUnavailable
	}
	if ctx != nil && ctx.Err() != nil {
		return sdk.CognitiveMutationResult{}, ctx.Err()
	}
	return v.store.RestoreMemory(req)
}

func (v *adminView) CorrectLearning(ctx context.Context, req sdk.LearningCorrectionRequest) (sdk.CognitiveMutationResult, error) {
	if v.store == nil {
		return sdk.CognitiveMutationResult{}, errCognitiveStoreUnavailable
	}
	if ctx != nil && ctx.Err() != nil {
		return sdk.CognitiveMutationResult{}, ctx.Err()
	}
	return v.store.CorrectLearning(req)
}

func (v *adminView) ListCognitiveAudits(ctx context.Context, filter sdk.CognitiveAuditFilter) ([]sdk.CognitiveAudit, error) {
	if v.store == nil {
		return nil, errCognitiveStoreUnavailable
	}
	if ctx != nil && ctx.Err() != nil {
		return nil, ctx.Err()
	}
	return v.store.ListCognitiveAudits(filter)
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
var _ sdk.CognitiveView = (*adminView)(nil)
var _ sdk.MemoryRecallView = (*adminView)(nil)
var _ sdk.MemoryRecallFilterView = (*adminView)(nil)
var _ sdk.MemoryGovernance = (*adminView)(nil)
var _ sdk.LearningGovernance = (*adminView)(nil)
var _ sdk.CognitiveAuditView = (*adminView)(nil)
var _ sdk.DiagnosticView = (*adminView)(nil)
