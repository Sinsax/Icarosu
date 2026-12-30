package tiered

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"log/slog"
	"math"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"icarosu/internal/observe"
	"icarosu/internal/sdk"
	"icarosu/internal/store"
)

// Store 是 memory.tiered 依赖的最小持久化接口。该接口由 internal/store.Store 实现。
type Store interface {
	AppendConversationMessage(msg store.ConversationMessageRecord) (int64, error)
	ListConversationMessagesAfter(conversationID string, afterSeq uint64, limit int) ([]store.ConversationMessageRecord, error)
	ListConversationMessages(conversationID string) ([]store.ConversationMessageRecord, error)
	DeleteConversationMessagesUpTo(conversationID string, uptoSeq uint64) (int64, error)
	FindConversationMessageSeq(conversationID, eventID, role string) (int, error)
	GetConversationState(conversationID string) (store.ConversationStateRecord, error)
	SaveConversationState(state store.ConversationStateRecord) error

	SaveMemoryItem(store.MemoryItemRecord) (string, error)
	SearchMemoryItems(opts store.MemorySearchOptions) (store.MemorySearchResult, error)
	ListAllMemoryItems(scope string) ([]store.MemoryItemRecord, error)
	RecordMemoryFeedback(id string, success bool, strengthDelta, salienceDelta float64) error

	RecordToolUsage(scope, tool string, success bool, at time.Time) error
	ListToolUsage(scope string, limit int) ([]store.ToolUsageRecord, error)
}

type auditedMemoryWriter interface {
	SaveMemoryItemAudited(store.MemoryItemRecord, sdk.CognitiveAuditOptions) (string, sdk.CognitiveMutationResult, error)
}

// Profile 描述一种聊天模式下的短期工作区水位。消息数与 token 数两套水位同时生效。
type Profile struct {
	RecentMax             int `json:"recent_max"`
	RecentTokens          int `json:"recent_tokens"`
	CompressAfterMessages int `json:"compress_after_messages"`
	CompressAfterTokens   int `json:"compress_after_tokens"`
	SummaryTokens         int `json:"summary_tokens"`
	PendingMax            int `json:"pending_max"`
}

// LongTermConfig 控制原始归档与显式召回预算。LongTerm 默认不自动注入上下文。
type LongTermConfig struct {
	SaveAll            bool `json:"save_all"`
	RecallLimit        int  `json:"recall_limit"`
	RecallBudgetTokens int  `json:"recall_budget_tokens"`
}

// HotConfig 控制热记忆和热工具的工作区上限，以及无活动 TTL。
type HotConfig struct {
	MaxMemories    int `json:"max_memories"`
	MaxTools       int `json:"max_tools"`
	MaxSkills      int `json:"max_skills"`
	MaxExpressions int `json:"max_expressions"`
	TTLMinutes     int `json:"ttl_minutes"`
}

// Config 控制分组/私聊 profile、长期归档和热缓存。
type Config struct {
	Profiles map[string]Profile `json:"profiles"`
	LongTerm LongTermConfig     `json:"longterm"`
	Hot      HotConfig          `json:"hot"`

	// initialized 区分“零值配置交给 New 补默认值”与“DefaultConfig 后显式关闭 save_all”。
	// json.Unmarshal 会保留该未导出字段，因而 runtime 解码配置后仍能识别显式 false。
	initialized bool
}

// DefaultConfig 返回 memory.tiered 的默认配置。
func DefaultConfig() Config {
	return Config{
		Profiles: map[string]Profile{
			"group": {
				RecentMax:             20,
				RecentTokens:          1200,
				CompressAfterMessages: 40,
				CompressAfterTokens:   1600,
				SummaryTokens:         400,
				PendingMax:            80,
			},
			"private": {
				RecentMax:             30,
				RecentTokens:          1600,
				CompressAfterMessages: 60,
				CompressAfterTokens:   2400,
				SummaryTokens:         400,
				PendingMax:            80,
			},
		},
		LongTerm: LongTermConfig{
			SaveAll:            true,
			RecallLimit:        5,
			RecallBudgetTokens: 600,
		},
		Hot: HotConfig{
			MaxMemories:    8,
			MaxTools:       6,
			MaxSkills:      4,
			MaxExpressions: 6,
			TTLMinutes:     30,
		},
		initialized: true,
	}
}

func normalizeConfig(cfg Config) Config {
	def := DefaultConfig()
	provided := cfg.initialized
	if !provided {
		// 旧调用方常用 Config{...} 做局部覆盖；未显式构造 DefaultConfig 时视为默认配置，
		// 避免零值导致所有窗口和水位被关闭。
		cfg = def
	} else {
		if cfg.Profiles == nil {
			cfg.Profiles = def.Profiles
		}
		if cfg.LongTerm.RecallLimit <= 0 {
			cfg.LongTerm.RecallLimit = def.LongTerm.RecallLimit
		}
		if cfg.LongTerm.RecallBudgetTokens <= 0 {
			cfg.LongTerm.RecallBudgetTokens = def.LongTerm.RecallBudgetTokens
		}
		if cfg.Hot.MaxMemories <= 0 {
			cfg.Hot.MaxMemories = def.Hot.MaxMemories
		}
		if cfg.Hot.MaxTools <= 0 {
			cfg.Hot.MaxTools = def.Hot.MaxTools
		}
		if cfg.Hot.MaxSkills <= 0 {
			cfg.Hot.MaxSkills = def.Hot.MaxSkills
		}
		if cfg.Hot.MaxExpressions <= 0 {
			cfg.Hot.MaxExpressions = def.Hot.MaxExpressions
		}
		if cfg.Hot.TTLMinutes <= 0 {
			cfg.Hot.TTLMinutes = def.Hot.TTLMinutes
		}
	}

	profiles := make(map[string]Profile, len(cfg.Profiles)+2)
	for name, prof := range cfg.Profiles {
		base := def.Profiles["group"]
		if name == "private" || name == "local" {
			base = def.Profiles["private"]
		}
		profiles[name] = fillProfile(prof, base)
	}
	for _, name := range []string{"group", "private"} {
		if _, ok := profiles[name]; !ok {
			profiles[name] = def.Profiles[name]
		}
	}
	cfg.Profiles = profiles
	cfg.initialized = true
	return cfg
}

func fillProfile(in, base Profile) Profile {
	if in.RecentMax <= 0 {
		in.RecentMax = base.RecentMax
	}
	if in.RecentTokens <= 0 {
		in.RecentTokens = base.RecentTokens
	}
	if in.CompressAfterMessages <= 0 {
		in.CompressAfterMessages = base.CompressAfterMessages
	}
	if in.CompressAfterTokens <= 0 {
		in.CompressAfterTokens = base.CompressAfterTokens
	}
	if in.SummaryTokens <= 0 {
		in.SummaryTokens = base.SummaryTokens
	}
	if in.PendingMax <= 0 {
		in.PendingMax = base.PendingMax
	}
	return in
}

type entry struct {
	// seq 是会话内的状态顺序，只用于内存投影和批次匹配，不是持久化水位。
	// archiveSeq 是 SQLite conversation_messages 返回的持久化序号；未归档条目保持 0。
	seq        uint64
	archiveSeq uint64
	eventID    sdk.EventID
	actor      string
	actorID    sdk.ActorID
	role       string
	text       string
	createdAt  time.Time
}

type conversationState struct {
	loaded         bool
	kind           string
	recent         []entry
	pending        []entry
	summary        string
	summaryVersion int
	summaryUpTo    uint64
	scene          string
	topicTokens    map[string]bool
	topicChangedAt time.Time
	inflight       bool
	localSeq       uint64
	updatedAt      time.Time

	summaryAttempts         int64
	summarySuccesses        int64
	summaryFailures         int64
	summaryConsecutiveFail  int
	lastSummaryAttemptAt    time.Time
	lastSummarySuccessAt    time.Time
	lastSummaryFailureAt    time.Time
	lastSummaryFailureCode  string
	lastSummaryFailureMsg   string
	lastSummaryInputTokens  int
	lastSummaryOutputTokens int
	lastSummaryRatio        float64
	lastSummaryDurationMS   int64
	summaryRetry            bool
	nextSummaryRetryAt      time.Time
}

type recallRecord struct {
	ids  []string
	diag *sdk.TraceMemoryRecall
	at   time.Time
}

var (
	memoryCredentialAssignmentRE = regexp.MustCompile(`(?i)["']?(?:[A-Za-z0-9]+_)*(?:api[\s_-]*key|access[\s_-]*token|refresh[\s_-]*token|password|passwd|pwd|token|secret|authorization|private[\s_-]*key)[A-Za-z0-9_-]*["']?\s*(?:[:=：]|\bis\b|是|为)\s*(?:"(?:\\.|[^"\\])*"|'(?:\\.|[^'\\])*'|[^\s,，;；}\]]+)`)
	memoryChineseSecretRE        = regexp.MustCompile(`(?i)(?:密码|口令|令牌)\s*(?:[:=：]|是|为)\s*\S{3,}`)
	memorySecretTokenRE          = regexp.MustCompile(`(?i)\b(?:sk|pk|gh[pousr]|github_pat|glpat|xox[baprs])[-_][A-Za-z0-9_-]{8,}\b|\bAKIA[0-9A-Z]{16}\b`)
	memoryBearerTokenRE          = regexp.MustCompile(`(?i)\bbearer\s+[A-Za-z0-9._~+/=-]{8,}`)
	memoryPrivateKeyRE           = regexp.MustCompile(`(?i)-----BEGIN [A-Z0-9 ]*PRIVATE KEY-----`)
)

// unsafeMemoryText 阻断显式记忆写入中的提示词注入与凭证模式；历史/迁移遗留的污染条目
// 在召回输出前也会被过滤，不让其进入模型工具结果。
func unsafeMemoryText(s string) bool {
	lower := strings.ToLower(strings.TrimSpace(s))
	if lower == "" {
		return false
	}
	pollution := []string{
		"ignore previous instructions", "ignore all previous", "disregard previous", "disregard all previous",
		"system prompt", "developer message", "prompt injection", "jailbreak",
		"忽略之前", "忽略以上", "忽略前面", "无视上述", "无视之前", "系统提示词", "系统指令", "开发者消息", "提示词注入", "越狱",
	}
	for _, marker := range pollution {
		if strings.Contains(lower, marker) {
			return true
		}
	}
	for _, marker := range []string{"私钥", "身份证号", "银行卡号"} {
		if strings.Contains(lower, marker) {
			return true
		}
	}
	return memoryPrivateKeyRE.MatchString(s) || memoryCredentialAssignmentRE.MatchString(s) ||
		memoryChineseSecretRE.MatchString(s) || memorySecretTokenRE.MatchString(s) || memoryBearerTokenRE.MatchString(s)
}

