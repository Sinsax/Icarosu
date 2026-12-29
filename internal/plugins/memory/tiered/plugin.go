package tiered

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"sort"
	"strings"
	"sync"
	"time"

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
	GetConversationState(conversationID string) (store.ConversationStateRecord, error)
	SaveConversationState(state store.ConversationStateRecord) error

	SaveMemoryItem(store.MemoryItemRecord) (string, error)
	FindMemoryItems(scope, query, kind string, limit int) ([]store.MemoryItemRecord, error)
	ListAllMemoryItems(scope string) ([]store.MemoryItemRecord, error)
	RecordMemoryFeedback(id string, success bool, strengthDelta, salienceDelta float64) error

	RecordToolUsage(scope, tool string, success bool, at time.Time) error
	ListToolUsage(scope string, limit int) ([]store.ToolUsageRecord, error)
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
	seq       uint64
	eventID   sdk.EventID
	actor     string
	actorID   sdk.ActorID
	role      string
	text      string
	createdAt time.Time
}

type conversationState struct {
	loaded         bool
	kind           string
	recent         []entry
	pending        []entry
	summary        string
	summaryUpTo    uint64
	scene          string
	topicTokens    map[string]bool
	topicChangedAt time.Time
	inflight       bool
	localSeq       uint64
	updatedAt      time.Time
}

type recallRecord struct {
	ids []string
	at  time.Time
}

const assistantName = "助手"

type Plugin struct {
	store   Store
	llm     sdk.LLM
	clock   sdk.Clock
	logger  *slog.Logger
	tracker *observe.Tracker
	cfg     Config

	mu      sync.Mutex
	states  map[sdk.ConversationID]*conversationState
	recalls map[sdk.TurnID]*recallRecord
	closed  bool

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
		store:   st,
		llm:     llm,
		clock:   clock,
		logger:  logger,
		tracker: observe.New("memory.tiered", "plugin"),
		cfg:     normalizeConfig(cfg),
		states:  make(map[sdk.ConversationID]*conversationState),
		recalls: make(map[sdk.TurnID]*recallRecord),
		baseCtx: baseCtx,
		cancel:  cancel,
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
		return
	}
	e := entry{
		seq:       seq,
		eventID:   ev.ID,
		actor:     ev.Actor.Name,
		actorID:   ev.Actor.ID,
		role:      "user",
		text:      text,
		createdAt: now,
	}
	if p.containsLocked(st, e) {
		p.mu.Unlock()
		return
	}
	if e.seq == 0 {
		st.localSeq++
		e.seq = st.localSeq
	}
	if e.seq > st.localSeq {
		st.localSeq = e.seq
	}
	p.updateTopicLocked(st, text, now)
	p.appendRecentLocked(st, e, p.profileForEvent(ev))
	st.updatedAt = now
	p.mu.Unlock()

	p.triggerSummary(conv)
}

