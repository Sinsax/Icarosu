package kernel

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sort"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"icarosu/internal/sdk"
)

// TurnOptions 是回合引擎的依赖。
type TurnOptions struct {
	Logger             *slog.Logger
	Clock              sdk.Clock
	LLM                sdk.LLM
	Actions            sdk.ActionSink
	Tools              sdk.ToolInvoker
	Providers          []sdk.ContextProvider
	Hooks              []sdk.TurnHook
	Policies           []sdk.Policy
	OutputPolicies     []sdk.OutputPolicy
	Decider            sdk.Decider
	Renderer           sdk.Renderer
	Responder          sdk.Responder
	ToolSelector       sdk.ToolSelector
	WorkingSetProvider sdk.WorkingSetProvider
	EmotionProvider    sdk.EmotionProvider
	LearningProvider   sdk.LearningProvider
	Emitter            sdk.Emitter
	OutputRetries      int
	MaxContextTokens   int
	MaxToolRounds      int
	MaxSelectedTools   int
	Timeout            time.Duration
}

// TurnEngine 执行一次“观察 → 上下文 → 决策 → 生成 → 发送”的回合。
type TurnEngine struct {
	opts  TurnOptions
	tools sdk.ToolInvoker
	seq   atomic.Uint64
}

// NewTurnEngine 创建回合引擎。
func NewTurnEngine(opts TurnOptions) *TurnEngine {
	if opts.Logger == nil {
		opts.Logger = slog.Default()
	}
	if opts.Clock == nil {
		opts.Clock = realClock{}
	}
	if opts.Timeout <= 0 {
		opts.Timeout = 20 * time.Second
	}
	if opts.MaxContextTokens <= 0 {
		opts.MaxContextTokens = 3000
	}
	if opts.MaxToolRounds <= 0 {
		opts.MaxToolRounds = 5
	}
	if opts.MaxSelectedTools <= 0 {
		opts.MaxSelectedTools = 16
	}
	if opts.OutputRetries <= 0 {
		opts.OutputRetries = 1
	}
	tools := opts.Tools
	if tools == nil {
		tools = newToolRegistry(opts.Logger, nil)
	}
	return &TurnEngine{opts: opts, tools: tools}
}

// RegisterTool 注册一个工具（仅当引擎使用内置工具表时可用）。
func (e *TurnEngine) RegisterTool(t sdk.Tool) error {
	reg, ok := e.tools.(*toolRegistry)
	if !ok {
		return fmt.Errorf("tool invoker does not support registration")
	}
	return reg.Register(t)
}

func (e *TurnEngine) log() *slog.Logger {
	return e.opts.Logger.With("module", "turn")
}

func (e *TurnEngine) nextTurnID() sdk.TurnID {
	return sdk.TurnID(fmt.Sprintf("t_%d_%d", time.Now().UnixNano(), e.seq.Add(1)))
}