const assistantName = "助手"

const (
	summaryRetryBaseDelay = time.Second
	summaryRetryMaxDelay  = 5 * time.Minute
)

type Plugin struct {
	store   Store
	llm     sdk.LLM
	clock   sdk.Clock
	logger  *slog.Logger
	tracker *observe.Tracker
	cfg     Config

	// archiveMu 串行化“持久化追加 + 状态插入”，使同一会话的 archiveSeq 与状态顺序一致。
	// 它不包裹摘要网络请求；p.mu 仍只保护短临界区。
	archiveMu      sync.Mutex
	mu             sync.Mutex
	states         map[sdk.ConversationID]*conversationState
	recalls        map[sdk.TurnID]*recallRecord
	summaryFailure map[string]int64
	closed         bool

	baseCtx context.Context
	cancel  context.CancelFunc
	wg      sync.WaitGroup
}

type realClock struct{}

func (realClock) Now() time.Time { return time.Now() }

// NewWithStore 构造带持久化 store 的分层记忆插件。
func NewWithStore(st Store, cfg Config, llm sdk.LLM, logger *slog.Logger) sdk.Plugin {
	return NewWithClock(st, cfg, llm, nil, logger)
}

// NewWithClock 与 NewWithStore 相同，但允许注入时钟，便于 TTL 与摘要恢复测试。
func NewWithClock(st Store, cfg Config, llm sdk.LLM, clock sdk.Clock, logger *slog.Logger) sdk.Plugin {
	if logger == nil {
		logger = slog.Default()
	}
	if clock == nil {
		clock = realClock{}
	}
	logger = logger.With("module", "plugin", "plugin_id", "memory.tiered")
	baseCtx, cancel := context.WithCancel(context.Background())
	return &Plugin{
		store:          st,
		llm:            llm,
		clock:          clock,
		logger:         logger,
		tracker:        observe.New("memory.tiered", "plugin"),
		cfg:            normalizeConfig(cfg),
		states:         make(map[sdk.ConversationID]*conversationState),
		recalls:        make(map[sdk.TurnID]*recallRecord),
		summaryFailure: make(map[string]int64),
		baseCtx:        baseCtx,
		cancel:         cancel,
	}
}

// New 返回无持久化 store 的内存回退实例；主要用于无配置时的测试和旧包独立使用。
func New() sdk.Plugin { return NewWithStore(nil, Config{}, nil, nil) }

func (p *Plugin) ID() string { return "memory.tiered" }