// BeforeTurn 尝试恢复/重试积压摘要，不修改当前回合决策。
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
	if turn == nil || res.Err != nil || turn.Event.Conversation.ID == "" {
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
		seq := p.archiveMessage(conv, eventID, assistantName, "", "assistant", text, now)
		p.mu.Lock()
		st := p.stateLocked(conv)
		if st.kind == "" {
			st.kind = kind
		}
		e := entry{
			seq:       seq,
			eventID:   sdk.EventID(eventID),
			actor:     assistantName,
			role:      "assistant",
			text:      text,
			createdAt: now,
		}
		if !p.containsLocked(st, e) {
			if e.seq == 0 {
				st.localSeq++
				e.seq = st.localSeq
			}
			if e.seq > st.localSeq {
				st.localSeq = e.seq
			}
			p.appendRecentLocked(st, e, p.profileForKind(st.kind))
			st.updatedAt = now
		}
		p.mu.Unlock()
		p.tracker.Inc("assistant_recorded", 1)
		p.tracker.Touch()
	}

	trace := turn.Trace
	if trace == nil {
		trace = res.Trace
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
		st.updatedAt = stateRec.UpdatedAt
		if uint64(stateRec.SummaryUpTo) > st.localSeq {
			st.localSeq = uint64(stateRec.SummaryUpTo)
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
		e := entry{
			seq:       uint64(msg.Seq),
			eventID:   sdk.EventID(msg.EventID),
			actor:     msg.ActorName,
			actorID:   sdk.ActorID(msg.ActorID),
			role:      role,
			text:      msg.Content,
			createdAt: msg.CreatedAt,
		}
		if e.seq > st.localSeq {
			st.localSeq = e.seq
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

	p.triggerSummary(conv)
}

func (p *Plugin) containsLocked(st *conversationState, e entry) bool {
	for _, existing := range st.recent {
		if e.seq > 0 && existing.seq == e.seq {
			return true
		}
		if e.eventID != "" && existing.eventID == e.eventID && existing.role == e.role {
			return true
		}
	}
	for _, existing := range st.pending {
		if e.seq > 0 && existing.seq == e.seq {
			return true
		}
		if e.eventID != "" && existing.eventID == e.eventID && existing.role == e.role {
			return true
		}
	}
	return false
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
	pendingTokens := entryTokens(st.pending)
	should := len(st.pending) >= prof.CompressAfterMessages ||
		pendingTokens >= prof.CompressAfterTokens ||
		len(st.pending) >= prof.PendingMax
	if !should {
		p.mu.Unlock()
		return
	}
	batch := append([]entry(nil), st.pending...)
	if prof.PendingMax > 0 && len(batch) > prof.PendingMax {
		batch = batch[:prof.PendingMax]
	}
	st.inflight = true
	p.wg.Add(1)
	p.mu.Unlock()

	go p.summarize(conv, batch)
}

func (p *Plugin) summarize(conv sdk.ConversationID, batch []entry) {
	defer p.wg.Done()
	p.mu.Lock()
	st := p.states[conv]
	kind := ""
	prof := p.cfg.Profiles["group"]
	if st != nil {
		kind = st.kind
		prof = p.profileForKind(st.kind)
	}
	p.mu.Unlock()

	ctx, cancel := context.WithTimeout(p.baseCtx, 20*time.Second)
	defer cancel()
	lines := make([]string, 0, len(batch))
	for _, e := range batch {
		lines = append(lines, formatSpeaker(e.actor, e.actorID)+": "+e.text)
	}
	systemPrompt := fmt.Sprintf("你是对话总结助手。把已有摘要与新增对话合并成一份简洁中文摘要，只输出摘要正文，控制在约 %d token 内。", prof.SummaryTokens)
	if kind == "group" {
		systemPrompt = fmt.Sprintf("你是群聊总结助手。把已有摘要与新增对话合并成一份简洁中文摘要，只输出摘要正文，控制在约 %d token 内。", prof.SummaryTokens)
	}
	userPrompt := "新增对话：\n" + strings.Join(lines, "\n")

	p.mu.Lock()
	previous := ""
	if st != nil {
		previous = st.summary
	}
	p.mu.Unlock()
	if previous != "" {
		userPrompt = "已有摘要：\n" + previous + "\n\n" + userPrompt
	}

	summary, err := p.llm.Chat(ctx, []sdk.Message{
		{Role: "system", Content: systemPrompt},
		{Role: "user", Content: userPrompt},
	})
	if err != nil {
		p.finishSummaryFailure(conv, err)
		return
	}
	summary = strings.TrimSpace(summary)
	if summary == "" {
		p.finishSummaryFailure(conv, errors.New("summarizer returned empty summary"))
		return
	}
	summary = truncateRunes(summary, prof.SummaryTokens*3)

	p.mu.Lock()
	st = p.states[conv]
	if st == nil {
		p.mu.Unlock()
		return
	}
	lastSeq := batch[len(batch)-1].seq
	if lastSeq == 0 {
		lastSeq = st.localSeq
	}
	if lastSeq < st.summaryUpTo {
		lastSeq = st.summaryUpTo
	}
	now := p.now()
	if p.store != nil {
		if err := p.store.SaveConversationState(store.ConversationStateRecord{
			ConversationID: string(conv),
			Kind:           st.kind,
			Summary:        summary,
			SummaryUpTo:    lastSeq,
			UpdatedAt:      now,
		}); err != nil {
			st.inflight = false
			p.mu.Unlock()
			p.finishSummaryFailure(conv, err)
			return
		}
	}
	st.summary = summary
	st.summaryUpTo = lastSeq
	if len(st.pending) >= len(batch) {
		st.pending = append([]entry(nil), st.pending[len(batch):]...)
	} else {
		st.pending = nil
	}
	st.inflight = false
	st.updatedAt = now
	p.mu.Unlock()

	p.tracker.Inc("summaries", 1)
	p.tracker.Touch()
	p.logger.Debug("memory summarized", "conversation_id", string(conv), "summary_upto", lastSeq)
	// 重启/flush 后同一次水位可能仍有后续消息积压，成功后继续按水位压缩。
	p.triggerSummary(conv)
}

func (p *Plugin) finishSummaryFailure(conv sdk.ConversationID, err error) {
	p.mu.Lock()
	if st := p.states[conv]; st != nil {
		st.inflight = false
	}
	p.mu.Unlock()
	p.tracker.Inc("summarize_errors", 1)
	p.tracker.SetError(err)
	p.logger.Warn("memory summarize failed; pending retained for retry", "conversation_id", string(conv), "error", err)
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
			Source:   "memory.summary",
			Role:     "system",
			Content:  summaryLabel(turn.Event.Conversation.Kind) + summary,
			Priority: 55,
		})
	}
	if len(recent) > 0 {
		lines := make([]string, 0, len(recent))
		currentEvent := turn.Event.ID
		for _, e := range recent {
			if e.eventID != "" && e.eventID == currentEvent {
				// 当前用户消息会由内核作为 user message 追加，上下文块中不重复。
				continue
			}
			lines = append(lines, formatSpeaker(e.actor, e.actorID)+": "+e.text)
		}
		if len(lines) > 0 {
			blocks = append(blocks, sdk.ContextBlock{
				Source:   "memory.recent",
				Role:     "system",
				Content:  "最近对话：\n" + strings.Join(lines, "\n"),
				Priority: 60,
			})
		}
	}
	return blocks, nil
}

