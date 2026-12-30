package attention

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"log/slog"
	"math/rand"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"icarosu/internal/observe"
	"icarosu/internal/sdk"
)

// PolicyVersion 标识当前注意力策略语义；Trace 中用于区分历史决策。
const PolicyVersion = 2

const (
	ModeOff    = "off"
	ModeShadow = "shadow"
	ModeActive = "active"
)

const (
	defaultMaxDeferAttempts     = 3
	defaultStreakReset          = 10 * time.Minute
	legacyDeferMaxAttempts      = 1
	attentionCancelKeyPrefix    = "attention:"
	budgetResultWithin          = "within_budget"
	budgetResultProbabilityMiss = "probability_miss"
	budgetResultCooldown        = "cooldown"
	budgetResultConsecutive     = "consecutive_limit"
	budgetResultWindow          = "window_budget"
	budgetResultHard            = "hard_trigger"
	budgetResultNotApplicable   = "not_applicable"
	budgetResultLegacyRandom    = "legacy_random"
	budgetResultDeferCancelled  = "defer_cancelled"
)

type Config struct {
	Keywords                       []string `json:"keywords"`
	Mode                           string   `json:"mode"`
	RandomProbability              float64  `json:"random_probability"`
	RandomCooldownSeconds          int      `json:"random_cooldown_seconds"`
	MaxConsecutiveProactiveReplies int      `json:"max_consecutive_proactive_replies"`
	ProactiveStreakResetSeconds    int      `json:"proactive_streak_reset_seconds"`
	ProactiveWindowSeconds         int      `json:"proactive_window_seconds"`
	ProactiveWindowBudget          int      `json:"proactive_window_budget"`
	MaxDeferAttempts               int      `json:"max_defer_attempts"`
	RandomSeed                     int64    `json:"random_seed"`
}

// Random 是可注入的随机源，只暴露 Float64，便于使用固定序列测试。
type Random interface {
	Float64() float64
}

// Options 提供构造器注入的时钟、随机源与日志。
type Options struct {
	Clock  sdk.Clock
	Logger *slog.Logger
	Random Random
}

type Plugin struct {
	cfg     Config
	clock   sdk.Clock
	random  Random
	logger  *slog.Logger
	tracker *observe.Tracker

	mu     sync.Mutex
	states map[sdk.ConversationID]*conversationState
}

type replyState struct {
	lastReply        time.Time
	lastProactive    time.Time
	proactiveStreak  int
	proactiveReplies []time.Time
}

type conversationState struct {
	actual   replyState
	virtual  replyState
	deferGen uint64
	pending  string
}

type policyMetrics struct {
	cooldownRemaining time.Duration
	streak            int
	windowReplies     int
	oldestInWindow    time.Time
}

type trigger struct {
	kind   sdk.DecisionKind
	reason string
	signal string
	hard   bool
}

type activeResult struct {
	decision sdk.Decision
	budget   string
	metrics  policyMetrics
}

// DefaultConfig 返回 drive.attention 的默认配置。mode 默认 off，保证升级后
// 旧配置和既有行为不会静默改变；验证 shadow 数据后再显式切换到 active。
func DefaultConfig() Config {
	return Config{
		Keywords:                       []string{"伊卡洛斯", "icarosu"},
		Mode:                           ModeOff,
		RandomProbability:              0.02,
		RandomCooldownSeconds:          60,
		MaxConsecutiveProactiveReplies: 2,
		ProactiveStreakResetSeconds:    600,
		ProactiveWindowSeconds:         300,
		ProactiveWindowBudget:          5,
		MaxDeferAttempts:               3,
	}
}

type realClock struct{}

func (realClock) Now() time.Time { return time.Now() }

var zeroSeedSeq atomic.Int64

func New() sdk.Plugin { return NewWithConfig(DefaultConfig()) }

// NewWithConfig 便于测试/显式配置；旧调用方不感知新增构造参数。
func NewWithConfig(cfg Config, loggers ...*slog.Logger) sdk.Plugin {
	return NewWithClock(cfg, nil, loggers...)
}