// Run 执行一个回合。
func (e *TurnEngine) Run(ctx context.Context, ev sdk.Event) (sdk.TurnResult, error) {
	started := time.Now()
	turn := &sdk.Turn{
		ID:    e.nextTurnID(),
		Event: ev,
	}
	trace := &sdk.Trace{
		TurnID:         turn.ID,
		EventID:        ev.ID,
		ConversationID: ev.Conversation.ID,
		ActorID:        ev.Actor.ID,
		StartedAt:      started,
	}
	turn.Trace = trace
	defer func() {
		elapsed := time.Since(started).Milliseconds()
		trace.LatencyMS = elapsed
		// AfterTurn hooks may replace turn.Trace; latency must be recorded on the
		// final trace that is returned to the caller.
		if turn.Trace != nil && turn.Trace != trace {
			turn.Trace.LatencyMS = elapsed
		}
	}()

	for _, hook := range e.opts.Hooks {
		if err := e.callHook(ctx, hook, true, turn, sdk.TurnResult{}); err != nil {
			e.log().Warn("before-turn hook failed", "turn_id", turn.ID, "conversation_id", ev.Conversation.ID, "error", err)
			trace.Errors = append(trace.Errors, sdk.TraceError{Stage: "hook.before", Code: string(sdk.ErrPluginPanic), Message: err.Error()})
			decision := sdk.Decision{Kind: sdk.DecisionSilent, Reason: "hook_error"}
			turn.Decision = decision
			trace.Decision = decision
			return e.finish(ctx, turn, decision, err)
		}
	}

	// 认知快照是回合级只读投影。Provider 失败时记录 Trace 并继续，不能阻塞主回合。
	if e.opts.WorkingSetProvider != nil {
		ws, err := e.snapshotWorkingSet(ctx, ev.Conversation.ID)
		if err != nil {
			elog := e.log().With("turn_id", turn.ID, "conversation_id", ev.Conversation.ID, "plugin_id", "working_set")
			elog.Warn("working set provider failed", "error", err)
			trace.Errors = append(trace.Errors, sdk.TraceError{Stage: "provider.working_set", Code: "provider_error", Message: err.Error()})
		} else {
			ws = cloneWorkingSet(ws)
			turn.Working = &ws
			trace.WorkingSummaryTokens = estimateTokens(ws.Summary)
			if ws.SummaryHealth != nil {
				health := *ws.SummaryHealth
				trace.Summary = &health
			}
			for _, msg := range ws.Recent {
				trace.WorkingRecentTokens += estimateTokens(msg.Text)
			}
		}
	}
	if e.opts.EmotionProvider != nil {
		state, err := e.snapshotEmotion(ctx, ev.Conversation.ID)
		if err != nil {
			e.log().Warn("emotion provider failed", "turn_id", turn.ID, "conversation_id", ev.Conversation.ID, "error", err)
			trace.Errors = append(trace.Errors, sdk.TraceError{Stage: "provider.emotion", Code: "provider_error", Message: err.Error()})
		} else {
			stateCopy := state
			turn.Emotion = &stateCopy
			before := state
			trace.EmotionBefore = &before
		}
	}
	if e.opts.LearningProvider != nil {
		items, err := e.snapshotLearning(ctx, ev.Conversation.ID)
		if err != nil {
			e.log().Warn("learning provider failed", "turn_id", turn.ID, "conversation_id", ev.Conversation.ID, "error", err)
			trace.Errors = append(trace.Errors, sdk.TraceError{Stage: "provider.learning", Code: "provider_error", Message: err.Error()})
		} else {
			turn.Learning = cloneLearningItems(items)
		}
	}

	providers := append([]sdk.ContextProvider(nil), e.opts.Providers...)
	sort.SliceStable(providers, func(i, j int) bool { return providers[i].Priority() > providers[j].Priority() })
	remaining := e.opts.MaxContextTokens
	for _, p := range providers {
		blocks, err := e.callProvider(ctx, p, turn)
		if err != nil {
			trace.Errors = append(trace.Errors, sdk.TraceError{Stage: "context." + p.ID(), Code: "context_error", Message: err.Error()})
			e.log().Warn("context provider failed", "turn_id", turn.ID, "conversation_id", ev.Conversation.ID, "plugin_id", p.ID(), "error", err)
			continue
		}
		providerRemaining := remaining
		if budget := p.Budget(); budget > 0 && budget < providerRemaining {
			providerRemaining = budget
		}
		for _, b := range blocks {
			if b.Role == "" {
				b.Role = "system"
			}
			if b.Tokens <= 0 {
				b.Tokens = estimateTokens(b.Content)
			}
			if b.Tokens > providerRemaining {
				truncated, tokens := truncateBlockContent(b.Content, providerRemaining)
				if truncated == "" {
					trace.Blocks = append(trace.Blocks, sdk.TraceBlock{Source: b.Source, Tokens: b.Tokens, Priority: b.Priority, Omitted: true})
					continue
				}
				b.Content = truncated
				b.Tokens = tokens
				providerRemaining -= tokens
				remaining -= tokens
				turn.Blocks = append(turn.Blocks, b)
				trace.Blocks = append(trace.Blocks, sdk.TraceBlock{Source: b.Source, Tokens: tokens, Priority: b.Priority, Truncated: true})
				continue
			}
			providerRemaining -= b.Tokens
			remaining -= b.Tokens
			turn.Blocks = append(turn.Blocks, b)
			trace.Blocks = append(trace.Blocks, sdk.TraceBlock{Source: b.Source, Tokens: b.Tokens, Priority: b.Priority})
		}
	}

	for _, policy := range e.opts.Policies {
		if err := e.callPolicy(ctx, policy, turn); err != nil {
			e.log().Info("policy blocked turn", "turn_id", turn.ID, "conversation_id", ev.Conversation.ID, "reason", err.Error())
			decision := sdk.Decision{Kind: sdk.DecisionSilent, Reason: "policy:" + err.Error()}
			turn.Decision = decision
			trace.Decision = decision
			return e.finish(ctx, turn, decision, nil)
		}
	}

	decision, err := e.decide(ctx, turn)
	if err != nil {
		e.log().Warn("decider failed", "turn_id", turn.ID, "conversation_id", ev.Conversation.ID, "error", err)
		decision = sdk.Decision{Kind: sdk.DecisionSilent, Reason: "decider_error"}
		turn.Decision = decision
		e.setTraceDecision(turn, decision)
		trace.Errors = append(trace.Errors, sdk.TraceError{Stage: "decider", Code: string(sdk.ErrPluginPanic), Message: err.Error()})
		return e.finish(ctx, turn, decision, err)
	}
	turn.Decision = decision
	trace.Decision = decision
	e.cancelDeferrals(decision.CancelDeferrals)
	if decision.Kind == sdk.DecisionDefer {
		return e.deferDecision(ctx, turn, decision)
	}
	if decision.Kind != sdk.DecisionReply {
		return e.finish(ctx, turn, decision, nil)
	}

	reply, err := e.generate(ctx, turn, trace)
	if err != nil {
		return e.finish(ctx, turn, decision, err)
	}
	if err := e.checkOutput(ctx, turn, reply); err != nil {
		blockedErr := err
		reply, err = e.degradeOutput(ctx, turn, reply, blockedErr, trace)
		if err != nil {
			e.log().Info("output policy blocked reply", "turn_id", turn.ID, "conversation_id", ev.Conversation.ID, "reason", blockedErr.Error())
			silent := sdk.Decision{Kind: sdk.DecisionSilent, Reason: "output_policy"}
			turn.Decision = silent
			e.setTraceDecision(turn, silent)
			trace.Errors = append(trace.Errors, sdk.TraceError{Stage: "output_policy", Code: string(sdk.ErrPermission), Message: blockedErr.Error()})
			return e.finish(ctx, turn, silent, nil)
		}
	}
	actions, err := e.render(ctx, turn, reply)
	if err != nil {
		e.log().Warn("render failed", "turn_id", turn.ID, "conversation_id", ev.Conversation.ID, "error", err)
		return e.finish(ctx, turn, decision, err)
	}
	for i := range actions {
		if actions[i].ID == "" {
			actions[i].ID = fmt.Sprintf("%s:%d", turn.ID, i)
		}
		if actions[i].TurnID == "" {
			actions[i].TurnID = turn.ID
		}
		if actions[i].Conversation.ID == "" {
			actions[i].Conversation = ev.Conversation
		}
		if actions[i].Actor == "" {
			actions[i].Actor = ev.Self
		}
		if actions[i].IdempotencyKey == "" {
			actions[i].IdempotencyKey = actions[i].ID
		}
		turn.Actions = append(turn.Actions, actions[i])
		if e.opts.Actions != nil {
			ok := true
			var sendErr string
			sendCtx, cancel := context.WithTimeout(ctx, e.opts.Timeout)
			err := e.opts.Actions.Send(sendCtx, actions[i])
			cancel()
			if err != nil {
				ok = false
				sendErr = err.Error()
			}
			trace.Actions = append(trace.Actions, sdk.TraceAction{
				Adapter: string(actions[i].Conversation.AdapterID),
				Parts:   len(actions[i].Parts),
				OK:      ok,
				Error:   sendErr,
			})
		}
	}

	return e.finish(ctx, turn, decision, nil)
}

