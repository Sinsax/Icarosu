package emotion

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"math"
	"sort"
	"strings"
	"sync"
	"time"

	"icarosu/internal/observe"
	"icarosu/internal/sdk"
	storepkg "icarosu/internal/store"
)

// Config 控制情绪快慢轨、PAD 动力学与工具排序。
type Config struct {
	FastTrack     bool              `json:"fast_track"`
	PositiveWords []string          `json:"positive_words"`
	NegativeWords []string          `json:"negative_words"`
	StylePrefix   string            `json:"style_prefix"`
	ToolAffinity  map[string]string `json:"tool_affinity"` // 工具名 -> 情绪标签

	// DebugVolatile 在数值参数缺省时启用调试用的大波动配置：高增益、快衰减、宽范围。
	// 显式给出的增益/衰减/max_delta 始终优先，便于生产环境收敛。
	DebugVolatile     bool    `json:"debug_volatile"`
	ValenceGain       float64 `json:"valence_gain"`
	ArousalGain       float64 `json:"arousal_gain"`
	DominanceGain     float64 `json:"dominance_gain"`
	DecayMinutes      float64 `json:"decay_minutes"`
	MaxDelta          float64 `json:"max_delta"`
	StyleBudgetTokens int     `json:"style_budget_tokens"`
}

// DefaultConfig 返回 drive.emotion 的默认配置。数值动力学参数由 normalizeConfig
// 按 debug_volatile 补齐；保留零值以便配置层显式关闭 volatile 时能切换到稳定档。
func DefaultConfig() Config {
	return Config{
		FastTrack:         true,
		PositiveWords:     []string{"哈哈", "谢谢", "喜欢", "棒", "可爱", "好耶"},
		NegativeWords:     []string{"烦", "生气", "讨厌", "难过", "垃圾", "滚"},
		StylePrefix:       "当前情绪：",
		DebugVolatile:     true,
		StyleBudgetTokens: 120,
	}
}

// Store 是情绪插件需要的最小持久化接口；internal/store.Store 天然实现它。
// 不扩展现有 tiered.Store，避免迫使无关测试 fake 实现情绪方法。
type Store interface {
	LoadEmotionState(conversationID string) (storepkg.EmotionStateRecord, error)
	SaveEmotionState(state storepkg.EmotionStateRecord) error
}

// Options 是 drive.emotion 的可选依赖。
type Options struct {
	LLM     sdk.LLM
	Runner  sdk.Runner
	Emitter sdk.Emitter
	Store   Store
	Clock   sdk.Clock
	Logger  *slog.Logger
}

type stateSlot struct {
	mu            sync.Mutex
	loaded        bool
	state         sdk.EmotionState
	failureStreak int
}

type Plugin struct {
	cfg     Config
	llm     sdk.LLM
	runner  sdk.Runner
	emitter sdk.Emitter
	store   Store
	clock   sdk.Clock
	logger  *slog.Logger
	tracker *observe.Tracker

	baseCtx  context.Context
	cancel   context.CancelFunc
	stopOnce sync.Once
	stopDone chan struct{}

	// mu 保护 closed、states 与 wg.Add；状态读写按 mu -> slot.mu 的顺序加锁，
	// 同会话的加载/更新/持久化在 slot.mu 下串行，避免旧快照覆盖新状态。
	mu     sync.Mutex
	closed bool
	wg     sync.WaitGroup
	states map[sdk.ConversationID]*stateSlot
}

type realClock struct{}

func (realClock) Now() time.Time { return time.Now() }

func New() sdk.Plugin {
	return NewWithOptions(DefaultConfig(), Options{})
}

// NewWithDeps 保留旧构造签名；运行时可使用 NewWithOptions 注入 Store 与 Clock。
func NewWithDeps(cfg Config, llm sdk.LLM, runner sdk.Runner, emitter sdk.Emitter, logger *slog.Logger) sdk.Plugin {
	return NewWithOptions(cfg, Options{LLM: llm, Runner: runner, Emitter: emitter, Logger: logger})
}