// NewWithClock 允许注入时钟（测试用），保持既有签名兼容。
func NewWithClock(cfg Config, clock sdk.Clock, loggers ...*slog.Logger) sdk.Plugin {
	opts := Options{Clock: clock}
	if len(loggers) > 0 {
		opts.Logger = loggers[0]
	}
	return NewWithOptions(cfg, opts)
}

// NewWithOptions 允许同时注入时钟、随机源和日志。未注入随机源时使用
// random_seed；seed=0 生成进程内非确定性种子，非零种子可完整复现。
func NewWithOptions(cfg Config, opts Options) sdk.Plugin {
	configuredMode := cfg.Mode
	cfg, invalidMode := normalizeConfig(cfg)
	logger := opts.Logger
	if logger == nil {
		logger = slog.Default()
	}
	logger = logger.With("module", "plugin", "plugin_id", "drive.attention")
	if invalidMode {
		logger.Warn("invalid attention mode, falling back to off", "configured_mode", configuredMode, "effective_mode", cfg.Mode)
	}
	clock := opts.Clock
	if clock == nil {
		clock = realClock{}
	}
	random := opts.Random
	if random == nil {
		seed := cfg.RandomSeed
		if seed == 0 {
			seed = time.Now().UnixNano() ^ zeroSeedSeq.Add(1)
		}
		random = rand.New(rand.NewSource(seed))
	}
	tracker := observe.New("drive.attention", "plugin")
	tracker.SetDetails(map[string]any{
		"policy_version":                    PolicyVersion,
		"mode":                              cfg.Mode,
		"keywords":                          append([]string(nil), cfg.Keywords...),
		"random_probability":                cfg.RandomProbability,
		"random_cooldown_seconds":           cfg.RandomCooldownSeconds,
		"max_consecutive_proactive_replies": cfg.MaxConsecutiveProactiveReplies,
		"proactive_streak_reset_seconds":    cfg.ProactiveStreakResetSeconds,
		"proactive_window_seconds":          cfg.ProactiveWindowSeconds,
		"proactive_window_budget":           cfg.ProactiveWindowBudget,
		"max_defer_attempts":                cfg.MaxDeferAttempts,
	})
	return &Plugin{
		cfg:     cfg,
		clock:   clock,
		random:  random,
		logger:  logger,
		tracker: tracker,
		states:  make(map[sdk.ConversationID]*conversationState),
	}
}

func normalizeConfig(cfg Config) (Config, bool) {
	cfg.Keywords = append([]string(nil), cfg.Keywords...)
	mode := strings.ToLower(strings.TrimSpace(cfg.Mode))
	invalid := false
	switch mode {
	case "", ModeOff:
		mode = ModeOff
	case ModeShadow:
		mode = ModeShadow
	case ModeActive:
		mode = ModeActive
	default:
		invalid = true
		mode = ModeOff
	}
	cfg.Mode = mode
	if cfg.RandomProbability < 0 {
		cfg.RandomProbability = 0
	}
	if cfg.RandomProbability > 1 {
		cfg.RandomProbability = 1
	}
	if cfg.MaxConsecutiveProactiveReplies < 0 {
		cfg.MaxConsecutiveProactiveReplies = 0
	}
	if cfg.ProactiveStreakResetSeconds < 0 {
		cfg.ProactiveStreakResetSeconds = 0
	}
	if cfg.ProactiveWindowSeconds < 0 {
		cfg.ProactiveWindowSeconds = 0
	}
	if cfg.ProactiveWindowBudget < 0 {
		cfg.ProactiveWindowBudget = 0
	}
	return cfg, invalid
}

func (p *Plugin) ID() string { return "drive.attention" }