// deferDecision 处理“稍后再看”的决策：按 Deferral 延迟重新投递事件，超过 MaxAttempts 后降级为观察。
func (e *TurnEngine) deferDecision(ctx context.Context, turn *sdk.Turn, decision sdk.Decision) (sdk.TurnResult, error) {
	d := decision.Defer
	attempts := 0
	if turn.Event.Meta != nil {
		attempts, _ = strconv.Atoi(turn.Event.Meta["defer_attempt"])
	}
	if d == nil || d.After <= 0 {
		e.log().Info("defer without schedule treated as observe", "turn_id", turn.ID, "conversation_id", turn.Event.Conversation.ID)
		observe := sdk.Decision{Kind: sdk.DecisionObserve, Reason: "defer_without_schedule"}
		turn.Decision = observe
		e.setTraceDecision(turn, observe)
		return e.finish(ctx, turn, observe, nil)
	}
	if d.MaxAttempts > 0 && attempts >= d.MaxAttempts {
		observe := sdk.Decision{Kind: sdk.DecisionObserve, Reason: "defer_max_attempts"}
		turn.Decision = observe
		e.setTraceDecision(turn, observe)
		return e.finish(ctx, turn, observe, nil)
	}
	if e.opts.Emitter == nil {
		// 无法重新投递时不要丢事件：降级为 observe 继续回合。
		e.log().Info("defer without emitter treated as observe", "turn_id", turn.ID, "conversation_id", turn.Event.Conversation.ID)
		observe := sdk.Decision{Kind: sdk.DecisionObserve, Reason: "defer_unavailable"}
		turn.Decision = observe
		e.setTraceDecision(turn, observe)
		return e.finish(ctx, turn, observe, nil)
	}
	next := turn.Event
	next.Meta = make(map[string]string, len(turn.Event.Meta)+3)
	for k, v := range turn.Event.Meta {
		next.Meta[k] = v
	}
	next.Meta["defer_attempt"] = strconv.Itoa(attempts + 1)
	next.Meta["original_event_id"] = string(turn.Event.ID)
	if d.CancelKey != "" {
		next.Meta["defer_cancel_key"] = d.CancelKey
	}
	baseID := string(turn.Event.ID)
	if baseID == "" {
		baseID = string(turn.ID)
	}
	next.ID = sdk.EventID(fmt.Sprintf("%s:defer:%d", baseID, attempts+1))
	var err error
	if d.CancelKey != "" {
		if keyed, ok := e.opts.Emitter.(sdk.KeyedEmitter); ok {
			err = keyed.EmitAfterKeyed(ctx, d.After, next, d.CancelKey)
		} else {
			err = e.opts.Emitter.EmitAfter(ctx, d.After, next)
		}
	} else {
		err = e.opts.Emitter.EmitAfter(ctx, d.After, next)
	}
	if err != nil {
		e.log().Warn("defer emit failed", "turn_id", turn.ID, "conversation_id", turn.Event.Conversation.ID, "error", err)
		turn.Trace.Errors = append(turn.Trace.Errors, sdk.TraceError{Stage: "defer", Code: "emit_failed", Message: err.Error()})
		return e.finish(ctx, turn, decision, err)
	}
	e.log().Info("turn deferred", "turn_id", turn.ID, "conversation_id", turn.Event.Conversation.ID, "after_ms", d.After.Milliseconds(), "attempt", attempts+1)
	return e.finish(ctx, turn, decision, nil)
}

// cancelDeferrals 撤销 Decider 明确要求撤销的延迟事件。旧 Emitter 未实现
// KeyedEmitter 时无法撤销，但不影响本回合继续执行。
func (e *TurnEngine) cancelDeferrals(keys []string) {
	if len(keys) == 0 {
		return
	}
	keyed, ok := e.opts.Emitter.(sdk.KeyedEmitter)
	if !ok {
		return
	}
	for _, key := range keys {
		if key != "" {
			keyed.CancelDeferred(key)
		}
	}
}