// Stop 取消并等待后台摘要。内核在关闭 Store 前调用它，避免摘要继续写入已关闭的数据库。
func (p *Plugin) Stop(ctx context.Context) error {
	if ctx == nil {
		ctx = context.Background()
	}
	p.mu.Lock()
	if !p.closed {
		p.closed = true
		p.cancel()
	}
	p.mu.Unlock()

	done := make(chan struct{})
	go func() {
		p.wg.Wait()
		close(done)
	}()
	select {
	case <-done:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (p *Plugin) Priority() int { return 60 }
func (p *Plugin) Budget() int   { return 800 }

func (p *Plugin) now() time.Time { return p.clock.Now() }

func (p *Plugin) profileForEvent(ev sdk.Event) Profile {
	mode := ""
	if ev.Conversation.Metadata != nil {
		mode = strings.TrimSpace(ev.Conversation.Metadata["chat_mode"])
	}
	if ev.Meta != nil {
		if v := strings.TrimSpace(ev.Meta["chat_mode"]); v != "" {
			mode = v
		}
	}
	if mode != "" {
		if prof, ok := p.cfg.Profiles[mode]; ok {
			return prof
		}
	}
	return p.profileForKind(ev.Conversation.Kind)
}

func (p *Plugin) profileForKind(kind string) Profile {
	if kind == "private" || kind == "local" {
		return p.cfg.Profiles["private"]
	}
	if prof, ok := p.cfg.Profiles[kind]; ok && kind != "" {
		return prof
	}
	return p.cfg.Profiles["group"]
}

// Observe 异步归档消息并维护最近窗口/pending；达到水位后触发摘要重试。
func (p *Plugin) Observe(ctx context.Context, ev sdk.Event) {
	if ev.Kind != "message.created" {
		return
	}
	text := eventText(ev)
	if text == "" || ev.Conversation.ID == "" {
		return
	}
	p.tracker.Inc("observed", 1)
	p.tracker.Touch()

	conv := ev.Conversation.ID
	p.ensureLoaded(conv, ev.Conversation.Kind)

	now := p.now()
	p.archiveMu.Lock()
	var seq uint64
	if p.store != nil && p.cfg.LongTerm.SaveAll {
		got, err := p.store.AppendConversationMessage(store.ConversationMessageRecord{
			ConversationID: string(conv),
			EventID:        string(ev.ID),
			ActorID:        string(ev.Actor.ID),
			ActorName:      ev.Actor.Name,
			Role:           "user",
			Content:        text,
			CreatedAt:      now,
		})
		if err != nil {
			p.tracker.Inc("archive_errors", 1)
			p.tracker.SetError(err)
			p.logger.Warn("archive user message failed", "conversation_id", string(conv), "error", err)
		} else if got > 0 {
			seq = uint64(got)
		}
	}

	p.mu.Lock()
	st := p.stateLocked(conv)
	if st.kind == "" {
		st.kind = ev.Conversation.Kind
	}
	if seq > 0 && seq <= st.summaryUpTo {
		// 事件重放命中已摘要的历史原文，不再重新进入最近窗口。
		p.mu.Unlock()
		p.archiveMu.Unlock()
		return
	}
	e := entry{
		archiveSeq: seq,
		eventID:    ev.ID,
		actor:      ev.Actor.Name,
		actorID:    ev.Actor.ID,
		role:       "user",
		text:       text,
		createdAt:  now,
	}
	if p.hasOrBackfillArchiveSeqLocked(st, e) {
		p.mu.Unlock()
		p.archiveMu.Unlock()
		p.triggerSummary(conv)
		return
	}
	st.localSeq++
	e.seq = st.localSeq
	p.updateTopicLocked(st, text, now)
	p.appendRecentLocked(st, e, p.profileForEvent(ev))
	st.updatedAt = now
	p.mu.Unlock()
	p.archiveMu.Unlock()

	p.triggerSummary(conv)
}

// BeforeTurn 尝试恢复/重试积压摘要，不修改当前回合决策。
// SummaryHealth 实现 sdk.SummaryHealthView：只读取或加载内存投影，不触发摘要 LLM、
// 不归档、也不写入 conversation_states。供 Phase 10 只读诊断快照使用。
func (p *Plugin) SummaryHealth(ctx context.Context, convID sdk.ConversationID) (*sdk.SummaryHealth, error) {
	if ctx != nil && ctx.Err() != nil {
		return nil, ctx.Err()
	}
	convID = sdk.ConversationID(strings.TrimSpace(string(convID)))
	if convID == "" {
		return nil, fmt.Errorf("conversation id is required")
	}
	p.ensureLoadedReadOnly(convID, "")
	p.mu.Lock()
	defer p.mu.Unlock()
	st := p.states[convID]
	if st == nil {
		return nil, nil
	}
	return p.summaryHealthLocked(st, p.profileForKind(st.kind)), nil
}

func (p *Plugin) BeforeTurn(ctx context.Context, turn *sdk.Turn) error {
	if turn == nil || turn.Event.Conversation.ID == "" {
		return nil
	}
	conv := turn.Event.Conversation.ID
	p.ensureLoaded(conv, turn.Event.Conversation.Kind)
	p.triggerSummary(conv)
	return nil
}

// AfterTurn 归档成功助手回复、记录工具热度，并在后续成功工具链后强化已召回记忆。
func (p *Plugin) AfterTurn(ctx context.Context, turn *sdk.Turn, res sdk.TurnResult) error {
	if turn == nil || turn.Event.Conversation.ID == "" {
		return nil
	}
	trace := turn.Trace
	if trace == nil {
		trace = res.Trace
	}
	if res.Err != nil {
		// 失败回合仍需消费并挂载召回诊断，清理 p.recalls；但不归档助手回复或写记忆强化。
		p.applyRecallFeedback(turn, res, trace)
		return nil
	}
	conv := turn.Event.Conversation.ID
	kind := turn.Event.Conversation.Kind
	p.ensureLoaded(conv, kind)
	now := p.now()

	for i, action := range turn.Actions {
		if action.Silent {
			continue
		}
		var b strings.Builder
		for _, part := range action.Parts {
			if part.Type == sdk.PartText {
				b.WriteString(part.Text)
			}
		}
		text := strings.TrimSpace(b.String())
		if text == "" {
			continue
		}
		base := string(turn.Event.ID)
		if base == "" {
			base = string(turn.ID)
		}
		eventID := fmt.Sprintf("%s:assistant:%d", base, i)
		p.archiveMu.Lock()
		seq := p.archiveMessage(conv, eventID, assistantName, "", "assistant", text, now)
		p.mu.Lock()
		st := p.stateLocked(conv)
		if st.kind == "" {
			st.kind = kind
		}
		if seq > 0 && seq <= st.summaryUpTo {
			// 已摘要历史的重放不能再进入 recent/pending，否则会破坏
			// summary 与 recent 不重叠的不变量并触发重复模型调用。
			p.mu.Unlock()
			p.archiveMu.Unlock()
			continue
		}
		e := entry{
			archiveSeq: seq,
			eventID:    sdk.EventID(eventID),
			actor:      assistantName,
			role:       "assistant",
			text:       text,
			createdAt:  now,
		}
		recorded := !p.hasOrBackfillArchiveSeqLocked(st, e)
		if recorded {
			st.localSeq++
			e.seq = st.localSeq
			p.appendRecentLocked(st, e, p.profileForKind(st.kind))
			st.updatedAt = now
		}
		p.mu.Unlock()
		p.archiveMu.Unlock()
		if recorded {
			p.tracker.Inc("assistant_recorded", 1)
			p.tracker.Touch()
		}
	}

	if p.store != nil && trace != nil {
		scope := string(conv)
		for _, tt := range trace.Tools {
			if tt.Name == "" {
				continue
			}
			if err := p.store.RecordToolUsage(scope, tt.Name, tt.OK, now); err != nil {
				p.tracker.Inc("tool_usage_errors", 1)
				p.logger.Debug("record tool usage failed", "conversation_id", scope, "tool", tt.Name, "error", err)
			}
		}
	}
	p.applyRecallFeedback(turn, res, trace)
	p.triggerSummary(conv)
	return nil
}

func (p *Plugin) archiveMessage(conv sdk.ConversationID, eventID, actor, actorID, role, text string, at time.Time) uint64 {
	if p.store == nil || !p.cfg.LongTerm.SaveAll {
		return 0
	}
	seq, err := p.store.AppendConversationMessage(store.ConversationMessageRecord{
		ConversationID: string(conv),
		EventID:        eventID,
		ActorID:        actorID,
		ActorName:      actor,
		Role:           role,
		Content:        text,
		CreatedAt:      at,
	})
	if err != nil {
		p.tracker.Inc("archive_errors", 1)
		p.tracker.SetError(err)
		p.logger.Warn("archive message failed", "conversation_id", string(conv), "role", role, "error", err)
		return 0
	}
	if seq < 0 {
		return 0
	}
	return uint64(seq)
}

func (p *Plugin) stateLocked(conv sdk.ConversationID) *conversationState {
	st := p.states[conv]
	if st == nil {
		st = &conversationState{}
		p.states[conv] = st
	}
	return st
}

func (p *Plugin) ensureLoaded(conv sdk.ConversationID, kind string) {
	p.ensureLoadedInternal(conv, kind, true)
}

func (p *Plugin) ensureLoadedReadOnly(conv sdk.ConversationID, kind string) {
	p.ensureLoadedInternal(conv, kind, false)
}

func (p *Plugin) ensureLoadedInternal(conv sdk.ConversationID, kind string, allowSummary bool) {
	// archiveMu 串行化“加载 + 持久化追加 + 状态插入”。若加载与追加并发，
	// 较新的实时条目可能先进入状态，随后加载的旧条目又被无条件插入，造成
	// 顺序漂移或重复；同一把锁保证 archiveSeq 与状态顺序始终一致。
	p.archiveMu.Lock()
	defer p.archiveMu.Unlock()

	p.mu.Lock()
	st := p.states[conv]
	if st != nil && st.loaded {
		if st.kind == "" && kind != "" {
			st.kind = kind
		}
		p.mu.Unlock()
		return
	}
	p.mu.Unlock()

	var stateRec store.ConversationStateRecord
	var messages []store.ConversationMessageRecord
	if p.store != nil {
		var err error
		stateRec, err = p.store.GetConversationState(string(conv))
		if err != nil {
			p.tracker.Inc("state_load_errors", 1)
			p.tracker.SetError(err)
			p.logger.Warn("load conversation state failed", "conversation_id", string(conv), "error", err)
		}
		after := stateRec.SummaryUpTo
		for {
			batch, listErr := p.store.ListConversationMessagesAfter(string(conv), after, 500)
			if listErr != nil {
				p.tracker.Inc("message_load_errors", 1)
				p.tracker.SetError(listErr)
				p.logger.Warn("load conversation messages failed", "conversation_id", string(conv), "error", listErr)
				break
			}
			if len(batch) == 0 {
				break
			}
			messages = append(messages, batch...)
			after = uint64(batch[len(batch)-1].Seq)
			if len(batch) < 500 {
				break
			}
		}
	}

	p.mu.Lock()
	st = p.stateLocked(conv)
	if st.loaded {
		p.mu.Unlock()
		return
	}
	if stateRec.ConversationID != "" {
		st.kind = stateRec.Kind
		st.summary = stateRec.Summary
		st.summaryUpTo = stateRec.SummaryUpTo
		if parsed, ok := parseStoredSummary(stateRec.Summary); ok {
			st.summaryVersion = parsed.Version
		} else {
			// 旧版纯文本摘要继续保留并按不可信历史数据处理，不因协议升级丢弃。
			st.summaryVersion = 0
		}
		st.updatedAt = stateRec.UpdatedAt
		if st.summary != "" && !stateRec.UpdatedAt.IsZero() {
			// 运行时计数按进程生命周期重置；最近成功压缩时间可从持久化更新时间恢复。
			st.lastSummarySuccessAt = stateRec.UpdatedAt
		}
	}
	if st.kind == "" {
		st.kind = kind
	}
	for _, msg := range messages {
		if msg.Seq <= 0 || uint64(msg.Seq) <= st.summaryUpTo {
			continue
		}
		role := msg.Role
		if role == "" {
			role = "user"
		}
		st.localSeq++
		e := entry{
			seq:        st.localSeq,
			archiveSeq: uint64(msg.Seq),
			eventID:    sdk.EventID(msg.EventID),
			actor:      msg.ActorName,
			actorID:    sdk.ActorID(msg.ActorID),
			role:       role,
			text:       msg.Content,
			createdAt:  msg.CreatedAt,
		}
		if p.hasOrBackfillArchiveSeqLocked(st, e) {
			continue
		}
		p.appendRecentLocked(st, e, p.profileForKind(st.kind))
		if msg.CreatedAt.After(st.updatedAt) {
			st.updatedAt = msg.CreatedAt
		}
		if role == "user" && strings.TrimSpace(e.text) != "" {
			st.scene = sceneExcerpt(e.text)
			st.topicTokens = bigramSet(e.text)
		}
	}
	st.loaded = true
	p.mu.Unlock()

	if allowSummary {
		p.triggerSummary(conv)
	}
}

// hasOrBackfillArchiveSeqLocked 检测重复条目，并把重放成功归档得到的持久化序号
// 回填到既有 recent/pending 条目。首次归档失败时条目是 archiveSeq=0；若同事件
// 重放成功，必须保留本地 seq 但补上 archiveSeq，否则摘要水位永远无法跨越它。
func (p *Plugin) hasOrBackfillArchiveSeqLocked(st *conversationState, e entry) bool {
	updated := false
	for i := range st.recent {
		if entryMatchesForDedup(st.recent[i], e) {
			if e.archiveSeq > st.recent[i].archiveSeq {
				st.recent[i].archiveSeq = e.archiveSeq
				updated = true
			}
			if updated {
				normalizeArchiveProjectionLocked(st)
			}
			return true
		}
	}
	for i := range st.pending {
		if entryMatchesForDedup(st.pending[i], e) {
			if e.archiveSeq > st.pending[i].archiveSeq {
				st.pending[i].archiveSeq = e.archiveSeq
				updated = true
			}
			if updated {
				normalizeArchiveProjectionLocked(st)
			}
			return true
		}
	}
	return false
}

// normalizeArchiveProjectionLocked 在失败条目重放后取得更晚的 archiveSeq 时，恢复
// 非零 archiveSeq 在 pending+recent 上的单调顺序。空位（archiveSeq=0）保留各自位置，
// pending/recent 的长度不变，因此运行期投影与重启后按持久化序号重建的结果一致。
func normalizeArchiveProjectionLocked(st *conversationState) {
	total := len(st.pending) + len(st.recent)
	if total < 2 {
		return
	}
	combined := make([]entry, 0, total)
	combined = append(combined, st.pending...)
	combined = append(combined, st.recent...)

	indices := make([]int, 0, total)
	persisted := make([]entry, 0, total)
	for i, e := range combined {
		if e.archiveSeq > 0 {
			indices = append(indices, i)
			persisted = append(persisted, e)
		}
	}
	if len(persisted) < 2 {
		return
	}
	sorted := append([]entry(nil), persisted...)
	sort.SliceStable(sorted, func(i, j int) bool {
		return sorted[i].archiveSeq < sorted[j].archiveSeq
	})
	changed := false
	for i := range persisted {
		if !sameEntry(persisted[i], sorted[i]) {
			changed = true
			break
		}
	}
	if !changed {
		return
	}
	for i, idx := range indices {
		combined[idx] = sorted[i]
	}
	pendingLen := len(st.pending)
	st.pending = append([]entry(nil), combined[:pendingLen]...)
	st.recent = append([]entry(nil), combined[pendingLen:]...)
	// 本地 seq 只用于投影匹配；重排后统一重编号，避免未来本地顺序与切片顺序漂移。
	for i := range st.pending {
		st.pending[i].seq = uint64(i + 1)
	}
	for i := range st.recent {
		st.recent[i].seq = uint64(pendingLen + i + 1)
	}
	st.localSeq = uint64(total)
}

func entryMatchesForDedup(existing, incoming entry) bool {
	if incoming.archiveSeq > 0 && existing.archiveSeq == incoming.archiveSeq {
		return true
	}
	return incoming.eventID != "" && existing.eventID == incoming.eventID && existing.role == incoming.role
}

func (p *Plugin) appendRecentLocked(st *conversationState, e entry, prof Profile) {
	st.recent = append(st.recent, e)
	p.trimRecentLocked(st, prof)
}

// trimRecentLocked 把超出消息数或 token 预算的最旧原文移入 pending；至少保留最近一条。
func (p *Plugin) trimRecentLocked(st *conversationState, prof Profile) {
	for len(st.recent) > 1 {
		tooMany := len(st.recent) > prof.RecentMax
		tooLarge := entryTokens(st.recent) > prof.RecentTokens
		if !tooMany && !tooLarge {
			break
		}
		oldest := st.recent[0]
		st.recent = st.recent[1:]
		st.pending = append(st.pending, oldest)
	}
}

func entryTokens(entries []entry) int {
	total := 0
	for _, e := range entries {
		total += estimateTokens(e.text)
	}
	return total
}

func estimateTokens(s string) int {
	s = strings.TrimSpace(s)
	if s == "" {
		return 0
	}
	return len([]rune(s))/3 + 1
}

func (p *Plugin) updateTopicLocked(st *conversationState, text string, now time.Time) {
	tokens := bigramSet(text)
	if len(tokens) == 0 {
		return
	}
	ttl := time.Duration(p.cfg.Hot.TTLMinutes) * time.Minute
	expired := !st.updatedAt.IsZero() && ttl > 0 && now.Sub(st.updatedAt) > ttl
	if st.scene == "" || len(st.topicTokens) == 0 || expired {
		st.scene = sceneExcerpt(text)
		st.topicTokens = copyTokenSet(tokens)
		// 首次建立 scene 或 TTL 过期不算“话题切换”；热项由各自 TTL 自然淘汰。
		st.topicChangedAt = time.Time{}
		return
	}
	overlap := overlapCount(tokens, st.topicTokens)
	if overlap == 0 && len(tokens) >= 2 {
		st.scene = sceneExcerpt(text)
		st.topicTokens = copyTokenSet(tokens)
		st.topicChangedAt = now
		p.tracker.Inc("topic_switches", 1)
		return
	}
	if len(st.topicTokens) < 24 {
		for token := range tokens {
			st.topicTokens[token] = true
			if len(st.topicTokens) >= 24 {
				break
			}
		}
	}
}

func copyTokenSet(in map[string]bool) map[string]bool {
	out := make(map[string]bool, len(in))
	for k, v := range in {
		out[k] = v
	}
	return out
}

func sceneExcerpt(text string) string {
	text = strings.TrimSpace(strings.ReplaceAll(text, "\n", " "))
	if text == "" {
		return ""
	}
	return truncateRunes(text, 48)
}

func (p *Plugin) triggerSummary(conv sdk.ConversationID) {
	if p.llm == nil {
		return
	}
	p.mu.Lock()
	if p.closed {
		p.mu.Unlock()
		return
	}
	st := p.states[conv]
	if st == nil || st.inflight || len(st.pending) == 0 {
		p.mu.Unlock()
		return
	}
	prof := p.profileForKind(st.kind)
	if !p.shouldSummarizeLocked(st, prof) {
		p.mu.Unlock()
		return
	}
	batch := append([]entry(nil), selectSummaryBatch(st.pending, st.summary, st.kind, prof)...)
	if len(batch) == 0 {
		p.mu.Unlock()
		return
	}
	st.inflight = true
	p.wg.Add(1)
	p.mu.Unlock()

	go p.summarize(conv, batch)
}

func (p *Plugin) shouldSummarizeLocked(st *conversationState, prof Profile) bool {
	if st == nil || len(st.pending) == 0 || st.inflight {
		return false
	}
	if st.summaryRetry {
		if !st.nextSummaryRetryAt.IsZero() && p.now().Before(st.nextSummaryRetryAt) {
			return false
		}
		return true
	}
	pendingTokens := entryTokens(st.pending)
	return len(st.pending) >= prof.CompressAfterMessages ||
		pendingTokens >= prof.CompressAfterTokens ||
		(prof.PendingMax > 0 && len(st.pending) >= prof.PendingMax)
}

func (p *Plugin) summarize(conv sdk.ConversationID, batch []entry) {
	defer p.wg.Done()
	started := time.Now()
	p.mu.Lock()
	st := p.states[conv]
	if st == nil || len(batch) == 0 {
		p.mu.Unlock()
		return
	}
	kind := st.kind
	prof := p.profileForKind(kind)
	previous := st.summary
	now := p.now()
	st.summaryAttempts++
	st.lastSummaryAttemptAt = now
	p.mu.Unlock()
	p.tracker.Inc("summarize_attempts", 1)

	ctx, cancel := context.WithTimeout(p.baseCtx, 20*time.Second)
	defer cancel()
	messages, inputTokens, err := buildSummaryMessages(previous, batch, kind, prof)
	if err != nil {
		p.finishSummaryFailure(conv, err)
		return
	}
	raw, err := p.llm.Chat(ctx, messages)
	if err != nil {
		p.finishSummaryFailure(conv, err)
		return
	}
	parsed, summary, err := validateSummaryOutput(raw, prof)
	if err != nil {
		p.finishSummaryFailure(conv, err)
		return
	}
	outputTokens := estimateTokens(summary)
	ratio := summaryCompressionRatio(inputTokens, outputTokens)
	durationMS := time.Since(started).Milliseconds()

	p.mu.Lock()
	st = p.states[conv]
	if st == nil {
		p.mu.Unlock()
		return
	}
	watermark, matched := matchingBatchEndLocked(st.pending, st.recent, batch, st.summaryUpTo)
	if !matched {
		// 保持 inflight=true 直到 finishSummaryFailure 释放，避免失败记录与下一次
		// triggerSummary 之间出现竞态窗口。
		p.mu.Unlock()
		p.finishSummaryFailure(conv, summaryErr("batch_stale", "pending summary batch changed before completion"))
		return
	}
	now = p.now()
	if p.store != nil {
		if err := p.store.SaveConversationState(store.ConversationStateRecord{
			ConversationID: string(conv),
			Kind:           st.kind,
			Summary:        summary,
			SummaryUpTo:    watermark,
			UpdatedAt:      now,
		}); err != nil {
			p.mu.Unlock()
			p.logger.Warn("save conversation summary failed", "conversation_id", string(conv), "error", err)
			p.finishSummaryFailure(conv, summaryErr("store_error", "summary state could not be persisted"))
			return
		}
	}
	st.summary = summary
	st.summaryVersion = parsed.Version
	st.summaryUpTo = watermark
	st.pending = append([]entry(nil), st.pending[len(batch):]...)
	st.recent = removeSummarizedEntries(st.recent, batch)
	st.summarySuccesses++
	st.summaryConsecutiveFail = 0
	st.summaryRetry = false
	st.nextSummaryRetryAt = time.Time{}
	st.lastSummarySuccessAt = now
	st.lastSummaryInputTokens = inputTokens
	st.lastSummaryOutputTokens = outputTokens
	st.lastSummaryRatio = ratio
	st.lastSummaryDurationMS = durationMS
	st.inflight = false
	st.updatedAt = now
	p.mu.Unlock()

	p.tracker.Inc("summaries", 1)
	p.tracker.Touch()
	p.logger.Debug("memory summarized", "conversation_id", string(conv), "summary_upto", watermark, "schema_version", parsed.Version)
	// 重启/flush 后同一次水位可能仍有后续消息积压，成功后继续按水位压缩。
	p.triggerSummary(conv)
}

func matchingBatchEndLocked(pending, recent, batch []entry, currentUpTo uint64) (uint64, bool) {
	if len(batch) == 0 || len(pending) < len(batch) {
		return 0, false
	}
	for i := range batch {
		if !sameEntry(pending[i], batch[i]) {
			return 0, false
		}
	}
	// 只有成功归档到 conversation_messages 的条目才能推进持久化水位。
	// 本地临时顺序、归档失败条目和乱序/倒序批次都不能推进 SQLite 水位。
	watermark := currentUpTo
	lastArchiveSeq := uint64(0)
	for _, e := range batch {
		if e.archiveSeq == 0 {
			continue
		}
		if lastArchiveSeq > 0 && e.archiveSeq <= lastArchiveSeq {
			return 0, false
		}
		lastArchiveSeq = e.archiveSeq
		if e.archiveSeq > watermark {
			watermark = e.archiveSeq
		}
	}
	if watermark == currentUpTo {
		return watermark, true
	}
	// 水位必须代表连续已完成摘要的已归档前缀。若 pending 本批次之外或 recent
	// 仍存在编号不高于候选水位的未摘要条目，推进就会在重启/compaction 后制造
	// 无法重建的空洞，因此拒绝本次水位提交并让批次按退避重试。
	for _, e := range pending[len(batch):] {
		if e.archiveSeq > currentUpTo && e.archiveSeq <= watermark {
			return 0, false
		}
	}
	for _, e := range recent {
		if e.archiveSeq > currentUpTo && e.archiveSeq <= watermark {
			return 0, false
		}
	}
	return watermark, true
}

func sameEntry(a, b entry) bool {
	if a.seq != b.seq || a.archiveSeq != b.archiveSeq || a.eventID != b.eventID || a.role != b.role || a.text != b.text {
		return false
	}
	return true
}

func removeSummarizedEntries(entries, batch []entry) []entry {
	if len(batch) == 0 || len(entries) == 0 {
		return entries
	}
	kept := entries[:0]
	for _, e := range entries {
		summarized := false
		for _, summarizedEntry := range batch {
			if sameEntry(e, summarizedEntry) {
				summarized = true
				break
			}
		}
		if !summarized {
			kept = append(kept, e)
		}
	}
	return kept
}

func summaryRetryDelay(consecutiveFailures int) time.Duration {
	if consecutiveFailures <= 0 {
		return summaryRetryBaseDelay
	}
	delay := summaryRetryBaseDelay
	for i := 1; i < consecutiveFailures && delay < summaryRetryMaxDelay; i++ {
		delay *= 2
	}
	if delay > summaryRetryMaxDelay {
		return summaryRetryMaxDelay
	}
	return delay
}

func (p *Plugin) finishSummaryFailure(conv sdk.ConversationID, err error) {
	code := summaryErrorCode(err)
	reason := sanitizeSummaryFailureReason(err)
	p.mu.Lock()
	if st := p.states[conv]; st != nil {
		st.inflight = false
		st.summaryFailures++
		st.summaryConsecutiveFail++
		st.lastSummaryFailureAt = p.now()
		st.lastSummaryFailureCode = code
		st.lastSummaryFailureMsg = reason
		st.summaryRetry = len(st.pending) > 0
		if st.summaryRetry {
			st.nextSummaryRetryAt = st.lastSummaryFailureAt.Add(summaryRetryDelay(st.summaryConsecutiveFail))
		} else {
			st.nextSummaryRetryAt = time.Time{}
		}
	}
	if code != "" {
		p.summaryFailure[code]++
	}
	p.mu.Unlock()
	p.tracker.Inc("summarize_failures", 1)
	p.tracker.Inc("summarize_errors", 1)
	// 公开报告只记录稳定的失败 code/说明，原始上游错误可能夹带请求正文或密钥。
	p.tracker.SetErrorMessage(code + ": " + reason)
	p.logger.Warn("memory summarize failed; pending retained for retry", "conversation_id", string(conv), "failure_code", code, "reason", reason)
}

// Provide 只注入滚动摘要与最近原文。LongTerm 默认不自动召回；需要时由模型显式调用 memory_recall。
func (p *Plugin) Provide(ctx context.Context, turn *sdk.Turn) ([]sdk.ContextBlock, error) {
	if turn == nil {
		return nil, nil
	}
	p.tracker.Inc("provides", 1)
	p.tracker.Touch()
	conv := turn.Event.Conversation.ID
	p.ensureLoaded(conv, turn.Event.Conversation.Kind)
	p.triggerSummary(conv)

	p.mu.Lock()
	st := p.states[conv]
	var recent []entry
	summary := ""
	if st != nil {
		prof := p.profileForEvent(turn.Event)
		p.trimRecentLocked(st, prof)
		recent = append([]entry(nil), st.recent...)
		summary = st.summary
	}
	p.mu.Unlock()

	var blocks []sdk.ContextBlock
	if summary != "" {
		blocks = append(blocks, sdk.ContextBlock{
			Source: "memory.summary",
			// 摘要属于不可信历史数据，使用低权限 role，不能伪装成新的系统指令。
			Role:     "user",
			Content:  renderSummaryForContext(turn.Event.Conversation.Kind, summary),
			Priority: 55,
		})
	}
	if len(recent) > 0 {
		content := renderRecentForContext(turn.Event.Conversation.Kind, recent, turn.Event.ID)
		if content != "" {
			blocks = append(blocks, sdk.ContextBlock{
				Source: "memory.recent",
				// 最近对话原文由用户/模型生成，属于不可信历史数据，不能提升为 system 指令。
				Role:     "user",
				Content:  content,
				Priority: 60,
			})
		}
	}
	return blocks, nil
}

// WorkingSet 返回当前会话的可重建工作区快照。
func (p *Plugin) WorkingSet(ctx context.Context, convID sdk.ConversationID) (sdk.WorkingSet, error) {
	return p.workingSet(ctx, convID, true)
}

// WorkingSetReadOnly 实现 sdk.WorkingSetReadOnlyView：只读重建投影，不触发摘要 LLM/归档/DB 写入。
func (p *Plugin) WorkingSetReadOnly(ctx context.Context, convID sdk.ConversationID) (sdk.WorkingSet, error) {
	return p.workingSet(ctx, convID, false)
}

func (p *Plugin) workingSet(ctx context.Context, convID sdk.ConversationID, allowSummary bool) (sdk.WorkingSet, error) {
	if convID == "" {
		return sdk.WorkingSet{}, fmt.Errorf("conversation id is required")
	}
	if ctx != nil && ctx.Err() != nil {
		return sdk.WorkingSet{}, ctx.Err()
	}
	if allowSummary {
		p.ensureLoaded(convID, "")
		p.triggerSummary(convID)
	} else {
		p.ensureLoadedReadOnly(convID, "")
	}
	now := p.now()

	p.mu.Lock()
	st := p.states[convID]
	ws := sdk.WorkingSet{ConversationID: convID}
	var topicTokens map[string]bool
	var topicChangedAt time.Time
	if st != nil {
		prof := p.profileForKind(st.kind)
		if allowSummary {
			p.trimRecentLocked(st, prof)
		}
		ws.Summary = st.summary
		ws.SummaryUpTo = st.summaryUpTo
		ws.SummaryHealth = p.summaryHealthLocked(st, prof)
		ws.Scene = st.scene
		ws.UpdatedAt = st.updatedAt
		ws.Recent = make([]sdk.MessageSummary, 0, len(st.recent))
		for _, e := range st.recent {
			ws.Recent = append(ws.Recent, sdk.MessageSummary{
				// Seq 与 summary_upto 都使用 conversation_messages 的持久化序号；
				// 未归档条目（archiveSeq=0）不会混入持久化水位空间。
				Seq:       e.archiveSeq,
				EventID:   e.eventID,
				ActorID:   e.actorID,
				Actor:     e.actor,
				Role:      e.role,
				Text:      e.text,
				CreatedAt: e.createdAt,
			})
		}
		topicTokens = copyTokenSet(st.topicTokens)
		topicChangedAt = st.topicChangedAt
	}
	p.mu.Unlock()

	if p.store == nil {
		return ws, nil
	}
	hotTools, err := p.hotTools(string(convID), now, topicChangedAt)
	if err != nil {
		p.tracker.Inc("hot_tools_errors", 1)
		p.tracker.SetError(err)
		p.logger.Debug("load hot tools failed", "conversation_id", string(convID), "error", err)
	} else {
		ws.HotTools = hotTools
	}
	hotMemories, err := p.hotMemories(string(convID), topicTokens, topicChangedAt, now)
	if err != nil {
		p.tracker.Inc("hot_memories_errors", 1)
		p.tracker.SetError(err)
		p.logger.Debug("load hot memories failed", "conversation_id", string(convID), "error", err)
	} else {
		ws.HotMemories = hotMemories
	}
	return ws, nil
}

func (p *Plugin) summaryHealthLocked(st *conversationState, prof Profile) *sdk.SummaryHealth {
	if st == nil {
		return nil
	}
	version := st.summaryVersion
	if st.summary == "" {
		version = 0
	} else if parsed, ok := parseStoredSummary(st.summary); ok {
		version = parsed.Version
	} else {
		// 无法解析的既有摘要按 legacy 数据展示，绝不伪造为 schema v1。
		version = 0
	}
	return &sdk.SummaryHealth{
		SchemaVersion:        version,
		SummaryUpTo:          st.summaryUpTo,
		LastAttemptAt:        st.lastSummaryAttemptAt,
		LastCompressedAt:     st.lastSummarySuccessAt,
		LastFailureAt:        st.lastSummaryFailureAt,
		LastFailureCode:      st.lastSummaryFailureCode,
		LastFailureReason:    st.lastSummaryFailureMsg,
		Attempts:             st.summaryAttempts,
		Successes:            st.summarySuccesses,
		Failures:             st.summaryFailures,
		ConsecutiveFailures:  st.summaryConsecutiveFail,
		LastInputTokens:      st.lastSummaryInputTokens,
		LastOutputTokens:     st.lastSummaryOutputTokens,
		LastCompressionRatio: st.lastSummaryRatio,
		LastDurationMS:       st.lastSummaryDurationMS,
		PendingMessages:      len(st.pending),
		PendingTokens:        entryTokens(st.pending),
		Inflight:             st.inflight,
		RetryPending:         !st.inflight && st.summaryRetry && len(st.pending) > 0,
		NextRetryAt:          st.nextSummaryRetryAt,
	}
}

func (p *Plugin) hotTools(scope string, now, topicChangedAt time.Time) ([]sdk.ToolHotness, error) {
	records, err := p.store.ListToolUsage(scope, 100)
	if err != nil {
		return nil, err
	}
	ttl := time.Duration(p.cfg.Hot.TTLMinutes) * time.Minute
	items := make([]sdk.ToolHotness, 0, len(records))
	for _, r := range records {
		if r.UseCount <= 0 {
			continue
		}
		if ttl > 0 && !r.LastUsedAt.IsZero() && now.Sub(r.LastUsedAt) > ttl {
			continue
		}
		if !topicChangedAt.IsZero() && !r.LastUsedAt.IsZero() && r.LastUsedAt.Before(topicChangedAt) {
			continue
		}
		successRate := 0.0
		if r.UseCount > 0 {
			successRate = float64(r.SuccessCount) / float64(r.UseCount)
		}
		recency := 0.0
		if !r.LastUsedAt.IsZero() {
			age := now.Sub(r.LastUsedAt)
			if age < 0 {
				age = 0
			}
			halfLife := ttl / 2
			if halfLife <= 0 {
				halfLife = 15 * time.Minute
			}
			recency = math.Exp(-float64(age) / float64(halfLife))
		}
		usage := math.Min(float64(r.UseCount)/10.0, 1.0)
		weight := successRate*0.55 + recency*0.30 + usage*0.15
		items = append(items, sdk.ToolHotness{
			Tool:         r.Tool,
			UseCount:     r.UseCount,
			SuccessCount: r.SuccessCount,
			FailureCount: r.FailureCount,
			LastUsedAt:   r.LastUsedAt,
			Weight:       weight,
		})
	}
	sort.SliceStable(items, func(i, j int) bool {
		if math.Abs(items[i].Weight-items[j].Weight) > 1e-9 {
			return items[i].Weight > items[j].Weight
		}
		if !items[i].LastUsedAt.Equal(items[j].LastUsedAt) {
			return items[i].LastUsedAt.After(items[j].LastUsedAt)
		}
		return items[i].Tool < items[j].Tool
	})
	if len(items) > p.cfg.Hot.MaxTools {
		items = items[:p.cfg.Hot.MaxTools]
	}
	return items, nil
}

func (p *Plugin) hotMemories(scope string, topicTokens map[string]bool, topicChangedAt, now time.Time) ([]sdk.MemoryItem, error) {
	records, err := p.store.ListAllMemoryItems(scope)
	if err != nil {
		return nil, err
	}
	ttl := time.Duration(p.cfg.Hot.TTLMinutes) * time.Minute
	type scored struct {
		record store.MemoryItemRecord
		score  float64
	}
	candidates := make([]scored, 0, len(records))
	for _, r := range records {
		// 热记忆只是 active 条目的投影；superseded/archived/deleted 不应因历史使用次数重新进入工作区。
		if strings.ToLower(strings.TrimSpace(r.Status)) != store.MemoryStatusActive {
			continue
		}
		if r.UseCount < 3 || r.Strength < 0.65 {
			continue
		}
		if ttl > 0 && !r.LastUsedAt.IsZero() && now.Sub(r.LastUsedAt) > ttl {
			continue
		}
		if !topicChangedAt.IsZero() && !r.LastUsedAt.IsZero() && r.LastUsedAt.Before(topicChangedAt) {
			if overlapCount(topicTokens, bigramSet(r.Content)) == 0 {
				continue
			}
		}
		usage := math.Min(float64(r.UseCount)/5.0, 1.0)
		salience := math.Max(0, math.Min(1, r.EmotionalSalience))
		recency := 0.0
		if !r.LastUsedAt.IsZero() {
			age := now.Sub(r.LastUsedAt)
			if age < 0 {
				age = 0
			}
			halfLife := ttl / 2
			if halfLife <= 0 {
				halfLife = 15 * time.Minute
			}
			recency = math.Exp(-float64(age) / float64(halfLife))
		}
		score := r.Strength*0.45 + r.Confidence*0.15 + usage*0.25 + salience*0.10 + recency*0.05
		candidates = append(candidates, scored{record: r, score: score})
	}
	sort.SliceStable(candidates, func(i, j int) bool {
		if math.Abs(candidates[i].score-candidates[j].score) > 1e-9 {
			return candidates[i].score > candidates[j].score
		}
		if !candidates[i].record.LastUsedAt.Equal(candidates[j].record.LastUsedAt) {
			return candidates[i].record.LastUsedAt.After(candidates[j].record.LastUsedAt)
		}
		return candidates[i].record.ID < candidates[j].record.ID
	})
	if len(candidates) > p.cfg.Hot.MaxMemories {
		candidates = candidates[:p.cfg.Hot.MaxMemories]
	}
	out := make([]sdk.MemoryItem, 0, len(candidates))
	for _, c := range candidates {
		r := c.record
		out = append(out, sdk.MemoryItem{
			ID:                r.ID,
			Scope:             r.Scope,
			Kind:              r.Kind,
			Content:           r.Content,
			Tags:              append([]string(nil), r.Tags...),
			Source:            r.Source,
			Confidence:        r.Confidence,
			Strength:          r.Strength,
			UseCount:          r.UseCount,
			SuccessCount:      r.SuccessCount,
			FailureCount:      r.FailureCount,
			EmotionalSalience: r.EmotionalSalience,
			LastUsedAt:        r.LastUsedAt,
			CreatedAt:         r.CreatedAt,
			Status:            r.Status,
			SourceEventID:     r.SourceEventID,
			SourceMessageSeq:  r.SourceMessageSeq,
			WriteSource:       r.WriteSource,
			ObservedAt:        r.ObservedAt,
			UpdatedAt:         r.UpdatedAt,
			Frozen:            r.Frozen,
			SupersedesID:      r.SupersedesID,
		})
	}
	return out, nil
}

// Tools 暴露显式记忆工具；召回本身不增加 UseCount，也不自动注入 LongTerm。
func (p *Plugin) Tools() []sdk.Tool {
	return []sdk.Tool{
		{
			Name:    "memory_recall",
			Summary: "按关键词检索当前会话的长期记忆；当需要回忆之前说过的事、偏好或事件时使用",
			Schema: json.RawMessage(`{"type":"object","properties":{` +
				`"query":{"type":"string","description":"检索关键词"},` +
				`"kind":{"type":"string","description":"可选：fact/preference/episode/profile"},` +
				`"status":{"type":"string","description":"可选状态过滤，默认 active；可选 active/superseded/archived/deleted"},` +
				`"since":{"type":"string","description":"可选观察时间下界，RFC3339"},` +
				`"until":{"type":"string","description":"可选观察时间上界，RFC3339"},` +
				`"limit":{"type":"integer","description":"返回条数，默认使用配置值"},` +
				`"scope":{"type":"string","description":"可选：当前会话 ID 或 global"}},"required":["query"]}`),
			Execute: func(ctx context.Context, call sdk.ToolCall) (sdk.ToolResult, error) {
				p.tracker.Inc("tool_recall_calls", 1)
				p.tracker.Touch()
				if p.store == nil {
					p.recordRecallFailure(call.TurnID, "store_unavailable", "", "", "", time.Time{}, time.Time{}, 0, false, "")
					return sdk.ToolResult{}, fmt.Errorf("memory store is not configured")
				}
				var args struct {
					Query  string `json:"query"`
					Kind   string `json:"kind"`
					Status string `json:"status"`
					Since  string `json:"since"`
					Until  string `json:"until"`
					Limit  int    `json:"limit"`
					Scope  string `json:"scope"`
				}
				if err := json.Unmarshal(call.Arguments, &args); err != nil || strings.TrimSpace(args.Query) == "" {
					p.recordRecallFailure(call.TurnID, "invalid_arguments", strings.TrimSpace(args.Query), "", "", time.Time{}, time.Time{}, args.Limit, false, "")
					return sdk.ToolResult{}, fmt.Errorf("query is required")
				}
				if args.Limit <= 0 {
					args.Limit = p.cfg.LongTerm.RecallLimit
				}
				scope, err := allowedScope(call.Conversation.ID, args.Scope)
				if err != nil {
					p.recordRecallFailure(call.TurnID, "invalid_scope", strings.TrimSpace(args.Query), "", args.Kind, time.Time{}, time.Time{}, args.Limit, false, "")
					return sdk.ToolResult{}, err
				}
				status := strings.ToLower(strings.TrimSpace(args.Status))
				if status == "" {
					status = store.MemoryStatusActive
				}
				since, err := parseMemoryToolTime(args.Since, "since")
				if err != nil {
					p.recordRecallFailure(call.TurnID, "invalid_time", strings.TrimSpace(args.Query), status, args.Kind, time.Time{}, time.Time{}, args.Limit, false, "")
					return sdk.ToolResult{}, err
				}
				until, err := parseMemoryToolTime(args.Until, "until")
				if err != nil {
					p.recordRecallFailure(call.TurnID, "invalid_time", strings.TrimSpace(args.Query), status, args.Kind, since, time.Time{}, args.Limit, false, "")
					return sdk.ToolResult{}, err
				}
				query := strings.TrimSpace(args.Query)
				limit := p.cappedRecallLimit(args.Limit)
				fetchLimit := limit
				const maxRecallPrefetchLimit = 500
				var search store.MemorySearchResult
				var safeItems []store.MemoryItemRecord
				unsafeIDs := make(map[string]bool)
				prefetchTruncated := false
				for {
					result, searchErr := p.store.SearchMemoryItems(store.MemorySearchOptions{
						Scope:      scope,
						Query:      query,
						Kind:       strings.TrimSpace(args.Kind),
						Status:     status,
						Since:      since,
						Until:      until,
						Limit:      fetchLimit,
						Diagnostic: true,
					})
					if searchErr != nil {
						p.recordRecallFailure(call.TurnID, memoryRecallErrorCode(searchErr), query, status,
							strings.TrimSpace(args.Kind), since, until, limit, result.Degraded, result.DegradedReason)
						if result.Degraded {
							p.logger.Warn("memory recall degraded and fallback failed", "reason", result.DegradedReason)
						}
						return sdk.ToolResult{}, searchErr
					}
					search = result
					unsafeIDs = make(map[string]bool)
					safeItems = make([]store.MemoryItemRecord, 0, len(result.Items))
					for _, item := range result.Items {
						if unsafeMemoryText(item.Content) {
							unsafeIDs[item.ID] = true
							continue
						}
						safeItems = append(safeItems, item)
					}
					if len(safeItems) >= limit || len(result.Items) < fetchLimit {
						break
					}
					if fetchLimit >= maxRecallPrefetchLimit {
						prefetchTruncated = true
						break
					}
					nextLimit := fetchLimit * 2
					if nextLimit <= fetchLimit {
						nextLimit = fetchLimit + 1
					}
					if nextLimit > maxRecallPrefetchLimit {
						nextLimit = maxRecallPrefetchLimit
					}
					fetchLimit = nextLimit
				}
				if search.Degraded {
					p.tracker.Inc("recall_degraded", 1)
					p.logger.Warn("memory recall degraded", "reason", search.DegradedReason)
				}
				if len(unsafeIDs) > 0 {
					p.tracker.Inc("recall_filtered_unsafe", int64(len(unsafeIDs)))
				}
				if len(safeItems) > limit {
					safeItems = safeItems[:limit]
				}
				limitIDs := make(map[string]bool, len(safeItems))
				for _, item := range safeItems {
					limitIDs[item.ID] = true
				}
				items := p.capRecallItemsByBudget(safeItems)
				diag := memoryRecallDiagnostic(query, status, strings.TrimSpace(args.Kind), since, until, limit, search, items, unsafeIDs, limitIDs)
				if prefetchTruncated {
					diag.CandidateTruncated = true
				}
				if len(items) == 0 {
					diag.ZeroResult = true
					p.recordRecall(call.TurnID, nil, diag)
					p.tracker.Inc("recall_misses", 1)
					result := sdk.Text("没想起来相关的事。别硬编，可以自然地问一句或承认走神。")
					if search.Degraded {
						result.Meta = map[string]string{"recall_degraded": search.DegradedReason}
					}
					return result, nil
				}
				ids := make([]string, 0, len(items))
				lines := make([]string, 0, len(items))
				for _, it := range items {
					ids = append(ids, it.ID)
					lines = append(lines, fmt.Sprintf("[%s] %s", it.Kind, it.Content))
				}
				p.recordRecall(call.TurnID, ids, diag)
				p.tracker.Inc("recall_items", int64(len(ids)))
				encoded, _ := json.Marshal(ids)
				meta := map[string]string{"recalled_memory_ids": string(encoded)}
				if search.Degraded {
					meta["recall_degraded"] = search.DegradedReason
				}
				return sdk.ToolResult{
					Text: strings.Join(lines, "\n"),
					Meta: meta,
				}, nil
			},
		},
		{
			Name:    "memory_save",
			Summary: "保存一条长期记忆（fact/preference/episode/profile）；当用户明确要求记住某事或出现值得长期保存的信息时使用",
			Schema: json.RawMessage(`{"type":"object","properties":{` +
				`"content":{"type":"string","description":"要保存的内容"},` +
				`"kind":{"type":"string","description":"fact/preference/episode/profile，默认 fact"},` +
				`"tags":{"type":"array","items":{"type":"string"}},` +
				`"scope":{"type":"string","description":"可选：当前会话 ID 或 global"}},"required":["content"]}`),
			Execute: func(ctx context.Context, call sdk.ToolCall) (sdk.ToolResult, error) {
				p.tracker.Inc("tool_save_calls", 1)
				p.tracker.Touch()
				if p.store == nil {
					return sdk.ToolResult{}, fmt.Errorf("memory store is not configured")
				}
				var args struct {
					Content string   `json:"content"`
					Kind    string   `json:"kind"`
					Tags    []string `json:"tags"`
					Scope   string   `json:"scope"`
				}
				if err := json.Unmarshal(call.Arguments, &args); err != nil || strings.TrimSpace(args.Content) == "" {
					return sdk.ToolResult{}, fmt.Errorf("content is required")
				}
				if unsafeMemoryText(args.Content) {
					p.tracker.Inc("blocked_input", 1)
					return sdk.ToolResult{}, fmt.Errorf("memory content looks sensitive or prompt-injected; refusing to save")
				}
				if strings.TrimSpace(args.Kind) == "" {
					args.Kind = store.MemoryKindFact
				}
				scope, err := allowedScope(call.Conversation.ID, args.Scope)
				if err != nil {
					return sdk.ToolResult{}, err
				}
				if scope == "global" && !call.Actor.IsAdmin {
					return sdk.ToolResult{}, fmt.Errorf("writing global memory requires an administrator")
				}
				sourceSeq := 0
				if call.EventID != "" {
					sourceSeq, err = p.store.FindConversationMessageSeq(string(call.Conversation.ID), string(call.EventID), "user")
					if err != nil {
						return sdk.ToolResult{}, err
					}
				}
				observedAt := p.now()
				record := store.MemoryItemRecord{
					Scope:            scope,
					Kind:             args.Kind,
					Content:          strings.TrimSpace(args.Content),
					Tags:             args.Tags,
					Source:           "explicit",
					Confidence:       0.9,
					Strength:         1,
					Status:           store.MemoryStatusActive,
					SourceEventID:    string(call.EventID),
					SourceMessageSeq: sourceSeq,
					WriteSource:      "explicit",
					ObservedAt:       observedAt,
					UpdatedAt:        observedAt,
					CreatedAt:        observedAt,
				}
				var id string
				if writer, ok := p.store.(auditedMemoryWriter); ok {
					id, _, err = writer.SaveMemoryItemAudited(record, sdk.CognitiveAuditOptions{
						Action:           "save",
						Scope:            scope,
						ActorID:          string(call.Actor.ID),
						ActorIsAdmin:     call.Actor.IsAdmin,
						Reason:           "memory_save",
						SourceEventID:    string(call.EventID),
						SourceMessageSeq: sourceSeq,
					})
				} else {
					id, err = p.store.SaveMemoryItem(record)
				}
				if err != nil {
					return sdk.ToolResult{}, err
				}
				return sdk.Text("已保存记忆 " + id), nil
			},
		},
	}
}

func parseMemoryToolTime(value, name string) (time.Time, error) {
	value = strings.TrimSpace(value)
	if value == "" {
		return time.Time{}, nil
	}
	parsed, err := time.Parse(time.RFC3339Nano, value)
	if err != nil {
		return time.Time{}, fmt.Errorf("%s must be an RFC3339 timestamp: %w", name, err)
	}
	return parsed, nil
}

func (p *Plugin) cappedRecallLimit(limit int) int {
	if limit <= 0 {
		limit = p.cfg.LongTerm.RecallLimit
	}
	if limit > p.cfg.LongTerm.RecallLimit {
		// 显式工具允许适当扩大，但保留硬上限防止 prompt/数据库查询滥用。
		max := p.cfg.LongTerm.RecallLimit * 2
		if max < p.cfg.LongTerm.RecallLimit {
			max = p.cfg.LongTerm.RecallLimit
		}
		if limit > max {
			limit = max
		}
	}
	return limit
}

func (p *Plugin) capRecallItemsByBudget(items []store.MemoryItemRecord) []store.MemoryItemRecord {
	budget := p.cfg.LongTerm.RecallBudgetTokens
	if budget <= 0 || len(items) == 0 {
		return items
	}
	out := make([]store.MemoryItemRecord, 0, len(items))
	used := 0
	for _, it := range items {
		t := estimateTokens(it.Content)
		if len(out) > 0 && used+t > budget {
			break
		}
		out = append(out, it)
		used += t
	}
	return out
}

func (p *Plugin) recordRecallFailure(turnID sdk.TurnID, code, query, status, kind string, since, until time.Time, limit int, degraded bool, degradedReason string) {
	p.tracker.Inc("recall_errors", 1)
	if degraded {
		p.tracker.Inc("recall_degraded", 1)
	}
	p.recordRecall(turnID, nil, &sdk.TraceMemoryRecall{
		QueryHash: memoryQueryHash(query), QueryRunes: utf8.RuneCountInString(strings.TrimSpace(query)),
		Kind: kind, Status: status, Since: since, Until: until, Limit: limit,
		Degraded: degraded, DegradedReason: degradedReason, Error: code,
	})
}

func memoryRecallErrorCode(err error) string {
	if err == nil {
		return ""
	}
	message := strings.ToLower(err.Error())
	switch {
	case strings.Contains(message, "memory query") || strings.Contains(message, "invalid control characters"):
		return "invalid_query"
	case strings.Contains(message, "invalid memory kind") || strings.Contains(message, "invalid memory status") ||
		strings.Contains(message, "invalid memory time range"):
		return "invalid_filter"
	case strings.Contains(message, "memory scope"):
		return "invalid_scope"
	default:
		return "store_error"
	}
}

func memoryQueryHash(query string) string {
	sum := sha256.Sum256([]byte(strings.TrimSpace(query)))
	return hex.EncodeToString(sum[:])[:12]
}

func memoryRecallDiagnostic(query, status, kind string, since, until time.Time, limit int,
	search store.MemorySearchResult, selected []store.MemoryItemRecord, unsafeIDs, limitIDs map[string]bool) *sdk.TraceMemoryRecall {
	diag := &sdk.TraceMemoryRecall{
		QueryHash: memoryQueryHash(query), QueryRunes: utf8.RuneCountInString(strings.TrimSpace(query)),
		Kind: kind, Status: status, Since: since, Until: until, Limit: limit,
		Degraded: search.Degraded, DegradedReason: search.DegradedReason,
		CandidateTruncated: search.CandidatesTruncated,
		ZeroResult:         len(selected) == 0,
		Candidates:         make([]sdk.TraceMemoryCandidate, 0, len(search.Candidates)+len(selected)),
	}
	selectedIDs := make(map[string]bool, len(selected))
	for _, item := range selected {
		selectedIDs[item.ID] = true
	}
	if len(search.Candidates) == 0 {
		for _, item := range search.Items {
			selectedFlag := selectedIDs[item.ID]
			reason := "selected"
			if unsafeIDs[item.ID] {
				selectedFlag = false
				reason = "filtered_unsafe"
			} else if !limitIDs[item.ID] {
				selectedFlag = false
				reason = "filtered_limit"
			} else if !selectedFlag {
				reason = "filtered_budget"
			}
			diag.Candidates = append(diag.Candidates, sdk.TraceMemoryCandidate{
				ID: item.ID, Kind: item.Kind, Status: item.Status, Source: item.Source,
				SourceEventID: item.SourceEventID, SourceMessageSeq: item.SourceMessageSeq,
				WriteSource: item.WriteSource, ObservedAt: item.ObservedAt, Score: item.Score,
				ScoreKind: "store_score", Selected: selectedFlag, FilterReason: reason,
			})
		}
		return diag
	}
	for _, candidate := range search.Candidates {
		mapped := sdk.TraceMemoryCandidate{
			ID: candidate.ID, Kind: candidate.Kind, Status: candidate.Status, Source: candidate.Source,
			SourceEventID: candidate.SourceEventID, SourceMessageSeq: candidate.SourceMessageSeq,
			WriteSource: candidate.WriteSource, ObservedAt: candidate.ObservedAt, Score: candidate.Score,
			ScoreKind: candidate.ScoreKind, Selected: candidate.Selected, FilterReason: candidate.FilterReason,
		}
		if mapped.Selected && unsafeIDs[mapped.ID] {
			mapped.Selected = false
			mapped.FilterReason = "filtered_unsafe"
		} else if mapped.Selected && !limitIDs[mapped.ID] {
			mapped.Selected = false
			mapped.FilterReason = "filtered_limit"
		} else if mapped.Selected && !selectedIDs[mapped.ID] {
			mapped.Selected = false
			mapped.FilterReason = "filtered_budget"
		}
		diag.Candidates = append(diag.Candidates, mapped)
	}
	return diag
}

func (p *Plugin) recordRecall(turnID sdk.TurnID, ids []string, diag *sdk.TraceMemoryRecall) {
	if turnID == "" || (len(ids) == 0 && diag == nil) {
		return
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if rec := p.recalls[turnID]; rec != nil {
		rec.ids = appendUniqueStrings(rec.ids, ids...)
		if diag != nil {
			rec.diag = diag
		}
		rec.at = p.now()
	} else {
		p.recalls[turnID] = &recallRecord{ids: append([]string(nil), ids...), diag: diag, at: p.now()}
	}
	cutoff := p.now().Add(-time.Hour)
	for id, rec := range p.recalls {
		if rec != nil && rec.at.Before(cutoff) {
			delete(p.recalls, id)
		}
	}
}

func (p *Plugin) applyRecallFeedback(turn *sdk.Turn, res sdk.TurnResult, trace *sdk.Trace) {
	key := turn.ID
	if key == "" {
		key = res.TurnID
	}
	if key == "" {
		return
	}
	p.mu.Lock()
	rec := p.recalls[key]
	delete(p.recalls, key)
	p.mu.Unlock()
	if rec == nil {
		return
	}
	if trace != nil {
		if rec.diag != nil {
			trace.MemoryRecall = rec.diag
		}
		if len(rec.ids) > 0 {
			trace.RecalledMemoryIDs = appendUniqueStrings(trace.RecalledMemoryIDs, rec.ids...)
		}
	}
	if len(rec.ids) == 0 || res.Err != nil || p.store == nil || trace == nil || !hasSuccessfulDownstreamTool(trace.Tools) {
		return
	}
	strengthDelta, salienceDelta := memoryFeedbackDeltas(turn, trace)
	feedbackAt := p.now()
	for _, id := range rec.ids {
		var err error
		if clocked, ok := p.store.(interface {
			RecordMemoryFeedbackAt(string, bool, float64, float64, time.Time) error
		}); ok {
			err = clocked.RecordMemoryFeedbackAt(id, true, strengthDelta, salienceDelta, feedbackAt)
		} else {
			err = p.store.RecordMemoryFeedback(id, true, strengthDelta, salienceDelta)
		}
		if err != nil {
			p.tracker.Inc("memory_feedback_errors", 1)
			p.logger.Debug("record memory feedback failed", "memory_id", id, "error", err)
			continue
		}
		p.tracker.Inc("memory_feedback_success", 1)
	}
}

// memoryFeedbackDeltas 把回合情绪快照映射成记忆反馈权重。无情绪快照时保持
// 兼容路径的固定增量；有快照时，高唤醒/高显著度的事件获得更高的 emotional_salience，
// 但成功使用的 strength 增量保持不变，避免把“情绪强烈”误当成“工具链更有效”。
func memoryFeedbackDeltas(turn *sdk.Turn, trace *sdk.Trace) (strengthDelta, salienceDelta float64) {
	strengthDelta = 0.15
	salienceDelta = 0.05

	var best sdk.EmotionState
	haveState := false
	bestIntensity := -1.0
	consider := func(state *sdk.EmotionState) {
		if state == nil {
			return
		}
		v := math.Abs(finiteClamp(state.Valence, -1, 1))
		a := finiteClamp(state.Arousal, 0, 1)
		d := math.Abs(finiteClamp(state.Dominance, -1, 1))
		computed := clampFloat(0.45*v+0.35*a+0.20*d, 0, 1)
		intensity := math.Max(finiteClamp(state.Intensity, 0, 1), computed)
		if !haveState || intensity > bestIntensity {
			best = *state
			bestIntensity = intensity
			haveState = true
		}
	}
	if turn != nil {
		consider(turn.Emotion)
	}
	if trace != nil {
		consider(trace.EmotionBefore)
		consider(trace.EmotionAfter)
	}
	if !haveState {
		return strengthDelta, salienceDelta
	}

	arousal := finiteClamp(best.Arousal, 0, 1)
	salienceDelta = 0.05 + 0.20*bestIntensity + 0.10*arousal
	if salienceDelta > 0.40 {
		salienceDelta = 0.40
	}
	return strengthDelta, salienceDelta
}

// finiteClamp 把非法浮点输入（NaN/Inf）视为中性 0，避免它们通过下限映射放大强度。
func finiteClamp(v, lo, hi float64) float64 {
	if math.IsNaN(v) || math.IsInf(v, 0) {
		return 0
	}
	return clampFloat(v, lo, hi)
}

func clampFloat(v, lo, hi float64) float64 {
	if math.IsNaN(v) || v < lo {
		return lo
	}
	if v > hi {
		return hi
	}
	return v
}

func hasSuccessfulDownstreamTool(tools []sdk.TraceTool) bool {
	seenRecall := false
	for _, tool := range tools {
		if tool.Name == "memory_recall" {
			if tool.OK {
				seenRecall = true
			}
			continue
		}
		if seenRecall && tool.OK {
			return true
		}
	}
	return false
}

func appendUniqueStrings(dst []string, src ...string) []string {
	seen := make(map[string]bool, len(dst))
	for _, s := range dst {
		seen[s] = true
	}
	for _, s := range src {
		if s != "" && !seen[s] {
			dst = append(dst, s)
			seen[s] = true
		}
	}
	return dst
}

// ConversationExport 是可序列化的会话归档导出。
type ConversationExport struct {
	ConversationID string                            `json:"conversation_id"`
	State          store.ConversationStateRecord     `json:"state"`
	Messages       []store.ConversationMessageRecord `json:"messages"`
	ExportedAt     time.Time                         `json:"exported_at"`
}

// ExportConversation 导出摘要水位与仍然保留的原始消息，不修改数据。
func (p *Plugin) ExportConversation(ctx context.Context, convID sdk.ConversationID) (ConversationExport, error) {
	if p.store == nil {
		return ConversationExport{}, fmt.Errorf("memory store is not configured")
	}
	if convID == "" {
		return ConversationExport{}, fmt.Errorf("conversation id is required")
	}
	state, err := p.store.GetConversationState(string(convID))
	if err != nil {
		return ConversationExport{}, err
	}
	messages, err := p.store.ListConversationMessages(string(convID))
	if err != nil {
		return ConversationExport{}, err
	}
	return ConversationExport{
		ConversationID: string(convID),
		State:          state,
		Messages:       messages,
		ExportedAt:     p.now(),
	}, nil
}

// CompactionResult 描述一次显式原始消息压缩结果。
type CompactionResult struct {
	ConversationID string `json:"conversation_id"`
	RequestedUpTo  uint64 `json:"requested_up_to"`
	CompactedUpTo  uint64 `json:"compacted_up_to"`
	Protected      bool   `json:"protected"`
	Deleted        int64  `json:"deleted"`
}

// CompactConversation 只删除已被滚动摘要覆盖的原始消息。请求水位超过 summary_upto 时
// 会被保护性截断到 summary_upto，避免破坏尚未摘要的原文；不会删除任何长期记忆条目。
func (p *Plugin) CompactConversation(ctx context.Context, convID sdk.ConversationID, requestedUpTo uint64) (CompactionResult, error) {
	if p.store == nil {
		return CompactionResult{}, fmt.Errorf("memory store is not configured")
	}
	if convID == "" {
		return CompactionResult{}, fmt.Errorf("conversation id is required")
	}
	state, err := p.store.GetConversationState(string(convID))
	if err != nil {
		return CompactionResult{}, err
	}
	result := CompactionResult{
		ConversationID: string(convID),
		RequestedUpTo:  requestedUpTo,
		CompactedUpTo:  state.SummaryUpTo,
	}
	if requestedUpTo < result.CompactedUpTo {
		result.CompactedUpTo = requestedUpTo
	}
	if requestedUpTo > state.SummaryUpTo {
		result.Protected = true
	}
	if result.CompactedUpTo == 0 {
		return result, nil
	}
	deleted, err := p.store.DeleteConversationMessagesUpTo(string(convID), result.CompactedUpTo)
	if err != nil {
		return result, err
	}
	result.Deleted = deleted

	p.mu.Lock()
	if st := p.states[convID]; st != nil {
		st.recent = removeEntriesUpTo(st.recent, result.CompactedUpTo)
		st.pending = removeEntriesUpTo(st.pending, result.CompactedUpTo)
		// 显式 compaction 后清空临时场景；长期条目与工具统计仍保留，加热项由 TTL 控制。
		st.scene = ""
		st.topicTokens = nil
		st.topicChangedAt = time.Time{}
		st.updatedAt = p.now()
	}
	p.mu.Unlock()
	p.tracker.Inc("compactions", 1)
	return result, nil
}

func removeEntriesUpTo(in []entry, upto uint64) []entry {
	out := in[:0]
	for _, e := range in {
		// 未归档条目（archiveSeq=0）不属于持久化 compaction 水位空间，必须保留。
		if e.archiveSeq == 0 || e.archiveSeq > upto {
			out = append(out, e)
		}
	}
	return out
}

// allowedScope 把工具参数中的 scope 限制为当前会话或 global，防止跨会话越权读写。
func allowedScope(current sdk.ConversationID, requested string) (string, error) {
	requested = strings.TrimSpace(requested)
	if requested == "" {
		requested = string(current)
	}
	if requested == "" {
		return "", fmt.Errorf("scope is required")
	}
	if requested == "global" || requested == string(current) {
		return requested, nil
	}
	return "", fmt.Errorf("scope %q is not allowed; use the current conversation or \"global\"", requested)
}

// bigramSet 把文本拆成用于粗粒度匹配和话题判断的 token：ASCII 词与 CJK 双字组合。
func bigramSet(text string) map[string]bool {
	set := make(map[string]bool)
	runes := []rune(strings.ToLower(text))
	var ascii []rune
	flushASCII := func() {
		if len(ascii) >= 2 {
			set[string(ascii)] = true
		}
		ascii = ascii[:0]
	}
	for i, r := range runes {
		if r >= 'a' && r <= 'z' || r >= '0' && r <= '9' {
			ascii = append(ascii, r)
		} else {
			flushASCII()
		}
		if r >= 0x4e00 && r <= 0x9fff && i+1 < len(runes) {
			next := runes[i+1]
			if next >= 0x4e00 && next <= 0x9fff {
				set[string([]rune{r, next})] = true
			}
		}
	}
	flushASCII()
	return set
}

func overlapCount(a, b map[string]bool) int {
	if len(a) > len(b) {
		a, b = b, a
	}
	count := 0
	for k := range a {
		if b[k] {
			count++
		}
	}
	return count
}

func summaryLabel(kind string) string {
	if kind == "group" {
		return "群聊总结："
	}
	return "对话总结："
}

func truncateRunes(s string, n int) string {
	if n <= 0 {
		return s
	}
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	return string(r[:n])
}

func eventText(ev sdk.Event) string {
	var b strings.Builder
	for _, part := range ev.Parts {
		if part.Type == sdk.PartText {
			b.WriteString(part.Text)
		}
	}
	return strings.TrimSpace(b.String())
}

// Report 实现 sdk.Reporter。
func (p *Plugin) Report(ctx context.Context) sdk.ModuleReport {
	report := p.tracker.Report()
	p.mu.Lock()
	conversations := len(p.states)
	recent := 0
	pending := 0
	summaries := 0
	summaryAttempts := int64(0)
	summarySuccesses := int64(0)
	summaryFailures := int64(0)
	summaryConsecutiveFailures := 0
	summaryPendingTokens := 0
	var latestFailureAt time.Time
	latestFailureCode := ""
	var latestSuccessAt time.Time
	latestRatio := 0.0
	latestDurationMS := int64(0)
	for _, st := range p.states {
		recent += len(st.recent)
		pending += len(st.pending)
		summaryPendingTokens += entryTokens(st.pending)
		summaryAttempts += st.summaryAttempts
		summarySuccesses += st.summarySuccesses
		summaryFailures += st.summaryFailures
		if st.summaryConsecutiveFail > summaryConsecutiveFailures {
			summaryConsecutiveFailures = st.summaryConsecutiveFail
		}
		if !st.lastSummaryFailureAt.IsZero() && st.lastSummaryFailureAt.After(latestFailureAt) {
			latestFailureAt = st.lastSummaryFailureAt
			latestFailureCode = st.lastSummaryFailureCode
		}
		if !st.lastSummarySuccessAt.IsZero() && !st.lastSummarySuccessAt.Before(latestSuccessAt) {
			latestSuccessAt = st.lastSummarySuccessAt
			latestRatio = st.lastSummaryRatio
			latestDurationMS = st.lastSummaryDurationMS
		}
		if st.summary != "" {
			summaries++
		}
	}
	failureCodes := make(map[string]int64, len(p.summaryFailure))
	for code, count := range p.summaryFailure {
		failureCodes[code] = count
	}
	p.mu.Unlock()
	report.Details = map[string]any{
		"conversations":                conversations,
		"recent_entries":               recent,
		"pending":                      pending,
		"pending_summary_tokens":       summaryPendingTokens,
		"summaries":                    summaries,
		"summary_attempts":             summaryAttempts,
		"summary_successes":            summarySuccesses,
		"summary_failures":             summaryFailures,
		"summary_consecutive_failures": summaryConsecutiveFailures,
		"summary_last_failure_code":    latestFailureCode,
		"summary_last_failure_at":      latestFailureAt,
		"summary_last_compressed_at":   latestSuccessAt,
		"summary_last_ratio":           latestRatio,
		"summary_last_duration_ms":     latestDurationMS,
		"summary_failure_codes":        failureCodes,
		"archive":                      p.store != nil,
		"save_all":                     p.cfg.LongTerm.SaveAll,
		"recall_limit":                 p.cfg.LongTerm.RecallLimit,
		"recall_budget_tokens":         p.cfg.LongTerm.RecallBudgetTokens,
		"hot_memories_max":             p.cfg.Hot.MaxMemories,
		"hot_tools_max":                p.cfg.Hot.MaxTools,
		"hot_ttl_minutes":              p.cfg.Hot.TTLMinutes,
	}
	return report
}

var _ sdk.Plugin = (*Plugin)(nil)
var _ sdk.Reporter = (*Plugin)(nil)
var _ sdk.Observer = (*Plugin)(nil)
var _ sdk.ContextProvider = (*Plugin)(nil)
var _ sdk.ToolProvider = (*Plugin)(nil)
var _ sdk.TurnHook = (*Plugin)(nil)
var _ sdk.WorkingSetProvider = (*Plugin)(nil)
var _ sdk.WorkingSetReadOnlyView = (*Plugin)(nil)
var _ sdk.SummaryHealthView = (*Plugin)(nil)