func (p *Plugin) Decide(ctx context.Context, turn *sdk.Turn) (sdk.Decision, error) {
	if turn == nil {
		return sdk.Decision{Kind: sdk.DecisionObserve, Reason: "empty_turn"}, nil
	}
	now := p.clock.Now()
	attempt := deferAttempt(turn.Event)
	snapshot := sdk.TraceAttention{
		PolicyVersion: PolicyVersion,
		Mode:          p.cfg.Mode,
		Probability:   p.cfg.RandomProbability,
		DeferAttempt:  attempt,
		PolicyApplied: p.cfg.Mode == ModeActive,
	}

	classification, soft := p.classify(turn.Event)
	if !soft {
		snapshot.Signal = classification.signal
	}

	p.mu.Lock()
	st := p.stateLocked(turn.Event.Conversation.ID)
	var decision sdk.Decision
	if soft {
		decision = p.decideSoftLocked(turn.Event, st, now, &snapshot)
	} else {
		decision = p.decideFixedLocked(turn.Event, st, now, classification, &snapshot)
	}
	p.mu.Unlock()

	snapshot.FinalDecision = decision.Kind
	snapshot.FinalReason = decision.Reason
	if decision.Defer != nil {
		snapshot.AfterMS = decision.Defer.After.Milliseconds()
		snapshot.MaxAttempts = decision.Defer.MaxAttempts
	}
	if p.cfg.Mode == ModeActive && decision.Defer == nil && snapshot.WouldDecision == "" {
		snapshot.WouldDecision = decision.Kind
		snapshot.WouldReason = decision.Reason
	}
	if turn.Trace != nil {
		cp := snapshot
		turn.Trace.Attention = &cp
	}
	p.recordOutcome(decision, snapshot)
	if turn != nil {
		p.logger.Debug("attention decision",
			"turn_id", string(turn.ID),
			"conversation_id", string(turn.Event.Conversation.ID),
			"mode", snapshot.Mode,
			"decision", string(decision.Kind),
			"reason", decision.Reason,
			"signal", snapshot.Signal,
			"budget_result", snapshot.BudgetResult,
			"cooldown_remaining_ms", snapshot.CooldownRemainingMS,
			"window_replies", snapshot.WindowReplies,
			"window_limit", snapshot.WindowLimit,
		)
	}
	return decision, nil
}

// classify 返回硬触发或固定观察路径；soft=true 表示进入群聊软判定。
func (p *Plugin) classify(ev sdk.Event) (trigger, bool) {
	if ev.Kind == "agent.result" {
		return trigger{kind: sdk.DecisionReply, reason: "agent_result", signal: "agent_result", hard: true}, false
	}
	if ev.Kind != "message.created" {
		return trigger{kind: sdk.DecisionObserve, reason: "non_message", signal: "non_message"}, false
	}
	if ev.Conversation.Kind == "private" || ev.Conversation.Kind == "local" {
		return trigger{kind: sdk.DecisionReply, reason: ev.Conversation.Kind, signal: ev.Conversation.Kind, hard: true}, false
	}
	for _, m := range ev.Mentions {
		if m == ev.Self {
			return trigger{kind: sdk.DecisionReply, reason: "at_bot", signal: "at_bot", hard: true}, false
		}
	}
	text := eventText(ev)
	for _, k := range p.cfg.Keywords {
		if k != "" && strings.Contains(text, k) {
			return trigger{kind: sdk.DecisionReply, reason: "keyword", signal: "keyword", hard: true}, false
		}
	}
	return trigger{}, true
}

func (p *Plugin) decideFixedLocked(ev sdk.Event, st *conversationState, now time.Time, tr trigger, snapshot *sdk.TraceAttention) sdk.Decision {
	decision := sdk.Decision{Kind: tr.kind, Reason: tr.reason}
	if tr.kind == sdk.DecisionObserve {
		snapshot.BudgetResult = budgetResultNotApplicable
		if p.cfg.Mode != ModeOff {
			snapshot.WouldDecision = decision.Kind
			snapshot.WouldReason = decision.Reason
		}
		return decision
	}

	group := ev.Conversation.Kind == "group"
	policyState := &st.actual
	if p.cfg.Mode == ModeShadow {
		policyState = &st.virtual
	}
	metrics := measurePolicy(p.cfg, policyState, now)
	fillSnapshotMetrics(snapshot, p.cfg, metrics)
	snapshot.BudgetResult = budgetResultHard
	if p.cfg.Mode != ModeOff {
		snapshot.WouldDecision = sdk.DecisionReply
		snapshot.WouldReason = decision.Reason
	}

	if p.cfg.Mode == ModeActive && group {
		if st.pending != "" {
			decision.CancelDeferrals = append(decision.CancelDeferrals, st.pending)
			st.pending = ""
		}
		st.deferGen++
	}

	if group && tr.hard {
		st.actual.recordHard(now)
		if p.cfg.Mode == ModeShadow {
			st.virtual.recordHard(now)
		}
	}
	return decision
}