// setTraceDecision 将内核层的最终决策覆盖同步回 Trace 和注意力快照。
// 例如延迟次数耗尽后，插件给出的 defer 会被内核降级为 observe。
func (e *TurnEngine) setTraceDecision(turn *sdk.Turn, decision sdk.Decision) {
	if turn == nil || turn.Trace == nil {
		return
	}
	turn.Trace.Decision = decision
	if turn.Trace.Attention != nil {
		turn.Trace.Attention.FinalDecision = decision.Kind
		turn.Trace.Attention.FinalReason = decision.Reason
	}
}

// degradeOutput 在输出策略拦截后尝试降级：先用策略自身的 OutputSanitizer 改写，
// 仍不通过时调用一次 LLM 按违规原因重写；都失败则返回错误由调用方静默。
func (e *TurnEngine) degradeOutput(ctx context.Context, turn *sdk.Turn, reply string, blockedErr error, trace *sdk.Trace) (string, error) {
	if sanitized, ok := e.sanitizeOutput(ctx, turn, reply); ok {
		e.log().Info("output policy sanitized reply", "turn_id", turn.ID, "conversation_id", turn.Event.Conversation.ID, "reason", blockedErr.Error())
		if trace != nil {
			trace.Errors = append(trace.Errors, sdk.TraceError{Stage: "output_policy", Code: "output_sanitized", Message: blockedErr.Error()})
		}
		return sanitized, nil
	}
	if rewritten, ok := e.rewriteOutput(ctx, turn, reply, blockedErr); ok {
		e.log().Info("output policy rewrote reply", "turn_id", turn.ID, "conversation_id", turn.Event.Conversation.ID, "reason", blockedErr.Error())
		if trace != nil {
			trace.Errors = append(trace.Errors, sdk.TraceError{Stage: "output_policy", Code: "output_rewritten", Message: blockedErr.Error()})
		}
		return rewritten, nil
	}
	return "", blockedErr
}

func (e *TurnEngine) sanitizeOutput(ctx context.Context, turn *sdk.Turn, reply string) (string, bool) {
	changed := false
	current := reply
	for _, policy := range e.opts.OutputPolicies {
		sanitizer, ok := policy.(sdk.OutputSanitizer)
		if !ok {
			continue
		}
		c, cancel := context.WithTimeout(ctx, e.opts.Timeout)
		var out string
		var err error
		func() {
			defer func() {
				if r := recover(); r != nil {
					err = fmt.Errorf("output sanitizer panic: %v", r)
				}
			}()
			out, err = sanitizer.SanitizeOutput(c, turn, current)
		}()
		cancel()
		if err != nil || strings.TrimSpace(out) == "" || out == current {
			continue
		}
		current = out
		changed = true
	}
	if !changed {
		return "", false
	}
	if err := e.checkOutput(ctx, turn, current); err != nil {
		return "", false
	}
	return current, true
}

func (e *TurnEngine) rewriteOutput(ctx context.Context, turn *sdk.Turn, reply string, blockedErr error) (string, bool) {
	if e.opts.LLM == nil || e.opts.OutputRetries <= 0 {
		return "", false
	}
	current := reply
	for attempt := 0; attempt < e.opts.OutputRetries; attempt++ {
		c, cancel := context.WithTimeout(ctx, e.opts.Timeout)
		messages := []sdk.Message{
			{Role: "system", Content: "你是回复改写助手。下面这条回复违反了规则：" + blockedErr.Error() + "。请改写为不违反规则、意思相近、简短自然的回复，只输出改写后的文本。"},
			{Role: "user", Content: current},
		}
		out, err := e.opts.LLM.Chat(c, messages)
		cancel()
		if err != nil {
			return "", false
		}
		out = strings.TrimSpace(out)
		if out == "" {
			return "", false
		}
		current = out
		if err := e.checkOutput(ctx, turn, current); err == nil {
			return current, true
		}
	}
	return "", false
}

// estimateTokens 是上下文的粗略 token 估算（约 3 个字符 1 token）。
func estimateTokens(s string) int {
	if s == "" {
		return 0
	}
	return len([]rune(s))/3 + 1
}

// truncateBlockContent 按剩余 token 预算截断上下文块；预算不足 1 token 时返回空。
func truncateBlockContent(content string, maxTokens int) (string, int) {
	if maxTokens <= 0 {
		return "", 0
	}
	maxRunes := maxTokens*3 - 1
	runes := []rune(content)
	if len(runes) <= maxRunes {
		return content, estimateTokens(content)
	}
	if maxRunes <= 1 {
		return "…", estimateTokens("…")
	}
	truncated := string(runes[:maxRunes-1]) + "…"
	return truncated, estimateTokens(truncated)
}

func (e *TurnEngine) finish(ctx context.Context, turn *sdk.Turn, decision sdk.Decision, err error) (sdk.TurnResult, error) {
	res := sdk.TurnResult{
		TurnID:   turn.ID,
		Decision: decision,
		Actions:  append([]sdk.Action(nil), turn.Actions...),
		Trace:    turn.Trace,
		Err:      err,
	}
	for _, hook := range e.opts.Hooks {
		if hookErr := e.callHook(ctx, hook, false, turn, res); hookErr != nil {
			e.log().Warn("after-turn hook failed", "turn_id", turn.ID, "conversation_id", turn.Event.Conversation.ID, "error", hookErr)
			if turn.Trace != nil {
				turn.Trace.Errors = append(turn.Trace.Errors, sdk.TraceError{Stage: "hook.after", Code: string(sdk.ErrPluginPanic), Message: hookErr.Error()})
			}
		}
	}
	// AfterTurn 可以补充 Trace，或调整 turn.Actions；返回结果以钩子执行后的最终状态为准。
	res.Actions = append([]sdk.Action(nil), turn.Actions...)
	res.Trace = turn.Trace
	return res, err
}