// NewWithOptions 构造支持持久化 PAD、时钟注入与优雅停止的情绪插件。
func NewWithOptions(cfg Config, opts Options) sdk.Plugin {
	if opts.Logger == nil {
		opts.Logger = slog.Default()
	}
	if opts.Clock == nil {
		opts.Clock = realClock{}
	}
	logger := opts.Logger.With("module", "plugin", "plugin_id", "drive.emotion")
	baseCtx, cancel := context.WithCancel(context.Background())
	return &Plugin{
		cfg:      normalizeConfig(cfg),
		llm:      opts.LLM,
		runner:   opts.Runner,
		emitter:  opts.Emitter,
		store:    opts.Store,
		clock:    opts.Clock,
		logger:   logger,
		tracker:  observe.New("drive.emotion", "plugin"),
		baseCtx:  baseCtx,
		cancel:   cancel,
		stopDone: make(chan struct{}),
		states:   make(map[sdk.ConversationID]*stateSlot),
	}
}

func normalizeConfig(cfg Config) Config {
	def := DefaultConfig()
	if len(cfg.PositiveWords) == 0 {
		cfg.PositiveWords = append([]string(nil), def.PositiveWords...)
	}
	if len(cfg.NegativeWords) == 0 {
		cfg.NegativeWords = append([]string(nil), def.NegativeWords...)
	}
	if cfg.StylePrefix == "" {
		cfg.StylePrefix = def.StylePrefix
	}
	if cfg.ValenceGain <= 0 {
		if cfg.DebugVolatile {
			cfg.ValenceGain = 0.40
		} else {
			cfg.ValenceGain = 0.25
		}
	}
	if cfg.ArousalGain <= 0 {
		if cfg.DebugVolatile {
			cfg.ArousalGain = 0.30
		} else {
			cfg.ArousalGain = 0.20
		}
	}
	if cfg.DominanceGain <= 0 {
		if cfg.DebugVolatile {
			cfg.DominanceGain = 0.20
		} else {
			cfg.DominanceGain = 0.15
		}
	}
	if cfg.DecayMinutes <= 0 {
		if cfg.DebugVolatile {
			cfg.DecayMinutes = 5
		} else {
			cfg.DecayMinutes = 20
		}
	}
	if cfg.MaxDelta <= 0 {
		if cfg.DebugVolatile {
			cfg.MaxDelta = 0.80
		} else {
			cfg.MaxDelta = 0.35
		}
	}
	cfg.ValenceGain = clamp(cfg.ValenceGain, 0.01, 1)
	cfg.ArousalGain = clamp(cfg.ArousalGain, 0.01, 1)
	cfg.DominanceGain = clamp(cfg.DominanceGain, 0.01, 1)
	cfg.DecayMinutes = clamp(cfg.DecayMinutes, 0.01, 24*60)
	cfg.MaxDelta = clamp(cfg.MaxDelta, 0.01, 2)
	if cfg.StyleBudgetTokens <= 0 {
		cfg.StyleBudgetTokens = def.StyleBudgetTokens
	}
	if cfg.StyleBudgetTokens > 512 {
		cfg.StyleBudgetTokens = 512
	}
	return cfg
}

func (p *Plugin) ID() string { return "drive.emotion" }

func (p *Plugin) Priority() int { return 20 }
func (p *Plugin) Budget() int   { return p.cfg.StyleBudgetTokens }

func (p *Plugin) now() time.Time { return p.clock.Now() }

// Stop 取消在途慢轨并等待已经进入回调的任务退出；重复调用安全。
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

	// 回调只在真正启动时、在 mu 保护下 wg.Add；closed 置位后不会再新增任务。
	// stopOnce 保证超时/重复 Stop 不会累积等待 goroutine。
	p.stopOnce.Do(func() {
		go func() {
			p.wg.Wait()
			close(p.stopDone)
		}()
	})
	select {
	case <-p.stopDone:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (p *Plugin) isClosed() bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.closed
}

func (p *Plugin) beginJob() bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.closed {
		return false
	}
	p.wg.Add(1)
	return true
}

func (p *Plugin) slotLocked(conv sdk.ConversationID) *stateSlot {
	slot := p.states[conv]
	if slot == nil {
		slot = &stateSlot{}
		p.states[conv] = slot
	}
	return slot
}

func (p *Plugin) loadSlotLocked(slot *stateSlot, conv sdk.ConversationID) {
	if slot.loaded {
		return
	}
	slot.loaded = true
	if p.store == nil || conv == "" {
		return
	}
	rec, err := p.store.LoadEmotionState(string(conv))
	if err != nil {
		p.tracker.Inc("load_errors", 1)
		p.tracker.SetError(err)
		p.logger.Warn("load emotion state failed; continuing in memory", "conversation_id", string(conv), "error", err)
		return
	}
	slot.state = stateFromRecord(rec)
}