func (p *Plugin) decideSoftLocked(ev sdk.Event, st *conversationState, now time.Time, snapshot *sdk.TraceAttention) sdk.Decision {
	group := ev.Conversation.Kind == "group"

	deferredKey := ""
	if p.cfg.Mode == ModeActive && group {
		if got := ev.Meta["defer_cancel_key"]; got != "" {
			deferredKey = got
			expected := activeDeferKey(ev.Conversation.ID, st.deferGen)
			if got != expected {
				if st.pending == got {
					st.pending = ""
				}
				metrics := measurePolicy(p.cfg, &st.actual, now)
				fillSnapshotMetrics(snapshot, p.cfg, metrics)
				snapshot.Signal = budgetResultDeferCancelled
				snapshot.BudgetResult = budgetResultDeferCancelled
				snapshot.WouldDecision = sdk.DecisionObserve
				snapshot.WouldReason = "defer_cancelled"
				return sdk.Decision{Kind: sdk.DecisionObserve, Reason: "defer_cancelled"}
			}
		}
	}

	var randomValue float64
	sampled := false
	candidate := false
	if p.cfg.RandomProbability > 0 {
		randomValue = p.random.Float64()
		sampled = true
		candidate = randomValue < p.cfg.RandomProbability
	}
	snapshot.RandomSampled = sampled
	snapshot.RandomValue = randomValue
	if candidate {
		snapshot.Signal = "random"
	} else {
		snapshot.Signal = "none"
	}

	switch p.cfg.Mode {
	case ModeActive:
		if !group {
			metrics := measurePolicy(p.cfg, &st.actual, now)
			fillSnapshotMetrics(snapshot, p.cfg, metrics)
			snapshot.BudgetResult = budgetResultNotApplicable
			snapshot.WouldDecision = sdk.DecisionObserve
			snapshot.WouldReason = "not_addressed"
			return sdk.Decision{Kind: sdk.DecisionObserve, Reason: "not_addressed"}
		}
		result := evaluateActive(p.cfg, &st.actual, now, candidate)
		fillSnapshotMetrics(snapshot, p.cfg, result.metrics)
		snapshot.BudgetResult = result.budget
		snapshot.WouldDecision = result.decision.Kind
		snapshot.WouldReason = result.decision.Reason
		if result.decision.Defer != nil {
			snapshot.WouldAfterMS = result.decision.Defer.After.Milliseconds()
			snapshot.WouldMaxAttempts = result.decision.Defer.MaxAttempts
			if deferredKey != "" && result.decision.Defer.MaxAttempts > 0 && deferAttempt(ev) >= result.decision.Defer.MaxAttempts {
				// 插件在最后一次延迟回投时直接收束为 observe，避免继续留下一个
				// 内核不会再安装的 pending key；内核侧 MaxAttempts 检查仍作为
				// 对任意 Decider 的硬上界兜底。
				result.decision = sdk.Decision{Kind: sdk.DecisionObserve, Reason: "defer_max_attempts"}
				if st.pending == deferredKey {
					st.pending = ""
				}
			} else {
				key := activeDeferKey(ev.Conversation.ID, st.deferGen)
				result.decision.Defer.CancelKey = key
				st.pending = key
			}
		} else {
			if result.decision.Kind == sdk.DecisionReply {
				// 若旧的延迟事件仍在计时器或队列中，当前直接回复必须先撤销它，
				// 并推进 generation 使竞态到达的旧事件失效。
				if st.pending != "" {
					result.decision.CancelDeferrals = append(result.decision.CancelDeferrals, st.pending)
					st.pending = ""
					st.deferGen++
				}
				st.actual.recordProactive(now, p.cfg)
			} else if deferredKey != "" && st.pending == deferredKey {
				// 只有延迟事件真正回投且已消费时，才清除待决键；普通软观察
				// 不应使尚未触发的延迟事件失去硬触发撤销线索。
				st.pending = ""
			}
		}
		return result.decision

	case ModeShadow:
		actual := legacySoftDecision(p.cfg, &st.actual, now, candidate)
		if actual.Kind == sdk.DecisionReply && group {
			st.actual.recordLegacyReply(now)
		}

		metrics := measurePolicy(p.cfg, &st.virtual, now)
		fillSnapshotMetrics(snapshot, p.cfg, metrics)
		if group {
			would := evaluateActive(p.cfg, &st.virtual, now, candidate)
			snapshot.BudgetResult = would.budget
			snapshot.WouldDecision = would.decision.Kind
			snapshot.WouldReason = would.decision.Reason
			if would.decision.Defer != nil {
				snapshot.WouldAfterMS = would.decision.Defer.After.Milliseconds()
				snapshot.WouldMaxAttempts = would.decision.Defer.MaxAttempts
			} else if would.decision.Kind == sdk.DecisionReply {
				st.virtual.recordProactive(now, p.cfg)
			}
		} else {
			snapshot.BudgetResult = budgetResultNotApplicable
			snapshot.WouldDecision = sdk.DecisionObserve
			snapshot.WouldReason = "not_addressed"
		}
		return actual

	default:
		actual := legacySoftDecision(p.cfg, &st.actual, now, candidate)
		if actual.Kind == sdk.DecisionReply && group {
			st.actual.recordLegacyReply(now)
		}
		metrics := measurePolicy(p.cfg, &st.actual, now)
		fillSnapshotMetrics(snapshot, p.cfg, metrics)
		switch {
		case !candidate:
			snapshot.BudgetResult = budgetResultProbabilityMiss
		case actual.Kind == sdk.DecisionDefer:
			snapshot.BudgetResult = budgetResultCooldown
		default:
			snapshot.BudgetResult = budgetResultLegacyRandom
		}
		return actual
	}
}