func (e *TurnEngine) snapshotWorkingSet(ctx context.Context, convID sdk.ConversationID) (state sdk.WorkingSet, err error) {
	c, cancel := context.WithTimeout(ctx, e.opts.Timeout)
	defer cancel()
	defer func() {
		if r := recover(); r != nil {
			err = fmt.Errorf("working set provider panic: %v", r)
		}
	}()
	return e.opts.WorkingSetProvider.WorkingSet(c, convID)
}

// toolSelectionReasons 调用可选排序说明接口；说明失败不影响实际工具选择。
func (e *TurnEngine) toolSelectionReasons(ctx context.Context, reasoner sdk.ToolSelectionReasoner, turn *sdk.Turn, all []sdk.ToolSpec) (reasons map[string]string) {
	c, cancel := context.WithTimeout(ctx, e.opts.Timeout)
	defer cancel()
	defer func() {
		if r := recover(); r != nil {
			reasons = nil
			e.log().Warn("tool selection reasoner panic", "turn_id", turn.ID, "conversation_id", turn.Event.Conversation.ID, "panic", r)
		}
	}()
	raw := reasoner.ToolSelectionReasons(c, turn, append([]sdk.ToolSpec(nil), all...))
	if len(raw) == 0 {
		return nil
	}
	reasons = make(map[string]string, len(raw))
	for name, reason := range raw {
		if name != "" && reason != "" {
			reasons[name] = reason
		}
	}
	return reasons
}

func (e *TurnEngine) snapshotEmotion(ctx context.Context, convID sdk.ConversationID) (state sdk.EmotionState, err error) {
	c, cancel := context.WithTimeout(ctx, e.opts.Timeout)
	defer cancel()
	defer func() {
		if r := recover(); r != nil {
			err = fmt.Errorf("emotion provider panic: %v", r)
		}
	}()
	return e.opts.EmotionProvider.Emotion(c, convID)
}

func (e *TurnEngine) snapshotLearning(ctx context.Context, convID sdk.ConversationID) (items []sdk.LearningItem, err error) {
	c, cancel := context.WithTimeout(ctx, e.opts.Timeout)
	defer cancel()
	defer func() {
		if r := recover(); r != nil {
			err = fmt.Errorf("learning provider panic: %v", r)
		}
	}()
	return e.opts.LearningProvider.Learning(c, convID)
}

func cloneWorkingSet(in sdk.WorkingSet) sdk.WorkingSet {
	out := in
	out.Recent = append([]sdk.MessageSummary(nil), in.Recent...)
	out.HotTools = append([]sdk.ToolHotness(nil), in.HotTools...)
	out.HotMemories = cloneMemoryItems(in.HotMemories)
	if in.SummaryHealth != nil {
		health := *in.SummaryHealth
		out.SummaryHealth = &health
	}
	return out
}

func cloneMemoryItems(in []sdk.MemoryItem) []sdk.MemoryItem {
	if len(in) == 0 {
		return nil
	}
	out := make([]sdk.MemoryItem, len(in))
	for i, item := range in {
		out[i] = item
		out[i].Tags = append([]string(nil), item.Tags...)
	}
	return out
}

func cloneLearningItems(in []sdk.LearningItem) []sdk.LearningItem {
	if len(in) == 0 {
		return nil
	}
	out := make([]sdk.LearningItem, len(in))
	for i, item := range in {
		out[i] = item
		out[i].ToolHints = append([]string(nil), item.ToolHints...)
		out[i].Tags = append([]string(nil), item.Tags...)
	}
	return out
}

func (e *TurnEngine) decide(ctx context.Context, turn *sdk.Turn) (sdk.Decision, error) {
	if e.opts.Decider == nil {
		return defaultDecision(turn.Event), nil
	}
	c, cancel := context.WithTimeout(ctx, e.opts.Timeout)
	defer cancel()
	var decision sdk.Decision
	var err error
	func() {
		defer func() {
			if r := recover(); r != nil {
				err = fmt.Errorf("decider panic: %v", r)
			}
		}()
		decision, err = e.opts.Decider.Decide(c, turn)
	}()
	if err != nil {
		return sdk.Decision{}, err
	}
	if decision.Kind == "" {
		decision.Kind = sdk.DecisionReply
	}
	return decision, nil
}

func (e *TurnEngine) generate(ctx context.Context, turn *sdk.Turn, trace *sdk.Trace) (string, error) {
	if e.opts.Responder != nil {
		reply, err := e.callResponder(ctx, turn)
		if !errors.Is(err, sdk.ErrResponderFallback) {
			return reply, err
		}
	}
	return e.defaultGenerate(ctx, turn, trace)
}

func (e *TurnEngine) defaultGenerate(ctx context.Context, turn *sdk.Turn, trace *sdk.Trace) (string, error) {
	if e.opts.LLM == nil {
		return "", fmt.Errorf("llm is not configured")
	}
	allTools := e.tools.ListTools()
	selected := e.selectTools(ctx, turn, allTools, trace)
	turn.Tools = selected
	messages := e.buildMessages(turn)
	defs := definitionsFor(selected)
	return e.runToolLoop(ctx, messages, defs, turn)
}