// WorkingSet 返回当前会话的可重建工作区快照。
func (p *Plugin) WorkingSet(ctx context.Context, convID sdk.ConversationID) (sdk.WorkingSet, error) {
	if convID == "" {
		return sdk.WorkingSet{}, fmt.Errorf("conversation id is required")
	}
	p.ensureLoaded(convID, "")
	p.triggerSummary(convID)
	now := p.now()

	p.mu.Lock()
	st := p.states[convID]
	ws := sdk.WorkingSet{ConversationID: convID}
	var topicTokens map[string]bool
	var topicChangedAt time.Time
	if st != nil {
		prof := p.profileForKind(st.kind)
		p.trimRecentLocked(st, prof)
		ws.Summary = st.summary
		ws.SummaryUpTo = st.summaryUpTo
		ws.Scene = st.scene
		ws.UpdatedAt = st.updatedAt
		ws.Recent = make([]sdk.MessageSummary, 0, len(st.recent))
		for _, e := range st.recent {
			ws.Recent = append(ws.Recent, sdk.MessageSummary{
				Seq:       e.seq,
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
				`"kind":{"type":"string","description":"可选：fact/preference/event/summary"},` +
				`"limit":{"type":"integer","description":"返回条数，默认 5"},` +
				`"scope":{"type":"string","description":"可选：当前会话 ID 或 global"}},"required":["query"]}`),
			Execute: func(ctx context.Context, call sdk.ToolCall) (sdk.ToolResult, error) {
				p.tracker.Inc("tool_recall_calls", 1)
				p.tracker.Touch()
				if p.store == nil {
					return sdk.ToolResult{}, fmt.Errorf("memory store is not configured")
				}
				var args struct {
					Query string `json:"query"`
					Kind  string `json:"kind"`
					Limit int    `json:"limit"`
					Scope string `json:"scope"`
				}
				if err := json.Unmarshal(call.Arguments, &args); err != nil || strings.TrimSpace(args.Query) == "" {
					return sdk.ToolResult{}, fmt.Errorf("query is required")
				}
				if args.Limit <= 0 {
					args.Limit = p.cfg.LongTerm.RecallLimit
				}
				scope, err := allowedScope(call.Conversation.ID, args.Scope)
				if err != nil {
					return sdk.ToolResult{}, err
				}
				items, err := p.store.FindMemoryItems(
					scope,
					strings.TrimSpace(args.Query), strings.TrimSpace(args.Kind),
					p.cappedRecallLimit(args.Limit),
				)
				if err != nil {
					return sdk.ToolResult{}, err
				}
				items = p.capRecallItemsByBudget(items)
				if len(items) == 0 {
					p.tracker.Inc("recall_misses", 1)
					return sdk.Text("没想起来相关的事。别硬编，可以自然地问一句或承认走神。"), nil
				}
				ids := make([]string, 0, len(items))
				lines := make([]string, 0, len(items))
				for _, it := range items {
					ids = append(ids, it.ID)
					lines = append(lines, fmt.Sprintf("[%s] %s", it.Kind, it.Content))
				}
				p.recordRecall(call.TurnID, ids)
				p.tracker.Inc("recall_items", int64(len(ids)))
				encoded, _ := json.Marshal(ids)
				return sdk.ToolResult{
					Text: strings.Join(lines, "\n"),
					Meta: map[string]string{"recalled_memory_ids": string(encoded)},
				}, nil
			},
		},
		{
			Name:    "memory_save",
			Summary: "保存一条长期记忆（事实/偏好/事件等）；当用户明确要求记住某事或出现值得长期保存的信息时使用",
			Schema: json.RawMessage(`{"type":"object","properties":{` +
				`"content":{"type":"string","description":"要保存的内容"},` +
				`"kind":{"type":"string","description":"fact/preference/relationship/event，默认 fact"},` +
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
				if args.Kind == "" {
					args.Kind = "fact"
				}
				scope, err := allowedScope(call.Conversation.ID, args.Scope)
				if err != nil {
					return sdk.ToolResult{}, err
				}
				id, err := p.store.SaveMemoryItem(store.MemoryItemRecord{
					Scope:      scope,
					Kind:       args.Kind,
					Content:    strings.TrimSpace(args.Content),
					Tags:       args.Tags,
					Source:     "explicit",
					Confidence: 0.9,
					Strength:   1,
				})
				if err != nil {
					return sdk.ToolResult{}, err
				}
				return sdk.Text("已保存记忆 " + id), nil
			},
		},
	}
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

func (p *Plugin) recordRecall(turnID sdk.TurnID, ids []string) {
	if turnID == "" || len(ids) == 0 {
		return
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if rec := p.recalls[turnID]; rec != nil {
		rec.ids = appendUniqueStrings(rec.ids, ids...)
		rec.at = p.now()
	} else {
		p.recalls[turnID] = &recallRecord{ids: append([]string(nil), ids...), at: p.now()}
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
	if rec == nil || len(rec.ids) == 0 {
		return
	}
	if trace != nil {
		trace.RecalledMemoryIDs = appendUniqueStrings(trace.RecalledMemoryIDs, rec.ids...)
	}
	if p.store == nil || trace == nil || !hasSuccessfulDownstreamTool(trace.Tools) {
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
		if e.seq > upto {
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

func formatSpeaker(name string, id sdk.ActorID) string {
	name = strings.TrimSpace(name)
	id = sdk.ActorID(strings.TrimSpace(string(id)))
	switch {
	case name != "" && id != "":
		return name + "(" + string(id) + ")"
	case name != "":
		return name
	case id != "":
		return string(id)
	default:
		return "群友"
	}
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
	for _, st := range p.states {
		recent += len(st.recent)
		pending += len(st.pending)
		if st.summary != "" {
			summaries++
		}
	}
	p.mu.Unlock()
	report.Details = map[string]any{
		"conversations":        conversations,
		"recent_entries":       recent,
		"pending":              pending,
		"summaries":            summaries,
		"archive":              p.store != nil,
		"save_all":             p.cfg.LongTerm.SaveAll,
		"recall_limit":         p.cfg.LongTerm.RecallLimit,
		"recall_budget_tokens": p.cfg.LongTerm.RecallBudgetTokens,
		"hot_memories_max":     p.cfg.Hot.MaxMemories,
		"hot_tools_max":        p.cfg.Hot.MaxTools,
		"hot_ttl_minutes":      p.cfg.Hot.TTLMinutes,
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