func legacySoftDecision(cfg Config, st *replyState, now time.Time, candidate bool) sdk.Decision {
	if !candidate {
		return sdk.Decision{Kind: sdk.DecisionObserve, Reason: "not_addressed"}
	}
	if remaining := cooldownRemaining(st.lastReply, now, time.Duration(cfg.RandomCooldownSeconds)*time.Second); remaining > 0 {
		return sdk.Decision{
			Kind:   sdk.DecisionDefer,
			Reason: "random_cooldown",
			Defer: &sdk.Deferral{
				After:       remaining,
				Reason:      "random_cooldown",
				MaxAttempts: legacyDeferMaxAttempts,
			},
		}
	}
	return sdk.Decision{Kind: sdk.DecisionReply, Reason: "random"}
}

func evaluateActive(cfg Config, st *replyState, now time.Time, candidate bool) activeResult {
	metrics := measurePolicy(cfg, st, now)
	if !candidate {
		return activeResult{
			decision: sdk.Decision{Kind: sdk.DecisionObserve, Reason: "not_addressed"},
			budget:   budgetResultProbabilityMiss,
			metrics:  metrics,
		}
	}

	maxAttempts := activeMaxAttempts(cfg)
	if metrics.cooldownRemaining > 0 {
		return activeResult{
			decision: sdk.Decision{
				Kind:   sdk.DecisionDefer,
				Reason: "random_cooldown",
				Defer: &sdk.Deferral{
					After:       metrics.cooldownRemaining,
					Reason:      "random_cooldown",
					MaxAttempts: maxAttempts,
				},
			},
			budget:  budgetResultCooldown,
			metrics: metrics,
		}
	}

	if cfg.MaxConsecutiveProactiveReplies > 0 && metrics.streak >= cfg.MaxConsecutiveProactiveReplies {
		reset := streakResetWindow(cfg)
		elapsed := now.Sub(st.lastProactive)
		if elapsed < 0 {
			elapsed = 0
		}
		after := reset - elapsed
		if after <= 0 {
			after = time.Second
		}
		if after > reset {
			after = reset
		}
		return activeResult{
			decision: sdk.Decision{
				Kind:   sdk.DecisionDefer,
				Reason: "proactive_streak",
				Defer: &sdk.Deferral{
					After:       after,
					Reason:      "proactive_streak",
					MaxAttempts: maxAttempts,
				},
			},
			budget:  budgetResultConsecutive,
			metrics: metrics,
		}
	}

	if cfg.ProactiveWindowBudget > 0 && cfg.ProactiveWindowSeconds > 0 && metrics.windowReplies >= cfg.ProactiveWindowBudget {
		window := time.Duration(cfg.ProactiveWindowSeconds) * time.Second
		after := window - now.Sub(metrics.oldestInWindow)
		if after <= 0 {
			after = time.Second
		}
		if after > window {
			after = window
		}
		return activeResult{
			decision: sdk.Decision{
				Kind:   sdk.DecisionDefer,
				Reason: "proactive_window_budget",
				Defer: &sdk.Deferral{
					After:       after,
					Reason:      "proactive_window_budget",
					MaxAttempts: maxAttempts,
				},
			},
			budget:  budgetResultWindow,
			metrics: metrics,
		}
	}

	return activeResult{
		decision: sdk.Decision{Kind: sdk.DecisionReply, Reason: "random"},
		budget:   budgetResultWithin,
		metrics:  metrics,
	}
}