func (e *TurnEngine) callResponder(ctx context.Context, turn *sdk.Turn) (string, error) {
	c, cancel := context.WithTimeout(ctx, e.opts.Timeout)
	defer cancel()
	var reply string
	var err error
	func() {
		defer func() {
			if r := recover(); r != nil {
				err = fmt.Errorf("responder panic: %v", r)
			}
		}()
		reply, err = e.opts.Responder.Respond(c, turn)
	}()
	return reply, err
}

func (e *TurnEngine) selectTools(ctx context.Context, turn *sdk.Turn, all []sdk.ToolSpec, trace *sdk.Trace) []sdk.ToolSpec {
	limit := e.opts.MaxSelectedTools
	result := &sdk.TraceToolSelection{Limit: limit, Reasons: make(map[string]string)}
	if trace != nil {
		trace.ToolSelection = result
	}

	// 建立注册表快照并保留原始顺序。重复的输入描述只保留第一条。
	byName := make(map[string]sdk.ToolSpec, len(all))
	allOrder := make([]string, 0, len(all))
	for _, spec := range all {
		if _, exists := byName[spec.Name]; exists {
			continue
		}
		byName[spec.Name] = spec
		allOrder = append(allOrder, spec.Name)
	}

	raw := make([]sdk.ToolSpec, 0, len(allOrder))
	for _, name := range allOrder {
		raw = append(raw, byName[name])
	}
	registered := append([]sdk.ToolSpec(nil), raw...)
	selectorUsed := e.opts.ToolSelector != nil
	fallback := false
	if selectorUsed {
		result.Selector = toolSelectorName(e.opts.ToolSelector)
		c, cancel := context.WithTimeout(ctx, e.opts.Timeout)
		var out []sdk.ToolSpec
		var err error
		func() {
			defer func() {
				if r := recover(); r != nil {
					err = fmt.Errorf("tool selector panic: %v", r)
				}
			}()
			out, err = e.opts.ToolSelector.SelectTools(c, turn, raw)
		}()
		cancel()
		if err != nil {
			fallback = true
			result.Fallback = true
			e.log().Warn("tool selector failed; falling back to all tools", "turn_id", turn.ID, "conversation_id", turn.Event.Conversation.ID, "selector", result.Selector, "error", err)
			if trace != nil {
				trace.Errors = append(trace.Errors, sdk.TraceError{Stage: "tool_selector", Code: "selector_error", Message: err.Error()})
			}
		} else {
			raw = out
			if reasoner, ok := e.opts.ToolSelector.(sdk.ToolSelectionReasoner); ok {
				result.RankingReasons = e.toolSelectionReasons(ctx, reasoner, turn, registered)
			}
		}
	} else {
		result.Selector = "all"
	}

	candidateSeen := make(map[string]bool, len(raw))
	candidateNames := make([]string, 0, len(raw))
	duplicateNames := make(map[string]bool)
	unknownNames := make([]string, 0)
	unknownSeen := make(map[string]bool)
	for _, spec := range raw {
		name := spec.Name
		if _, ok := byName[name]; !ok {
			display := name
			if display == "" {
				display = "<empty>"
			}
			if !unknownSeen[display] {
				unknownSeen[display] = true
				unknownNames = append(unknownNames, display)
			}
			continue
		}
		if candidateSeen[name] {
			duplicateNames[name] = true
			continue
		}
		candidateSeen[name] = true
		candidateNames = append(candidateNames, name)
	}

	// critical 工具永远保留；选择器漏掉它们时按注册顺序补回。
	criticalCount := 0
	for _, name := range allOrder {
		if isCriticalTool(byName[name]) {
			criticalCount++
			if !candidateSeen[name] {
				candidateSeen[name] = true
				candidateNames = append(candidateNames, name)
			}
		}
	}
	ordinaryLimit := -1
	if limit > 0 {
		ordinaryLimit = limit - criticalCount
		if ordinaryLimit < 0 {
			ordinaryLimit = 0
		}
	}

	selected := make([]sdk.ToolSpec, 0, len(candidateNames))
	kept := make(map[string]bool, len(candidateNames))
	ordinaryKept := 0
	primaryReason := make(map[string]string, len(allOrder))
	for _, name := range candidateNames {
		spec := byName[name]
		if isCriticalTool(spec) {
			selected = append(selected, spec)
			kept[name] = true
			primaryReason[name] = "critical"
			continue
		}
		if ordinaryLimit < 0 || ordinaryKept < ordinaryLimit {
			selected = append(selected, spec)
			kept[name] = true
			ordinaryKept++
			if !selectorUsed {
				primaryReason[name] = "all"
			} else if fallback {
				primaryReason[name] = "fallback"
			} else {
				primaryReason[name] = "selector"
			}
			continue
		}
		primaryReason[name] = "cap"
	}

	dropped := make([]string, 0, len(allOrder)-len(selected)+len(unknownNames))
	for _, name := range allOrder {
		if kept[name] {
			continue
		}
		if candidateSeen[name] {
			if primaryReason[name] == "" {
				primaryReason[name] = "cap"
			}
		} else {
			primaryReason[name] = "not_selected"
		}
		dropped = append(dropped, name)
	}
	for _, name := range unknownNames {
		primaryReason[name] = "unknown"
		dropped = append(dropped, name)
	}

	for name, reason := range primaryReason {
		if duplicateNames[name] {
			reason += "+duplicate"
		}
		result.Reasons[name] = reason
	}
	result.Kept = make([]string, 0, len(selected))
	for _, spec := range selected {
		result.Kept = append(result.Kept, spec.Name)
	}
	result.Dropped = dropped
	return selected
}

