package kernel

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sort"
	"strings"
	"sync/atomic"
	"time"

	"icarosu/internal/sdk"
)

// TurnOptions 是回合引擎的依赖。
type TurnOptions struct {
	Logger           *slog.Logger
	Clock            sdk.Clock
	LLM              sdk.LLM
	Actions          sdk.ActionSink
	Tools            sdk.ToolInvoker
	Providers        []sdk.ContextProvider
	Hooks            []sdk.TurnHook
	Policies         []sdk.Policy
	OutputPolicies   []sdk.OutputPolicy
	Decider          sdk.Decider
	Renderer         sdk.Renderer
	Responder        sdk.Responder
	ToolSelector     sdk.ToolSelector
	MaxContextTokens int
	MaxToolRounds    int
	MaxSelectedTools int
	Timeout          time.Duration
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
		trace.LatencyMS = time.Since(started).Milliseconds()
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
				b.Tokens = len([]rune(b.Content))/3 + 1
			}
			if b.Tokens > providerRemaining {
				trace.Blocks = append(trace.Blocks, sdk.TraceBlock{Source: b.Source, Tokens: b.Tokens, Priority: b.Priority, Omitted: true})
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
		trace.Decision = decision
		trace.Errors = append(trace.Errors, sdk.TraceError{Stage: "decider", Code: string(sdk.ErrPluginPanic), Message: err.Error()})
		return e.finish(ctx, turn, decision, err)
	}
	turn.Decision = decision
	trace.Decision = decision
	if decision.Kind != sdk.DecisionReply {
		return e.finish(ctx, turn, decision, nil)
	}

	reply, err := e.generate(ctx, turn, trace)
	if err != nil {
		return e.finish(ctx, turn, decision, err)
	}
	if err := e.checkOutput(ctx, turn, reply); err != nil {
		e.log().Info("output policy blocked reply", "turn_id", turn.ID, "conversation_id", ev.Conversation.ID, "reason", err.Error())
		silent := sdk.Decision{Kind: sdk.DecisionSilent, Reason: "output_policy"}
		turn.Decision = silent
		trace.Decision = silent
		trace.Errors = append(trace.Errors, sdk.TraceError{Stage: "output_policy", Code: string(sdk.ErrPermission), Message: err.Error()})
		return e.finish(ctx, turn, silent, nil)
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

func (e *TurnEngine) finish(ctx context.Context, turn *sdk.Turn, decision sdk.Decision, err error) (sdk.TurnResult, error) {
	res := sdk.TurnResult{TurnID: turn.ID, Decision: decision, Actions: turn.Actions, Trace: turn.Trace, Err: err}
	for _, hook := range e.opts.Hooks {
		if hookErr := e.callHook(ctx, hook, false, turn, res); hookErr != nil {
			e.log().Warn("after-turn hook failed", "turn_id", turn.ID, "conversation_id", turn.Event.Conversation.ID, "error", hookErr)
			turn.Trace.Errors = append(turn.Trace.Errors, sdk.TraceError{Stage: "hook.after", Code: string(sdk.ErrPluginPanic), Message: hookErr.Error()})
		}
	}
	return res, err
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
	selected := all
	if e.opts.ToolSelector != nil {
		c, cancel := context.WithTimeout(ctx, e.opts.Timeout)
		var out []sdk.ToolSpec
		var err error
		func() {
			defer func() {
				if r := recover(); r != nil {
					err = fmt.Errorf("tool selector panic: %v", r)
				}
			}()
			out, err = e.opts.ToolSelector.SelectTools(c, turn, all)
		}()
		cancel()
		if err != nil {
			trace.Errors = append(trace.Errors, sdk.TraceError{Stage: "tool_selector", Code: "selector_error", Message: err.Error()})
		} else {
			selected = out
		}
	}
	if e.opts.MaxSelectedTools > 0 && len(selected) > e.opts.MaxSelectedTools {
		selected = selected[:e.opts.MaxSelectedTools]
	}
	return selected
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