func measurePolicy(cfg Config, st *replyState, now time.Time) policyMetrics {
	metrics := policyMetrics{
		cooldownRemaining: cooldownRemaining(st.lastReply, now, time.Duration(cfg.RandomCooldownSeconds)*time.Second),
		streak:            st.proactiveStreak,
	}
	if cfg.MaxConsecutiveProactiveReplies > 0 && metrics.streak > 0 && !st.lastProactive.IsZero() {
		if now.Sub(st.lastProactive) >= streakResetWindow(cfg) {
			// 写回状态，避免窗口过期后的首次主动回复从旧计数继续累加。
			st.proactiveStreak = 0
			metrics.streak = 0
		}
	}

	if cfg.ProactiveWindowSeconds > 0 {
		window := time.Duration(cfg.ProactiveWindowSeconds) * time.Second
		kept := st.proactiveReplies[:0]
		for _, at := range st.proactiveReplies {
			age := now.Sub(at)
			if age < 0 {
				age = 0
			}
			if age >= window {
				continue
			}
			kept = append(kept, at)
			metrics.windowReplies++
			if metrics.oldestInWindow.IsZero() || at.Before(metrics.oldestInWindow) {
				metrics.oldestInWindow = at
			}
		}
		st.proactiveReplies = kept
	}
	return metrics
}

func fillSnapshotMetrics(snapshot *sdk.TraceAttention, cfg Config, metrics policyMetrics) {
	snapshot.CooldownRemainingMS = metrics.cooldownRemaining.Milliseconds()
	snapshot.ConsecutiveReplies = metrics.streak
	snapshot.ConsecutiveLimit = cfg.MaxConsecutiveProactiveReplies
	snapshot.WindowReplies = metrics.windowReplies
	snapshot.WindowLimit = cfg.ProactiveWindowBudget
	snapshot.WindowSeconds = cfg.ProactiveWindowSeconds
}

func cooldownRemaining(last, now time.Time, cooldown time.Duration) time.Duration {
	if cooldown <= 0 || last.IsZero() {
		return 0
	}
	elapsed := now.Sub(last)
	if elapsed < 0 {
		elapsed = 0
	}
	remaining := cooldown - elapsed
	if remaining <= 0 {
		return 0
	}
	return remaining
}

func streakResetWindow(cfg Config) time.Duration {
	if cfg.ProactiveStreakResetSeconds > 0 {
		return time.Duration(cfg.ProactiveStreakResetSeconds) * time.Second
	}
	if cfg.ProactiveWindowSeconds > 0 {
		return time.Duration(cfg.ProactiveWindowSeconds) * time.Second
	}
	return defaultStreakReset
}

func activeMaxAttempts(cfg Config) int {
	if cfg.MaxDeferAttempts > 0 {
		return cfg.MaxDeferAttempts
	}
	return defaultMaxDeferAttempts
}

func activeDeferKey(convID sdk.ConversationID, generation uint64) string {
	// CancelKey 会随 Decision/Trace 暴露，使用固定摘要避免写入完整会话标识。
	sum := sha256.Sum256([]byte(convID))
	return attentionCancelKeyPrefix + hex.EncodeToString(sum[:16]) + ":" + strconv.FormatUint(generation, 10)
}

func (st *replyState) recordHard(now time.Time) {
	st.lastReply = now
	st.proactiveStreak = 0
}