func toolSelectorName(selector sdk.ToolSelector) string {
	if named, ok := selector.(interface{ ID() string }); ok {
		if id := named.ID(); id != "" {
			return id
		}
	}
	if named, ok := selector.(interface{ Name() string }); ok {
		if name := named.Name(); name != "" {
			return name
		}
	}
	return fmt.Sprintf("%T", selector)
}

func isCriticalTool(spec sdk.ToolSpec) bool {
	for _, tag := range spec.Tags {
		if strings.EqualFold(strings.TrimSpace(tag), "critical") {
			return true
		}
	}
	return false
}

func (e *TurnEngine) buildMessages(turn *sdk.Turn) []sdk.Message {
	messages := make([]sdk.Message, 0, len(turn.Blocks)+2)
	for _, b := range turn.Blocks {
		role := b.Role
		if role == "" {
			role = "system"
		}
		messages = append(messages, sdk.Message{Role: role, Content: b.Content})
	}
	messages = append(messages, sdk.Message{Role: "user", Content: eventText(turn.Event)})
	return messages
}

// runToolLoop 执行 LLM 单轮调用与工具调用循环。
func (e *TurnEngine) runToolLoop(ctx context.Context, messages []sdk.Message, defs []sdk.ToolDefinition, turn *sdk.Turn) (string, error) {
	return e.runToolLoopWith(ctx, messages, defs, turn, e.opts.MaxToolRounds, nil)
}

// runToolLoopWith 是主回合与子 Agent 共用的工具循环。
// nextContext 非空时，每轮调用 LLM 前刷新消息。
func (e *TurnEngine) runToolLoopWith(ctx context.Context, messages []sdk.Message, defs []sdk.ToolDefinition, turn *sdk.Turn, maxRounds int, nextContext func(context.Context) ([]sdk.Message, error)) (string, error) {
	trace := turn.Trace
	if maxRounds <= 0 {
		maxRounds = e.opts.MaxToolRounds
	}
	llmCtx, cancel := context.WithTimeout(ctx, e.opts.Timeout)
	defer cancel()
	for round := 1; round <= maxRounds; round++ {
		if nextContext != nil {
			refreshed, err := nextContext(llmCtx)
			if err != nil {
				if trace != nil {
					trace.Errors = append(trace.Errors, sdk.TraceError{Stage: "agent.next_context", Code: "context_error", Message: err.Error()})
				}
			} else if len(refreshed) > 0 {
				messages = append(append([]sdk.Message(nil), refreshed...), messages...)
			}
		}
		started := time.Now()
		var resp sdk.Response
		var err error
		func() {
			defer func() {
				if r := recover(); r != nil {
					err = fmt.Errorf("llm panic: %v", r)
				}
			}()
			resp, err = e.opts.LLM.Complete(llmCtx, messages, defs)
		}()
		var calledTools []string
		for _, tc := range resp.ToolCalls {
			calledTools = append(calledTools, tc.Name)
		}
		if trace != nil {
			trace.LLM = append(trace.LLM, sdk.TraceLLM{
				Round:     round,
				Tools:     calledTools,
				LatencyMS: time.Since(started).Milliseconds(),
				Error:     errString(err),
			})
		}
		if err != nil {
			e.log().Warn("llm completion failed", "turn_id", turn.ID, "conversation_id", turn.Event.Conversation.ID, "round", round, "duration_ms", time.Since(started).Milliseconds(), "error", err)
			return "", err
		}
		if trace != nil {
			e.log().Debug("llm completion", "turn_id", turn.ID, "conversation_id", turn.Event.Conversation.ID, "round", round, "duration_ms", time.Since(started).Milliseconds(), "tool_calls", len(resp.ToolCalls))
		}
		if len(resp.ToolCalls) == 0 {
			return resp.Content, nil
		}
		messages = append(messages, sdk.Message{Role: "assistant", Content: resp.Content, ToolCalls: append([]sdk.LLMToolCall(nil), resp.ToolCalls...)})
		for _, tc := range resp.ToolCalls {
			toolStarted := time.Now()
			res, toolErr := e.tools.Invoke(llmCtx, sdk.ToolCall{
				ID:           sdk.ToolCallID(tc.ID),
				Name:         tc.Name,
				Arguments:    []byte(tc.Arguments),
				TurnID:       turn.ID,
				EventID:      turn.Event.ID,
				Conversation: turn.Event.Conversation,
				Actor:        turn.Event.Actor,
			})
			if trace != nil {
				trace.Tools = append(trace.Tools, sdk.TraceTool{
					Name:      tc.Name,
					LatencyMS: time.Since(toolStarted).Milliseconds(),
					OK:        toolErr == nil,
					Error:     errString(toolErr),
				})
			}
			if toolErr != nil {
				e.log().Warn("tool call failed in turn", "turn_id", turn.ID, "conversation_id", turn.Event.Conversation.ID, "tool", tc.Name, "duration_ms", time.Since(toolStarted).Milliseconds(), "error", toolErr)
			}
			content := sdk.ResultText(res)
			if toolErr != nil {
				if isPermissionDenied(toolErr) {
					content = "tool error: permission denied"
				} else {
					content = "tool error: " + toolErr.Error()
				}
			}
			messages = append(messages, sdk.Message{Role: "tool", ToolCallID: tc.ID, Content: content})
		}
	}
	return "", fmt.Errorf("llm tool calling exceeded max rounds")
}

