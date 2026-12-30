package sdk

import (
	"context"
	"time"
)

// DiagnosticRequest 选择脱敏诊断快照的会话与审计截断上限。零值表示使用最近全局 Trace。
type DiagnosticRequest struct {
	ConversationID ConversationID
	AuditLimit     int
}

// DiagnosticTrace 是 Trace 中适合脱敏导出的诊断子集。所有原始会话/操作者标识均已替换
// 为不可逆短引用，不包含消息正文、工具输出、模型请求、日志正文或凭证。
type DiagnosticTrace struct {
	TurnRef         string
	ConversationRef string
	ActorRef        string
	Decision        DecisionKind
	DecisionReason  string
	StartedAt       time.Time
	LatencyMS       int64
	Tier            string

	WorkingSummaryTokens int
	WorkingRecentTokens  int

	Summary       *SummaryHealth
	Attention     *TraceAttention
	MemoryRecall  *TraceMemoryRecall
	ToolSelection *TraceToolSelection

	RecalledMemoryIDs []string
	ToolCount         int
	LLMCount          int
	ActionCount       int
	ErrorCount        int
}

// DiagnosticSnapshot 是只读、默认脱敏的认知诊断包。Omitted 声明被主动剔除的类别，
// Missing 声明本次无法取得的诊断段，Truncated 表示文本字段发生过安全截断。
type DiagnosticSnapshot struct {
	GeneratedAt     time.Time
	ScopeRef        string
	HealthStatus    string
	Metrics         map[string]int64
	Summary         *SummaryHealth
	LatestTrace     *DiagnosticTrace
	Audits          []CognitiveAudit
	AuditsTruncated bool

	Omitted   []string
	Missing   []string
	Truncated bool
}

// DiagnosticView 是只读脱敏诊断快照的可选接口。
type DiagnosticView interface {
	DiagnosticSnapshot(ctx context.Context, req DiagnosticRequest) (DiagnosticSnapshot, error)
}

// SummaryHealthView 是只读摘要健康度查询；返回方不得触发摘要 LLM、归档或持久化写入。
type SummaryHealthView interface {
	SummaryHealth(ctx context.Context, convID ConversationID) (*SummaryHealth, error)
}

// WorkingSetReadOnlyView 是可选的只读工作区接口：它重建/返回 WorkingSet 投影，
// 但不得触发摘要任务、LLM、归档或任何持久化写入。内核回合仍可使用 WorkingSetProvider。
type WorkingSetReadOnlyView interface {
	WorkingSetReadOnly(ctx context.Context, convID ConversationID) (WorkingSet, error)
}