func (st *replyState) recordLegacyReply(now time.Time) {
	st.lastReply = now
}

func (st *replyState) recordProactive(now time.Time, cfg Config) {
	st.lastReply = now
	st.lastProactive = now
	st.proactiveStreak++
	if cfg.ProactiveWindowSeconds > 0 {
		window := time.Duration(cfg.ProactiveWindowSeconds) * time.Second
		kept := st.proactiveReplies[:0]
		for _, at := range st.proactiveReplies {
			age := now.Sub(at)
			if age < 0 {
				age = 0
			}
			if age < window {
				kept = append(kept, at)
			}
		}
		st.proactiveReplies = append(kept, now)
	}
}

func (p *Plugin) stateLocked(id sdk.ConversationID) *conversationState {
	st := p.states[id]
	if st == nil {
		st = &conversationState{}
		p.states[id] = st
	}
	return st
}

func deferAttempt(ev sdk.Event) int {
	if ev.Meta == nil {
		return 0
	}
	n, _ := strconv.Atoi(ev.Meta["defer_attempt"])
	if n < 0 {
		return 0
	}
	return n
}

func (p *Plugin) recordOutcome(decision sdk.Decision, snapshot sdk.TraceAttention) {
	p.tracker.Inc("decisions", 1)
	switch decision.Kind {
	case sdk.DecisionReply:
		p.tracker.Inc("reply", 1)
	case sdk.DecisionDefer:
		p.tracker.Inc("defer", 1)
	case sdk.DecisionObserve:
		p.tracker.Inc("observe", 1)
	case sdk.DecisionSilent:
		p.tracker.Inc("silent", 1)
	}
	if decision.Reason != "" {
		p.tracker.Inc("reason_"+decision.Reason, 1)
	}
	if decision.Kind == sdk.DecisionReply && snapshot.Signal == "random" {
		p.tracker.Inc("proactive_replies", 1)
	}
	if decision.Kind == sdk.DecisionDefer {
		if snapshot.Mode == ModeActive && decision.Reason != "random_cooldown" {
			p.tracker.Inc("budget_deferred", 1)
		} else {
			p.tracker.Inc("cooldown_deferred", 1)
		}
	}
	if snapshot.Mode == ModeShadow {
		if snapshot.WouldDecision != "" {
			p.tracker.Inc("shadow_would_"+string(snapshot.WouldDecision), 1)
		}
		if snapshot.WouldReason != "" {
			p.tracker.Inc("shadow_would_reason_"+snapshot.WouldReason, 1)
		}
		if snapshot.WouldDecision != snapshot.FinalDecision || snapshot.WouldReason != snapshot.FinalReason {
			p.tracker.Inc("shadow_divergence", 1)
		}
	}

	details := map[string]any{
		"last_mode":           snapshot.Mode,
		"last_decision":       string(decision.Kind),
		"last_reason":         decision.Reason,
		"last_signal":         snapshot.Signal,
		"last_budget_result":  snapshot.BudgetResult,
		"last_cooldown_ms":    snapshot.CooldownRemainingMS,
		"last_streak":         snapshot.ConsecutiveReplies,
		"last_window_used":    snapshot.WindowReplies,
		"last_window_limit":   snapshot.WindowLimit,
		"last_random_sampled": snapshot.RandomSampled,
	}
	if snapshot.Mode == ModeShadow {
		details["last_would_decision"] = string(snapshot.WouldDecision)
		details["last_would_reason"] = snapshot.WouldReason
		details["last_would_budget_result"] = snapshot.BudgetResult
	}
	p.tracker.Touch()
	p.tracker.SetDetails(details)
}

// Report 实现 sdk.Reporter。
func (p *Plugin) Report(ctx context.Context) sdk.ModuleReport { return p.tracker.Report() }

func eventText(ev sdk.Event) string {
	var b strings.Builder
	for _, part := range ev.Parts {
		if part.Type == sdk.PartText {
			b.WriteString(part.Text)
		}
	}
	return strings.TrimSpace(b.String())
}

var _ sdk.Plugin = (*Plugin)(nil)
var _ sdk.Decider = (*Plugin)(nil)
var _ sdk.Reporter = (*Plugin)(nil)