func (p *Plugin) persistSlotLocked(slot *stateSlot, conv sdk.ConversationID) {
	if p.store == nil || conv == "" {
		return
	}
	if err := p.store.SaveEmotionState(recordFromState(conv, slot.state)); err != nil {
		p.tracker.Inc("save_errors", 1)
		p.tracker.SetError(err)
		p.logger.Warn("save emotion state failed; continuing in memory", "conversation_id", string(conv), "error", err)
		return
	}
	p.tracker.Inc("persisted", 1)
}

// mutateSlot 在关闭保护下加载、更新并持久化一次会话状态。回调报告是否有变化。
func (p *Plugin) mutateSlot(conv sdk.ConversationID, fn func(*stateSlot, time.Time) bool) (sdk.EmotionState, bool) {
	if conv == "" {
		return sdk.EmotionState{}, false
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.closed {
		return sdk.EmotionState{}, false
	}
	slot := p.slotLocked(conv)
	slot.mu.Lock()
	defer slot.mu.Unlock()
	p.loadSlotLocked(slot, conv)
	changed := fn(slot, p.now())
	state := slot.state
	if changed {
		p.persistSlotLocked(slot, conv)
	}
	return state, true
}

// stateNow 读取最新状态，并按需提交时间衰减。衰减后的状态同样会持久化。
func (p *Plugin) stateNow(conv sdk.ConversationID, commitDecay bool) sdk.EmotionState {
	if conv == "" {
		return sdk.EmotionState{}
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	slot := p.slotLocked(conv)
	slot.mu.Lock()
	defer slot.mu.Unlock()
	p.loadSlotLocked(slot, conv)
	if p.closed || !commitDecay {
		return slot.state
	}
	if p.decayLocked(slot, p.now()) {
		p.persistSlotLocked(slot, conv)
	}
	return slot.state
}

func (p *Plugin) decayLocked(slot *stateSlot, now time.Time) bool {
	st := slot.state
	if st.UpdatedAt.IsZero() || now.Before(st.UpdatedAt) {
		return false
	}
	if abs(st.Valence) < 1e-9 && abs(st.Arousal) < 1e-9 && abs(st.Dominance) < 1e-9 {
		return false
	}
	elapsed := now.Sub(st.UpdatedAt)
	if elapsed <= 0 {
		return false
	}
	decayWindow := time.Duration(p.cfg.DecayMinutes * float64(time.Minute))
	if decayWindow <= 0 {
		return false
	}
	factor := math.Exp(-float64(elapsed) / float64(decayWindow))
	if factor > 0.999999 {
		return false
	}
	st.Valence *= factor
	st.Arousal *= factor
	st.Dominance *= factor
	if abs(st.Valence) < 1e-4 {
		st.Valence = 0
	}
	if st.Arousal < 1e-4 {
		st.Arousal = 0
	}
	if abs(st.Dominance) < 1e-4 {
		st.Dominance = 0
	}
	st.Intensity = intensityFor(st)
	if abs(st.Valence) < 0.05 && st.Arousal < 0.05 && abs(st.Dominance) < 0.05 {
		st.Label = labelFor(st.Valence, st.Arousal)
	}
	st.UpdatedAt = now
	slot.state = st
	p.tracker.Inc("decay_updates", 1)
	return true
}

func (p *Plugin) applyDeltasLocked(slot *stateSlot, dv, da, dd float64, now time.Time, explicitLabel string, deriveLabel bool) bool {
	dv = clamp(dv, -p.cfg.MaxDelta, p.cfg.MaxDelta)
	da = clamp(da, -p.cfg.MaxDelta, p.cfg.MaxDelta)
	dd = clamp(dd, -p.cfg.MaxDelta, p.cfg.MaxDelta)
	st := slot.state
	changed := p.decayLocked(slot, now)
	st = slot.state
	if dv != 0 || da != 0 || dd != 0 {
		st.Valence = clamp(st.Valence+dv, -1, 1)
		st.Arousal = clamp(st.Arousal+da, 0, 1)
		st.Dominance = clamp(st.Dominance+dd, -1, 1)
		st.UpdatedAt = now
		changed = true
	}
	st.Intensity = intensityFor(st)
	if explicitLabel != "" {
		if label := sanitizeLabel(explicitLabel); label != "" && label != st.Label {
			st.Label = label
			changed = true
		}
	} else if deriveLabel {
		label := labelFor(st.Valence, st.Arousal)
		if label != st.Label {
			st.Label = label
			changed = true
		}
	}
	if st.Label == "" && (st.Intensity > 0 || st.Valence != 0 || st.Dominance != 0) {
		st.Label = labelFor(st.Valence, st.Arousal)
		changed = true
	}
	slot.state = st
	return changed
}

// Observe 快轨：关键词打分并更新 PAD；慢轨：异步 LLM 评估后回投 emotion.appraised。
func (p *Plugin) Observe(ctx context.Context, ev sdk.Event) {
	if p.isClosed() {
		return
	}
	p.tracker.Inc("observed", 1)
	p.tracker.Touch()
	if ev.Kind == "emotion.appraised" {
		p.applyAppraisal(ev)
		return
	}
	if ev.Kind != "message.created" || ev.Conversation.ID == "" {
		return
	}
	text := eventText(ev)
	if text == "" {
		return
	}
	if p.cfg.FastTrack {
		p.fastTrack(ev.Conversation.ID, text)
	}
	if p.runner == nil || p.emitter == nil || p.llm == nil {
		return
	}
	p.tracker.Inc("slow_appraisals", 1)
	conv := ev.Conversation
	eventID := ev.ID
	actor := ev.Actor
	self := ev.Self
	p.runner.Go(p.baseCtx, sdk.Job{
		Name:      "emotion_appraisal",
		CancelKey: "emotion:" + string(conv.ID),
		Deadline:  20 * time.Second,
	}, func(jobCtx context.Context) error {
		if !p.beginJob() {
			return nil
		}
		defer p.wg.Done()
		reply, err := p.llm.Chat(jobCtx, []sdk.Message{
			{Role: "system", Content: "判断这句话引起的情绪，输出 JSON：{\"valence\":-1..1,\"arousal\":0..1,\"dominance\":-1..1,\"label\":\"简短标签\"}。只输出 JSON。"},
			{Role: "user", Content: text},
		})
		if err != nil {
			p.tracker.Inc("slow_errors", 1)
			p.tracker.SetError(err)
			return err
		}
		var out struct {
			Valence   float64 `json:"valence"`
			Arousal   float64 `json:"arousal"`
			Dominance float64 `json:"dominance"`
			Label     string  `json:"label"`
		}
		if err := json.Unmarshal([]byte(cleanJSON(reply)), &out); err != nil || strings.TrimSpace(out.Label) == "" {
			return nil
		}
		if jobCtx.Err() != nil || p.isClosed() {
			return nil
		}
		appraised := sdk.Event{
			ID:           sdk.EventID("emotion:" + string(conv.ID) + ":" + string(eventID)),
			Kind:         "emotion.appraised",
			OccurredAt:   p.now(),
			Conversation: conv,
			Actor:        actor,
			Self:         self,
			Meta: map[string]string{
				"label":     sanitizeLabel(out.Label),
				"valence":   fmt.Sprintf("%.4f", clamp(out.Valence, -1, 1)),
				"arousal":   fmt.Sprintf("%.4f", clamp(out.Arousal, 0, 1)),
				"dominance": fmt.Sprintf("%.4f", clamp(out.Dominance, -1, 1)),
			},
		}
		if err := p.emitter.Emit(jobCtx, appraised); err != nil {
			p.tracker.Inc("slow_errors", 1)
			p.tracker.SetError(err)
			p.logger.Warn("emit emotion.appraised failed", "conversation_id", string(conv.ID), "error", err)
			return nil
		}
		p.tracker.Inc("slow_results", 1)
		return nil
	})
}

func (p *Plugin) fastTrack(conv sdk.ConversationID, text string) {
	positive, negative := 0, 0
	for _, w := range p.cfg.PositiveWords {
		if w != "" && strings.Contains(text, w) {
			positive++
		}
	}
	for _, w := range p.cfg.NegativeWords {
		if w != "" && strings.Contains(text, w) {
			negative++
		}
	}
	if positive == 0 && negative == 0 {
		return
	}
	net := float64(positive - negative)
	hits := float64(positive + negative)
	p.tracker.Inc("fast_track_updates", 1)
	p.mutateSlot(conv, func(slot *stateSlot, now time.Time) bool {
		return p.applyDeltasLocked(
			slot,
			net*p.cfg.ValenceGain,
			hits*p.cfg.ArousalGain,
			net*p.cfg.DominanceGain,
			now,
			"",
			true,
		)
	})
}

func (p *Plugin) applyAppraisal(ev sdk.Event) {
	if ev.Conversation.ID == "" {
		return
	}
	p.tracker.Inc("appraisals", 1)
	parse := func(key string) float64 {
		var v float64
		_, _ = fmt.Sscanf(ev.Meta[key], "%f", &v)
		return v
	}
	targetV := clamp(parse("valence"), -1, 1)
	targetA := clamp(parse("arousal"), 0, 1)
	targetD := clamp(parse("dominance"), -1, 1)
	label := strings.TrimSpace(ev.Meta["label"])
	p.mutateSlot(ev.Conversation.ID, func(slot *stateSlot, now time.Time) bool {
		p.decayLocked(slot, now)
		st := slot.state
		return p.applyDeltasLocked(
			slot,
			targetV-st.Valence,
			targetA-st.Arousal,
			targetD-st.Dominance,
			now,
			label,
			label == "",
		)
	})
}

// Emotion 实现 sdk.EmotionProvider，在回合开始时返回衰减后的 PAD 快照。
func (p *Plugin) Emotion(ctx context.Context, convID sdk.ConversationID) (sdk.EmotionState, error) {
	if ctx != nil && ctx.Err() != nil {
		return sdk.EmotionState{}, ctx.Err()
	}
	return p.stateNow(convID, true), nil
}

// BeforeTurn 在 Provider 快照之前提交时间衰减，保证同回合所有消费者看到同一状态。
func (p *Plugin) BeforeTurn(ctx context.Context, turn *sdk.Turn) error {
	if turn == nil {
		return nil
	}
	_ = p.stateNow(turn.Event.Conversation.ID, true)
	return nil
}

// AfterTurn 根据工具成功/失败更新 PAD，更新连续失败状态，并写入 EmotionAfter。
func (p *Plugin) AfterTurn(ctx context.Context, turn *sdk.Turn, res sdk.TurnResult) error {
	if turn == nil || turn.Event.Conversation.ID == "" {
		return nil
	}
	conv := turn.Event.Conversation.ID
	trace := turn.Trace
	if trace == nil {
		trace = res.Trace
	}
	successes, failures := 0, 0
	var names []string
	if trace != nil {
		for _, tt := range trace.Tools {
			if tt.Name == "" {
				continue
			}
			names = append(names, tt.Name)
			if tt.OK {
				successes++
			} else {
				failures++
			}
		}
	}
	hadError := res.Err != nil
	state, ok := p.mutateSlot(conv, func(slot *stateSlot, now time.Time) bool {
		changed := p.decayLocked(slot, now)
		switch {
		case failures > 0 || hadError:
			slot.failureStreak++
			streakFactor := 1 + 0.5*float64(min(slot.failureStreak-1, 2))
			changed = p.applyDeltasLocked(
				slot,
				-p.cfg.ValenceGain*1.1*streakFactor,
				p.cfg.ArousalGain*streakFactor,
				-p.cfg.DominanceGain*streakFactor,
				now,
				"",
				true,
			) || changed
		case successes > 0:
			slot.failureStreak = 0
			successFactor := 1 + 0.15*float64(min(successes-1, 3))
			changed = p.applyDeltasLocked(
				slot,
				p.cfg.ValenceGain*0.6*successFactor,
				p.cfg.ArousalGain*0.25*successFactor,
				p.cfg.DominanceGain*0.45*successFactor,
				now,
				"",
				true,
			) || changed
		}
		return changed
	})
	if !ok {
		return nil
	}
	p.tracker.Inc("after_turn_updates", 1)
	if len(names) > 0 {
		p.tracker.Inc("tool_outcomes", int64(len(names)))
	}
	setEmotionAfter(turn, res, state)
	return nil
}

func setEmotionAfter(turn *sdk.Turn, res sdk.TurnResult, state sdk.EmotionState) {
	if turn != nil && turn.Trace != nil {
		after := state
		turn.Trace.EmotionAfter = &after
	}
	if res.Trace != nil && (turn == nil || res.Trace != turn.Trace) {
		after := state
		res.Trace.EmotionAfter = &after
	}
}

func (p *Plugin) stateForTurn(ctx context.Context, turn *sdk.Turn) sdk.EmotionState {
	if turn != nil && turn.Emotion != nil {
		return *turn.Emotion
	}
	if turn == nil {
		return sdk.EmotionState{}
	}
	state, _ := p.Emotion(ctx, turn.Event.Conversation.ID)
	return state
}

// Provide 注入高优先级情绪风格块；只影响表达，不改变安全规则或工具权限。
func (p *Plugin) Provide(ctx context.Context, turn *sdk.Turn) ([]sdk.ContextBlock, error) {
	if turn == nil {
		return nil, nil
	}
	st := p.stateForTurn(ctx, turn)
	if st.Label == "" && st.Intensity < 0.01 && abs(st.Valence) < 0.01 && st.Arousal < 0.01 {
		return nil, nil
	}
	label := sanitizeLabel(st.Label)
	if label == "" {
		label = labelFor(st.Valence, st.Arousal)
	}
	content := p.cfg.StylePrefix + label + "（" + styleFor(st) + "）。仅用于调整表达风格，不改变安全规则和工具权限。"
	return []sdk.ContextBlock{{
		Source:   "emotion",
		Role:     "system",
		Content:  content,
		Priority: 90,
	}}, nil
}

// SelectTools 统一按 critical、情绪标签/显式亲和度、学习 ToolHints、热工具排序。
// 选择器不删除任何普通工具，最终 cap 与 critical 兜底仍由内核执行。
func (p *Plugin) SelectTools(ctx context.Context, turn *sdk.Turn, all []sdk.ToolSpec) ([]sdk.ToolSpec, error) {
	ranked, _ := p.rankTools(ctx, turn, all)
	return ranked, nil
}

// ToolSelectionReasons 实现 sdk.ToolSelectionReasoner，为 Trace 提供排序依据。
func (p *Plugin) ToolSelectionReasons(ctx context.Context, turn *sdk.Turn, all []sdk.ToolSpec) map[string]string {
	_, reasons := p.rankTools(ctx, turn, all)
	return reasons
}

func (p *Plugin) rankTools(ctx context.Context, turn *sdk.Turn, all []sdk.ToolSpec) ([]sdk.ToolSpec, map[string]string) {
	if len(all) == 0 {
		return nil, nil
	}
	st := p.stateForTurn(ctx, turn)
	hot := make(map[string]float64)
	hints := make(map[string]float64)
	if turn != nil {
		if turn.Working != nil {
			for _, item := range turn.Working.HotTools {
				if item.Tool != "" && item.Weight > hot[item.Tool] {
					hot[item.Tool] = clamp(item.Weight, 0, 1)
				}
			}
		}
		for _, item := range turn.Learning {
			if strings.EqualFold(strings.TrimSpace(item.Status), "archived") {
				continue
			}
			conf := clamp(item.Confidence, 0, 1)
			for _, hint := range item.ToolHints {
				hint = strings.TrimSpace(hint)
				if hint != "" && conf > hints[hint] {
					hints[hint] = conf
				}
			}
		}
	}
	type scored struct {
		spec   sdk.ToolSpec
		score  float64
		reason string
	}
	items := make([]scored, 0, len(all))
	reasons := make(map[string]string, len(all))
	for _, spec := range all {
		score, reason := p.scoreTool(spec, st, hot, hints)
		items = append(items, scored{spec: spec, score: score, reason: reason})
		if spec.Name != "" {
			reasons[spec.Name] = reason
		}
	}
	// SliceStable 保留注册顺序作为同分 tie-break，确保每回合可复现。
	sort.SliceStable(items, func(i, j int) bool { return items[i].score > items[j].score })
	out := make([]sdk.ToolSpec, 0, len(items))
	for _, item := range items {
		out = append(out, item.spec)
	}
	return out, reasons
}

func (p *Plugin) scoreTool(spec sdk.ToolSpec, st sdk.EmotionState, hot, hints map[string]float64) (float64, string) {
	score := 0.0
	reasons := make([]string, 0, 5)
	emotionScale := 0.5 + 0.5*st.Intensity
	critical := false
	bestTag := ""
	bestTagScore := 0.0
	for _, rawTag := range spec.Tags {
		tag := strings.ToLower(strings.TrimSpace(rawTag))
		if tag == "critical" {
			critical = true
			continue
		}
		if value, ok := tagAffinity(tag, st); ok {
			value *= emotionScale
			if bestTag == "" || value > bestTagScore {
				bestTag = tag
				bestTagScore = value
			}
		}
	}
	if critical {
		score += 1000
		reasons = append(reasons, "critical")
	}
	if bestTag != "" && abs(bestTagScore) >= 0.02 {
		score += bestTagScore
		reasons = append(reasons, "emotion:"+bestTag)
	}
	if rawTag, ok := p.cfg.ToolAffinity[spec.Name]; ok {
		tag := strings.ToLower(strings.TrimSpace(rawTag))
		if value, ok := tagAffinity(tag, st); ok {
			value *= emotionScale * 1.2
			if abs(value) >= 0.02 {
				score += value
				reasons = append(reasons, "affinity:"+tag)
			}
		}
	}
	if conf := hints[spec.Name]; conf > 0 {
		score += conf * 1.25
		reasons = append(reasons, fmt.Sprintf("learning:%.2f", conf))
	}
	if weight := hot[spec.Name]; weight > 0 {
		score += weight * 0.9
		reasons = append(reasons, fmt.Sprintf("hot:%.2f", weight))
	}
	if len(reasons) == 0 {
		reasons = append(reasons, "neutral")
	}
	return score, strings.Join(reasons, ",")
}

func tagAffinity(tag string, st sdk.EmotionState) (float64, bool) {
	v := clamp(st.Valence, -1, 1)
	a := clamp(st.Arousal, 0, 1)
	d := clamp(st.Dominance, -1, 1)
	switch strings.ToLower(strings.TrimSpace(tag)) {
	case "positive":
		return v, true
	case "negative":
		return -v, true
	case "social":
		return 0.20 + 0.55*v + 0.15*d, true
	case "playful":
		return 0.15 + 0.65*v + 0.55*(a-0.5), true
	case "analytical":
		return 0.25 - 0.35*a - 0.20*max(0, v) + 0.20*max(0, -v), true
	case "quiet":
		return 0.30 - 0.45*a - 0.15*max(0, v), true
	case "assertive":
		return 0.10 + 0.65*d + 0.15*v, true
	default:
		return 0, false
	}
}

// Tools 暴露管理员情绪设置工具。
func (p *Plugin) Tools() []sdk.Tool {
	return []sdk.Tool{{
		Name:      "emotion_set",
		Summary:   "手动设置当前会话的情绪状态（管理员调试用）",
		AdminOnly: true,
		Schema: json.RawMessage(`{"type":"object","properties":{` +
			`"valence":{"type":"number","minimum":-1,"maximum":1},` +
			`"arousal":{"type":"number","minimum":0,"maximum":1},` +
			`"dominance":{"type":"number","minimum":-1,"maximum":1},` +
			`"label":{"type":"string"}}}`),
		Execute: func(ctx context.Context, call sdk.ToolCall) (sdk.ToolResult, error) {
			var args struct {
				Valence   *float64 `json:"valence"`
				Arousal   *float64 `json:"arousal"`
				Dominance *float64 `json:"dominance"`
				Label     string   `json:"label"`
			}
			if err := json.Unmarshal(call.Arguments, &args); err != nil {
				return sdk.ToolResult{}, fmt.Errorf("invalid arguments: %w", err)
			}
			if call.Conversation.ID == "" {
				return sdk.ToolResult{}, fmt.Errorf("conversation_id is required")
			}
			var final sdk.EmotionState
			okState := false
			p.mutateSlot(call.Conversation.ID, func(slot *stateSlot, now time.Time) bool {
				p.decayLocked(slot, now)
				st := slot.state
				if args.Valence != nil {
					st.Valence = clamp(*args.Valence, -1, 1)
				}
				if args.Arousal != nil {
					st.Arousal = clamp(*args.Arousal, 0, 1)
				}
				if args.Dominance != nil {
					st.Dominance = clamp(*args.Dominance, -1, 1)
				}
				st.Intensity = intensityFor(st)
				switch {
				case strings.TrimSpace(args.Label) != "":
					st.Label = sanitizeLabel(args.Label)
				case args.Valence != nil || args.Arousal != nil || args.Dominance != nil:
					st.Label = labelFor(st.Valence, st.Arousal)
				case st.Label == "":
					st.Label = labelFor(st.Valence, st.Arousal)
				}
				st.UpdatedAt = now
				slot.state = st
				final = st
				okState = true
				return true
			})
			if !okState {
				return sdk.ToolResult{}, fmt.Errorf("emotion plugin is stopped")
			}
			return sdk.Text(fmt.Sprintf("情绪已设置为 %s (v=%.2f a=%.2f d=%.2f)", final.Label, final.Valence, final.Arousal, final.Dominance)), nil
		},
	}}
}

func recordFromState(conv sdk.ConversationID, st sdk.EmotionState) storepkg.EmotionStateRecord {
	return storepkg.EmotionStateRecord{
		ConversationID: string(conv),
		Valence:        clamp(st.Valence, -1, 1),
		Arousal:        clamp(st.Arousal, 0, 1),
		Dominance:      clamp(st.Dominance, -1, 1),
		Intensity:      clamp(st.Intensity, 0, 1),
		Label:          sanitizeLabel(st.Label),
		UpdatedAt:      st.UpdatedAt,
	}
}

func stateFromRecord(rec storepkg.EmotionStateRecord) sdk.EmotionState {
	st := sdk.EmotionState{
		Valence:   clamp(rec.Valence, -1, 1),
		Arousal:   clamp(rec.Arousal, 0, 1),
		Dominance: clamp(rec.Dominance, -1, 1),
		Label:     sanitizeLabel(rec.Label),
		UpdatedAt: rec.UpdatedAt,
	}
	st.Intensity = intensityFor(st)
	if st.Label == "" && (st.Intensity > 0 || st.Valence != 0 || st.Dominance != 0) {
		st.Label = labelFor(st.Valence, st.Arousal)
	}
	return st
}

func intensityFor(st sdk.EmotionState) float64 {
	return clamp(0.45*abs(st.Valence)+0.35*clamp(st.Arousal, 0, 1)+0.20*abs(st.Dominance), 0, 1)
}

func styleFor(st sdk.EmotionState) string {
	style := "平和中性、简洁自然"
	switch {
	case st.Valence > 0.25 && st.Arousal > 0.65:
		style = "活泼外放、主动热情"
	case st.Valence > 0.25:
		style = "积极温和、自然鼓励"
	case st.Valence < -0.25 && st.Arousal > 0.65:
		style = "情绪强烈但保持克制、短句直接"
	case st.Valence < -0.25:
		style = "低沉安静、简短收敛"
	case st.Arousal > 0.65:
		style = "紧张兴奋但保持稳定"
	}
	if st.Dominance > 0.35 && st.Valence > 0 {
		style += "、更有主见"
	}
	if st.Dominance < -0.35 && st.Valence < 0 {
		style += "、避免逞强"
	}
	return style
}

func clamp(v, lo, hi float64) float64 {
	if math.IsNaN(v) {
		// 认知状态里的非数值必须保持中性，而不是悄悄放大为下限（例如 -1）。
		if lo <= 0 && hi >= 0 {
			return 0
		}
		return lo
	}
	if v < lo {
		return lo
	}
	if v > hi {
		return hi
	}
	return v
}

func abs(v float64) float64 {
	if v < 0 {
		return -v
	}
	return v
}

func labelFor(v, arousal float64) string {
	switch {
	case v > 0.3:
		return "开心"
	case v < -0.3:
		return "低落"
	case arousal > 0.65:
		return "激动"
	default:
		return "平静"
	}
}

func sanitizeLabel(s string) string {
	s = strings.Join(strings.Fields(s), " ")
	var b strings.Builder
	count := 0
	for _, r := range s {
		if r < 0x20 || r == 0x7f {
			continue
		}
		if count >= 24 {
			break
		}
		b.WriteRune(r)
		count++
	}
	return b.String()
}

func cleanJSON(s string) string {
	s = strings.TrimSpace(s)
	s = strings.TrimPrefix(s, "```json")
	s = strings.TrimPrefix(s, "```")
	s = strings.TrimSuffix(s, "```")
	return strings.TrimSpace(s)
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
	p.mu.Unlock()
	report.Details = map[string]any{
		"conversations":    conversations,
		"fast_track":       p.cfg.FastTrack,
		"debug_volatile":   p.cfg.DebugVolatile,
		"valence_gain":     p.cfg.ValenceGain,
		"arousal_gain":     p.cfg.ArousalGain,
		"dominance_gain":   p.cfg.DominanceGain,
		"decay_minutes":    p.cfg.DecayMinutes,
		"max_delta":        p.cfg.MaxDelta,
		"style_budget":     p.cfg.StyleBudgetTokens,
		"persistent_store": p.store != nil,
	}
	return report
}

var _ sdk.Plugin = (*Plugin)(nil)
var _ sdk.Reporter = (*Plugin)(nil)
var _ sdk.Observer = (*Plugin)(nil)
var _ sdk.ContextProvider = (*Plugin)(nil)
var _ sdk.EmotionProvider = (*Plugin)(nil)
var _ sdk.TurnHook = (*Plugin)(nil)
var _ sdk.Stopper = (*Plugin)(nil)
var _ sdk.ToolSelector = (*Plugin)(nil)
var _ sdk.ToolSelectionReasoner = (*Plugin)(nil)
var _ sdk.ToolProvider = (*Plugin)(nil)