// GenerateWithContext 按指定上下文与工具集运行后台 Agent 生成（也供本地直接调用）。
func (e *TurnEngine) GenerateWithContext(ctx context.Context, turn *sdk.Turn, messages []sdk.Message, tools []string, maxRounds int, nextContext func(context.Context) ([]sdk.Message, error)) (string, error) {
	if e.opts.LLM == nil {
		return "", fmt.Errorf("llm is not configured")
	}
	all := e.tools.ListTools()
	if len(tools) > 0 {
		allowed := make(map[string]bool, len(tools))
		for _, name := range tools {
			allowed[name] = true
		}
		filtered := make([]sdk.ToolSpec, 0, len(all))
		for _, spec := range all {
			if allowed[spec.Name] {
				filtered = append(filtered, spec)
			}
		}
		all = filtered
	}
	selected := e.selectTools(ctx, turn, all, turn.Trace)
	turn.Tools = selected
	defs := definitionsFor(selected)
	return e.runToolLoopWith(ctx, messages, defs, turn, maxRounds, nextContext)
}

func isPermissionDenied(err error) bool {
	if sdkErr, ok := err.(*sdk.Error); ok && sdkErr.Code == sdk.ErrPermission {
		return true
	}
	return false
}

func (e *TurnEngine) render(ctx context.Context, turn *sdk.Turn, reply string) ([]sdk.Action, error) {
	if e.opts.Renderer == nil {
		return []sdk.Action{{
			Conversation: turn.Event.Conversation,
			Actor:        turn.Event.Self,
			Parts:        []sdk.Part{{Type: sdk.PartText, Text: reply}},
		}}, nil
	}
	c, cancel := context.WithTimeout(ctx, e.opts.Timeout)
	defer cancel()
	var actions []sdk.Action
	var err error
	func() {
		defer func() {
			if r := recover(); r != nil {
				err = fmt.Errorf("renderer panic: %v", r)
			}
		}()
		actions, err = e.opts.Renderer.Render(c, turn, reply)
	}()
	return actions, err
}

func (e *TurnEngine) callProvider(ctx context.Context, p sdk.ContextProvider, turn *sdk.Turn) (blocks []sdk.ContextBlock, err error) {
	c, cancel := context.WithTimeout(ctx, e.opts.Timeout)
	defer cancel()
	defer func() {
		if r := recover(); r != nil {
			err = fmt.Errorf("context provider panic: %v", r)
		}
	}()
	return p.Provide(c, turn)
}

func (e *TurnEngine) callHook(ctx context.Context, h sdk.TurnHook, before bool, turn *sdk.Turn, res sdk.TurnResult) (err error) {
	c, cancel := context.WithTimeout(ctx, e.opts.Timeout)
	defer cancel()
	defer func() {
		if r := recover(); r != nil {
			err = fmt.Errorf("turn hook panic: %v", r)
		}
	}()
	if before {
		return h.BeforeTurn(c, turn)
	}
	return h.AfterTurn(c, turn, res)
}

func (e *TurnEngine) checkOutput(ctx context.Context, turn *sdk.Turn, reply string) error {
	for _, policy := range e.opts.OutputPolicies {
		c, cancel := context.WithTimeout(ctx, e.opts.Timeout)
		err := func() (err error) {
			defer func() {
				if r := recover(); r != nil {
					err = fmt.Errorf("output policy panic: %v", r)
				}
			}()
			return policy.CheckOutput(c, turn, reply)
		}()
		cancel()
		if err != nil {
			return err
		}
	}
	return nil
}

func (e *TurnEngine) callPolicy(ctx context.Context, p sdk.Policy, turn *sdk.Turn) (err error) {
	c, cancel := context.WithTimeout(ctx, e.opts.Timeout)
	defer cancel()
	defer func() {
		if r := recover(); r != nil {
			err = fmt.Errorf("policy panic: %v", r)
		}
	}()
	return p.Check(c, turn)
}

func defaultDecision(ev sdk.Event) sdk.Decision {
	if ev.Kind != "message.created" {
		return sdk.Decision{Kind: sdk.DecisionObserve, Reason: "non_message"}
	}
	if ev.Conversation.Kind == "private" || ev.Conversation.Kind == "local" {
		return sdk.Decision{Kind: sdk.DecisionReply, Reason: ev.Conversation.Kind}
	}
	for _, m := range ev.Mentions {
		if m == ev.Self {
			return sdk.Decision{Kind: sdk.DecisionReply, Reason: "at_bot"}
		}
	}
	return sdk.Decision{Kind: sdk.DecisionObserve, Reason: "not_addressed"}
}

func eventText(ev sdk.Event) string {
	var b strings.Builder
	for _, p := range ev.Parts {
		switch p.Type {
		case sdk.PartText:
			b.WriteString(p.Text)
		case sdk.PartImage:
			b.WriteString("[图片]")
		case sdk.PartAudio:
			b.WriteString("[语音]")
		case sdk.PartFile:
			b.WriteString("[文件]")
		}
	}
	text := strings.TrimSpace(b.String())
	if text == "" {
		return "（对方发来非文本消息）"
	}
	return text
}

func errString(err error) string {
	if err == nil {
		return ""
	}
	return err.Error()
}
