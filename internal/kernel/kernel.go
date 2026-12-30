package kernel

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"time"

	"icarosu/internal/sdk"
)

// Options 是内核的可选依赖。
type Options struct {
	Logger           *slog.Logger
	Clock            sdk.Clock
	LLM              sdk.LLM
	Timeout          time.Duration
	SchedulerWorkers int
	SchedulerBuffer  int
	TraceLimit       int
	DedupTTL         time.Duration
	DedupMax         int
	MaxToolRounds    int
	MaxSelectedTools int
	MaxContextTokens int
	RunnerWorkers    int
}

// PluginInfo 是插件状态快照。
type PluginInfo struct {
	ID     string
	Name   string
	Health sdk.Health
}

// Kernel 是插件注册、生命周期与回合引擎的微内核。
type Kernel struct {
	opts        Options
	reg         *registry
	tools       *toolRegistry
	actions     *actionRouter
	engine      *TurnEngine
	observers   []sdk.Observer
	scheduler   *Scheduler
	adapters    []sdk.Adapter
	engineMu    sync.RWMutex
	turnMu      sync.RWMutex
	schedMu     sync.RWMutex
	controlMu   sync.Mutex
	healthMu    sync.Mutex
	dedupMu     sync.Mutex
	seen        map[sdk.EventID]time.Time
	dedupTTL    time.Duration
	dedupMax    int
	startedIDs  []string
	started     bool
	startedAt   time.Time
	traceMu     sync.Mutex
	traces      []sdk.Trace
	traceLimit  int
	health      map[string]sdk.Health
	metrics     *Metrics
	runner      *backgroundRunner
	agent       *agentRunner
	timers      map[*lifecycleTimer]struct{}
	keyedTimers map[string]*lifecycleTimer
	timersMu    sync.Mutex
	timersOpen  bool
	timerGen    uint64
	timerWG     sync.WaitGroup
}

type lifecycleTimer struct {
	timer      *time.Timer
	cancel     context.CancelFunc
	generation uint64
}

var errTimersNotRunning = errors.New("kernel timers are not running")

// New 创建内核；零值 Options 会被补上默认 logger/clock/timeout。
func New(opts Options) *Kernel {
	if opts.Logger == nil {
		opts.Logger = slog.Default()
	}
	if opts.Clock == nil {
		opts.Clock = realClock{}
	}
	if opts.Timeout <= 0 {
		opts.Timeout = 5 * time.Second
	}
	if opts.TraceLimit <= 0 {
		opts.TraceLimit = 200
	}
	if opts.DedupTTL <= 0 {
		opts.DedupTTL = 10 * time.Minute
	}
	if opts.DedupMax <= 0 {
		opts.DedupMax = 10000
	}
	if opts.MaxToolRounds <= 0 {
		opts.MaxToolRounds = 5
	}
	if opts.MaxSelectedTools <= 0 {
		opts.MaxSelectedTools = 16
	}
	if opts.MaxContextTokens <= 0 {
		opts.MaxContextTokens = 3000
	}
	if opts.RunnerWorkers <= 0 {
		opts.RunnerWorkers = 4
	}
	metrics := &Metrics{}
	k := &Kernel{
		opts:       opts,
		reg:        newRegistry(),
		tools:      newToolRegistry(opts.Logger, metrics),
		actions:    newActionRouter(opts.Logger, metrics),
		traceLimit: opts.TraceLimit,
		health:     make(map[string]sdk.Health),
		metrics:    metrics,
		seen:       make(map[sdk.EventID]time.Time),
		dedupTTL:   opts.DedupTTL,
		dedupMax:   opts.DedupMax,
	}
	k.runner = newBackgroundRunner(k)
	k.agent = newAgentRunner(k)
	k.keyedTimers = make(map[string]*lifecycleTimer)
	return k
}

func (k *Kernel) moduleLogger(module string) *slog.Logger {
	return k.opts.Logger.With("module", module)
}

// Runner 返回通用后台任务执行器。
func (k *Kernel) Runner() sdk.Runner { return k.runner }

// Agent 返回建立在 Runner 之上的子 Agent 执行器（LLM + 工具循环）。
func (k *Kernel) Agent() sdk.Agent { return k.agent }

// Emitter 返回事件回投器。
func (k *Kernel) Emitter() sdk.Emitter { return k }

// Emit 把事件重新提交到会话队列。
func (k *Kernel) Emit(ctx context.Context, ev sdk.Event) error {
	k.schedMu.RLock()
	scheduler := k.scheduler
	k.schedMu.RUnlock()
	if scheduler == nil {
		return fmt.Errorf("scheduler is not running")
	}
	return scheduler.Submit(ctx, ev)
}

// EmitAfter 延迟投递事件；只有当前启动生命周期仍有效时才允许投递。
func (k *Kernel) EmitAfter(ctx context.Context, delay time.Duration, ev sdk.Event) error {
	if delay <= 0 {
		k.timersMu.Lock()
		defer k.timersMu.Unlock()
		if !k.timersOpen {
			return errTimersNotRunning
		}
		return k.Emit(ctx, ev)
	}

	waitCtx, cancel := context.WithCancel(context.Background())
	k.timersMu.Lock()
	if !k.timersOpen {
		k.timersMu.Unlock()
		cancel()
		return errTimersNotRunning
	}
	generation := k.timerGen
	timer := time.NewTimer(delay)
	entry := &lifecycleTimer{timer: timer, cancel: cancel, generation: generation}
	if k.timers == nil {
		k.timers = make(map[*lifecycleTimer]struct{})
	}
	k.timers[entry] = struct{}{}
	k.timerWG.Add(1)
	k.timersMu.Unlock()

	go func() {
		defer k.timerWG.Done()
		defer k.removeLifecycleTimer(entry)
		defer cancel()
		select {
		case <-timer.C:
			k.deliverTimerEvent(generation, ev)
		case <-waitCtx.Done():
			timer.Stop()
		}
	}()
	return nil
}

// EmitAfterKeyed 延迟投递事件，并以 cancelKey 替换同键旧定时器。
func (k *Kernel) EmitAfterKeyed(ctx context.Context, delay time.Duration, ev sdk.Event, cancelKey string) error {
	if cancelKey == "" {
		return k.EmitAfter(ctx, delay, ev)
	}
	if delay <= 0 {
		k.timersMu.Lock()
		if !k.timersOpen {
			k.timersMu.Unlock()
			return errTimersNotRunning
		}
		old := k.keyedTimers[cancelKey]
		delete(k.keyedTimers, cancelKey)
		err := k.Emit(ctx, ev)
		k.timersMu.Unlock()
		if old != nil {
			old.timer.Stop()
			old.cancel()
		}
		return err
	}

	waitCtx, cancel := context.WithCancel(context.Background())
	k.timersMu.Lock()
	if !k.timersOpen {
		k.timersMu.Unlock()
		cancel()
		return errTimersNotRunning
	}
	generation := k.timerGen
	timer := time.NewTimer(delay)
	entry := &lifecycleTimer{timer: timer, cancel: cancel, generation: generation}
	old := k.keyedTimers[cancelKey]
	k.keyedTimers[cancelKey] = entry
	k.timerWG.Add(1)
	k.timersMu.Unlock()
	if old != nil {
		old.timer.Stop()
		old.cancel()
	}

	go func() {
		defer k.timerWG.Done()
		defer cancel()
		select {
		case <-timer.C:
			k.deliverKeyedTimer(cancelKey, entry, ev)
		case <-waitCtx.Done():
			timer.Stop()
		}
	}()
	return nil
}

func (k *Kernel) removeLifecycleTimer(entry *lifecycleTimer) {
	k.timersMu.Lock()
	delete(k.timers, entry)
	k.timersMu.Unlock()
}

func (k *Kernel) deliverTimerEvent(generation uint64, ev sdk.Event) {
	k.timersMu.Lock()
	defer k.timersMu.Unlock()
	if !k.timersOpen || k.timerGen != generation {
		return
	}
	if err := k.Emit(context.Background(), ev); err != nil {
		k.moduleLogger("kernel").Debug("delayed event dropped", "kind", ev.Kind, "error", err)
	}
}

func (k *Kernel) deliverKeyedTimer(cancelKey string, entry *lifecycleTimer, ev sdk.Event) {
	k.timersMu.Lock()
	defer k.timersMu.Unlock()
	if !k.timersOpen || k.timerGen != entry.generation || k.keyedTimers[cancelKey] != entry {
		return
	}
	delete(k.keyedTimers, cancelKey)
	if err := k.Emit(context.Background(), ev); err != nil {
		k.moduleLogger("kernel").Debug("delayed event dropped", "kind", ev.Kind, "error", err)
	}
}

// CancelDeferred 撤销指定键尚未触发的延迟事件；其余定时器不受影响。
func (k *Kernel) CancelDeferred(cancelKey string) {
	if cancelKey == "" {
		return
	}
	k.timersMu.Lock()
	entry := k.keyedTimers[cancelKey]
	delete(k.keyedTimers, cancelKey)
	k.timersMu.Unlock()
	if entry != nil {
		entry.timer.Stop()
		entry.cancel()
	}
}

func (k *Kernel) openTimers() {
	k.timersMu.Lock()
	k.timerGen++
	k.timers = make(map[*lifecycleTimer]struct{})
	k.timersOpen = true
	k.timersMu.Unlock()
}

func (k *Kernel) stopTimers() {
	k.timersMu.Lock()
	k.timersOpen = false
	k.timerGen++
	timers := make([]*lifecycleTimer, 0, len(k.timers))
	for entry := range k.timers {
		timers = append(timers, entry)
	}
	k.timers = make(map[*lifecycleTimer]struct{})
	keyed := k.keyedTimers
	k.keyedTimers = make(map[string]*lifecycleTimer)
	k.timersMu.Unlock()
	for _, entry := range timers {
		entry.timer.Stop()
		entry.cancel()
	}
	for _, entry := range keyed {
		entry.timer.Stop()
		entry.cancel()
	}
	k.timerWG.Wait()
}

var _ sdk.Emitter = (*Kernel)(nil)

// Register 注册插件实例；注册阶段校验 ID 唯一与单例接口冲突。
func (k *Kernel) Register(plugins ...sdk.Plugin) error {
	k.controlMu.Lock()
	defer k.controlMu.Unlock()
	if k.started {
		return fmt.Errorf("cannot register plugins after kernel started")
	}
	for _, p := range plugins {
		if err := k.reg.register(p); err != nil {
			return err
		}
	}
	if err := singletonConflicts(k.reg.records, k.reg.order); err != nil {
		return err
	}
	return nil
}

// buildEngine 从已注册的插件中收集回合依赖。
func (k *Kernel) buildEngine(ctx context.Context) error {
	var (
		decider        sdk.Decider
		renderer       sdk.Renderer
		responder      sdk.Responder
		selector       sdk.ToolSelector
		workingSet     sdk.WorkingSetProvider
		emotion        sdk.EmotionProvider
		learning       sdk.LearningProvider
		providers      []sdk.ContextProvider
		hooks          []sdk.TurnHook
		policies       []sdk.Policy
		outputPolicies []sdk.OutputPolicy
		observers      []sdk.Observer
	)
	for _, id := range k.reg.order {
		rec := k.reg.records[id]
		if rec == nil {
			continue
		}
		p := rec.plugin
		if d, ok := p.(sdk.Decider); ok {
			decider = d
		}
		if r, ok := p.(sdk.Renderer); ok {
			renderer = r
		}
		if r, ok := p.(sdk.Responder); ok {
			responder = r
		}
		if s, ok := p.(sdk.ToolSelector); ok {
			selector = s
		}
		if ws, ok := p.(sdk.WorkingSetProvider); ok {
			workingSet = ws
		}
		if em, ok := p.(sdk.EmotionProvider); ok {
			emotion = em
		}
		if lp, ok := p.(sdk.LearningProvider); ok {
			learning = lp
		}
		if cp, ok := p.(sdk.ContextProvider); ok {
			providers = append(providers, cp)
		}
		if h, ok := p.(sdk.TurnHook); ok {
			hooks = append(hooks, h)
		}
		if pol, ok := p.(sdk.Policy); ok {
			policies = append(policies, pol)
		}
		if op, ok := p.(sdk.OutputPolicy); ok {
			outputPolicies = append(outputPolicies, op)
		}
		if o, ok := p.(sdk.Observer); ok {
			observers = append(observers, o)
		}
	}
	engine := NewTurnEngine(TurnOptions{
		Logger:             k.opts.Logger,
		Clock:              k.opts.Clock,
		LLM:                k.opts.LLM,
		Actions:            k.actions,
		Tools:              k.tools,
		Providers:          providers,
		Hooks:              hooks,
		Policies:           policies,
		OutputPolicies:     outputPolicies,
		Decider:            decider,
		Renderer:           renderer,
		Responder:          responder,
		ToolSelector:       selector,
		WorkingSetProvider: workingSet,
		EmotionProvider:    emotion,
		LearningProvider:   learning,
		Emitter:            k,
		MaxToolRounds:      k.opts.MaxToolRounds,
		MaxSelectedTools:   k.opts.MaxSelectedTools,
		MaxContextTokens:   k.opts.MaxContextTokens,
		Timeout:            k.opts.Timeout,
	})
	k.engineMu.Lock()
	k.observers = observers
	k.engine = engine
	k.engineMu.Unlock()
	return nil
}

// HandleEvent 先让 Observer 记录/观察，再执行一个回合。
func (k *Kernel) HandleEvent(ctx context.Context, ev sdk.Event) (sdk.TurnResult, error) {
	k.turnMu.RLock()
	defer k.turnMu.RUnlock()

	k.engineMu.RLock()
	engine := k.engine
	observers := append([]sdk.Observer(nil), k.observers...)
	k.engineMu.RUnlock()
	if engine == nil {
		return sdk.TurnResult{}, fmt.Errorf("kernel is not initialized")
	}
	k.metrics.Events.Add(1)
	if !k.markSeen(ev.ID) {
		k.metrics.EventsDup.Add(1)
		k.moduleLogger("kernel").Debug("duplicate event dropped", "event_id", ev.ID, "conversation_id", ev.Conversation.ID, "kind", ev.Kind)
		return sdk.TurnResult{Decision: sdk.Decision{Kind: sdk.DecisionSilent, Reason: "duplicate"}}, nil
	}
	k.moduleLogger("kernel").Info("event received", "event_id", ev.ID, "conversation_id", ev.Conversation.ID, "kind", ev.Kind, "adapter", ev.Conversation.AdapterID, "actor_id", ev.Actor.ID)
	if ev.Meta["defer_attempt"] == "" {
		// 延迟重投的事件不再重复触发 Observer，避免重复记录/归档。
		for _, o := range observers {
			k.observe(ctx, o, ev)
		}
	}
	k.metrics.Turns.Add(1)
	started := time.Now()
	res, err := engine.Run(ctx, ev)
	latency := time.Since(started).Milliseconds()
	k.recordTurnDecision(res.Decision)
	if err != nil {
		k.metrics.TurnErrors.Add(1)
		k.moduleLogger("kernel").Warn("turn failed", "turn_id", res.TurnID, "event_id", ev.ID, "conversation_id", ev.Conversation.ID, "duration_ms", latency, "error", err)
	} else {
		k.moduleLogger("kernel").Info("turn completed", "turn_id", res.TurnID, "event_id", ev.ID, "conversation_id", ev.Conversation.ID, "decision", string(res.Decision.Kind), "reason", res.Decision.Reason, "actions", len(res.Actions), "duration_ms", latency)
	}
	if res.Trace != nil {
		k.addTrace(*res.Trace)
	}
	return res, err
}

func (k *Kernel) recordTurnDecision(d sdk.Decision) {
	switch d.Kind {
	case sdk.DecisionReply:
		k.metrics.TurnsReply.Add(1)
	case sdk.DecisionSilent:
		k.metrics.TurnsSilent.Add(1)
	case sdk.DecisionObserve:
		k.metrics.TurnsObserve.Add(1)
	case sdk.DecisionDefer:
		k.metrics.TurnsDefer.Add(1)
	}
}

// Engine 返回当前回合引擎（可能为 nil）。
func (k *Kernel) Engine() *TurnEngine {
	k.engineMu.RLock()
	defer k.engineMu.RUnlock()
	return k.engine
}

func (k *Kernel) markSeen(id sdk.EventID) bool {
	if id == "" {
		return true
	}
	now := k.opts.Clock.Now()

	k.dedupMu.Lock()
	defer k.dedupMu.Unlock()
	if seen, ok := k.seen[id]; ok && now.Sub(seen) < k.dedupTTL {
		return false
	}
	if len(k.seen) >= k.dedupMax {
		for eventID, seenAt := range k.seen {
			if now.Sub(seenAt) >= k.dedupTTL {
				delete(k.seen, eventID)
			}
		}
	}
	if len(k.seen) >= k.dedupMax {
		var oldestID sdk.EventID
		var oldest time.Time
		for eventID, seenAt := range k.seen {
			if oldest.IsZero() || seenAt.Before(oldest) {
				oldestID, oldest = eventID, seenAt
			}
		}
		delete(k.seen, oldestID)
	}
	k.seen[id] = now
	return true
}

func (k *Kernel) addTrace(t sdk.Trace) {
	k.traceMu.Lock()
	defer k.traceMu.Unlock()
	k.traces = append(k.traces, t)
	if len(k.traces) > k.traceLimit {
		k.traces = k.traces[len(k.traces)-k.traceLimit:]
	}
}

// PluginStatuses 实现 sdk.AdminView。
func (k *Kernel) PluginStatuses() []sdk.PluginStatus {
	out := make([]sdk.PluginStatus, 0, len(k.reg.order))
	for _, id := range k.reg.order {
		rec := k.reg.records[id]
		if rec == nil {
			continue
		}
		_, hasManual := rec.plugin.(interface{ Manual() string })
		out = append(out, sdk.PluginStatus{
			ID:        id,
			Name:      pluginName(rec.plugin),
			HasManual: hasManual,
			Enabled:   true,
			Health:    k.getHealth(id),
		})
	}
	return out
}

// Metrics 实现 sdk.AdminView。
func (k *Kernel) Metrics() map[string]int64 { return k.metrics.Snapshot() }

func (k *Kernel) setHealth(id string, h sdk.Health) {
	k.healthMu.Lock()
	prev, ok := k.health[id]
	k.health[id] = h
	k.healthMu.Unlock()
	if ok && (prev.Status != h.Status || prev.Message != h.Message) {
		k.moduleLogger("kernel").Warn("plugin health changed", "plugin_id", id, "from", string(prev.Status), "to", string(h.Status), "message", h.Message)
	}
}

func (k *Kernel) getHealth(id string) sdk.Health {
	k.healthMu.Lock()
	defer k.healthMu.Unlock()
	return k.health[id]
}

// PluginManual 实现 sdk.AdminView。
func (k *Kernel) PluginManual(id string) (manual string, ok bool) {
	rec := k.reg.records[id]
	if rec == nil {
		return "", false
	}
	provider, ok := rec.plugin.(interface{ Manual() string })
	if !ok {
		return "", false
	}
	defer func() {
		if recover() != nil {
			manual, ok = "", false
		}
	}()
	return provider.Manual(), true
}

// ToolManual 实现 sdk.AdminView。
func (k *Kernel) ToolManual(name string) (string, bool) {
	t, ok := k.tools.Get(name)
	if !ok || t.Manual == "" {
		return "", false
	}
	return t.Manual, true
}

// ToolSchema 实现 sdk.AdminView。
func (k *Kernel) ToolSchema(name string) (json.RawMessage, bool) {
	t, ok := k.tools.Get(name)
	if !ok || len(t.Schema) == 0 {
		return nil, false
	}
	return append(json.RawMessage(nil), t.Schema...), true
}

// RecentTraces 返回最近 limit 条 Trace，最新在前。
func (k *Kernel) RecentTraces(limit int) []sdk.Trace {
	k.traceMu.Lock()
	defer k.traceMu.Unlock()
	if limit <= 0 || limit > len(k.traces) {
		limit = len(k.traces)
	}
	out := make([]sdk.Trace, 0, limit)
	for i := len(k.traces) - 1; i >= len(k.traces)-limit; i-- {
		out = append(out, k.traces[i])
	}
	return out
}

var _ sdk.AdminView = (*Kernel)(nil)

func (k *Kernel) observe(ctx context.Context, o sdk.Observer, ev sdk.Event) {
	defer func() {
		if r := recover(); r != nil {
			k.moduleLogger("kernel").Error("observer panic", "panic", r)
		}
	}()
	o.Observe(ctx, ev)
}

// Start 按注册顺序启动插件、注册工具与 adapter，再启动 adapter。
func (k *Kernel) Start(ctx context.Context) error {
	k.controlMu.Lock()
	defer k.controlMu.Unlock()
	if k.started {
		return nil
	}
	k.runner.reopen()
	k.openTimers()
	started := make([]string, 0, len(k.reg.order))
	rollback := func() {
		k.stopTimers()
		for i := len(started) - 1; i >= 0; i-- {
			id := started[i]
			_ = k.callStop(context.Background(), k.reg.records[id].plugin)
		}
		k.startedIDs = nil
		k.started = false
	}

	k.moduleLogger("kernel").Info("kernel starting", "plugins", len(k.reg.order), "workers", k.opts.SchedulerWorkers, "buffer", k.opts.SchedulerBuffer)
	for _, id := range k.reg.order {
		rec := k.reg.records[id]
		if err := k.callStart(ctx, rec.plugin); err != nil {
			rec.lastError = err.Error()
			k.setHealth(id, sdk.Failed(err.Error()))
			k.moduleLogger("kernel").Error("plugin start failed", "plugin_id", id, "error", err)
			rollback()
			return fmt.Errorf("start plugin %q: %w", id, err)
		}
		started = append(started, id)
		rec.running = true
		rec.startedAt = time.Now()
		rec.lastError = ""
		k.setHealth(id, sdk.Healthy())
		k.moduleLogger("kernel").Info("plugin started", "plugin_id", id)
	}

	for _, id := range k.reg.order {
		rec := k.reg.records[id]
		if tp, ok := rec.plugin.(sdk.ToolProvider); ok {
			for _, tool := range tp.Tools() {
				if err := k.tools.Register(tool); err != nil {
					rollback()
					return fmt.Errorf("register tool for %q: %w", id, err)
				}
			}
		}
		if ap, ok := rec.plugin.(sdk.AdapterProvider); ok {
			adapter := ap.Adapter()
			if adapter == nil {
				rollback()
				return fmt.Errorf("plugin %q returned nil adapter", id)
			}
			if err := k.actions.RegisterAdapter(adapter); err != nil {
				rollback()
				return fmt.Errorf("register adapter for %q: %w", id, err)
			}
			k.moduleLogger("kernel").Info("adapter registered", "plugin_id", id, "adapter", adapter.ID())
		}
	}

	if err := k.buildEngine(ctx); err != nil {
		rollback()
		return fmt.Errorf("build turn engine: %w", err)
	}
	if err := k.startAdapters(ctx); err != nil {
		rollback()
		return err
	}
	k.startedIDs = started
	k.started = true
	k.startedAt = time.Now()
	return nil
}

func (k *Kernel) startAdapters(ctx context.Context) error {
	// 调度器使用独立生命周期：进程收到 SIGTERM 时先停止 adapter，再由 Stop 排空队列；
	// 若直接继承 signal ctx，worker 会在 Stop 前退出并丢弃积压事件。
	scheduler := NewSchedulerWithOptions(context.Background(), k.opts.SchedulerWorkers, k.opts.SchedulerBuffer, func(ctx context.Context, ev sdk.Event) error {
		_, err := k.HandleEvent(ctx, ev)
		return err
	}, SchedulerOptions{Logger: k.moduleLogger("scheduler"), Metrics: k.metrics})
	k.schedMu.Lock()
	k.scheduler = scheduler
	k.schedMu.Unlock()
	for _, a := range k.actions.List() {
		adapter := a
		if err := adapter.Start(ctx, func(ctx context.Context, ev sdk.Event) {
			k.submitEvent(ctx, ev)
		}); err != nil {
			k.moduleLogger("kernel").Error("adapter start failed", "adapter", adapter.ID(), "error", err)
			return fmt.Errorf("start adapter %q: %w", adapter.ID(), err)
		}
		k.adapters = append(k.adapters, adapter)
		k.moduleLogger("kernel").Info("adapter started", "adapter", adapter.ID())
	}
	return nil
}

func (k *Kernel) submitEvent(ctx context.Context, ev sdk.Event) {
	k.schedMu.RLock()
	scheduler := k.scheduler
	k.schedMu.RUnlock()
	if scheduler != nil {
		if err := scheduler.Submit(ctx, ev); err != nil && err != ErrSchedulerClosed {
			k.metrics.EventsDropped.Add(1)
			k.moduleLogger("kernel").Warn("event dropped", "event_id", ev.ID, "conversation_id", ev.Conversation.ID, "error", err)
		}
	}
}

func (k *Kernel) stopAdapters(ctx context.Context) {
	// 先排空调度器（回合仍可向 adapter 发送），再关闭 adapter，避免在途回复丢消息。
	k.schedMu.Lock()
	scheduler := k.scheduler
	k.scheduler = nil
	k.schedMu.Unlock()
	if scheduler != nil {
		_ = scheduler.Close(ctx)
	}
	for _, a := range k.adapters {
		_ = a.Close()
	}
	k.adapters = nil
}

// Stop 先停 adapter/排空调度器，再逆序停止插件。可安全重复调用。
func (k *Kernel) Stop(ctx context.Context) error {
	k.controlMu.Lock()
	defer k.controlMu.Unlock()

	// 先取消子 agent 并等待其退出，避免排空阶段被长任务卡住。
	k.moduleLogger("kernel").Info("kernel stopping")
	k.runner.stop(ctx)
	k.stopTimers()

	// 先断开 adapter 并排空调度器；此时运行中的回合仍持有 turnMu 读锁。
	k.stopAdapters(ctx)

	// 等直接 HandleEvent 调用结束，再停插件，避免 Stop 与回合并发。
	k.turnMu.Lock()
	defer k.turnMu.Unlock()
	ids := append([]string(nil), k.startedIDs...)
	k.startedIDs = nil
	k.started = false
	err := k.stopIDs(ctx, ids)
	k.engineMu.Lock()
	k.engine = nil
	k.observers = nil
	k.engineMu.Unlock()
	k.moduleLogger("kernel").Info("kernel stopped")
	return err
}

func (k *Kernel) stopIDs(ctx context.Context, ids []string) error {
	var firstErr error
	for i := len(ids) - 1; i >= 0; i-- {
		id := ids[i]
		rec := k.reg.records[id]
		if rec == nil {
			continue
		}
		rec.running = false
		if err := k.callStop(ctx, rec.plugin); err != nil {
			rec.lastError = err.Error()
			if firstErr == nil {
				firstErr = fmt.Errorf("stop plugin %q: %w", id, err)
			}
			k.setHealth(id, sdk.Failed(err.Error()))
			k.moduleLogger("kernel").Warn("plugin stop failed", "plugin_id", id, "error", err)
			continue
		}
		k.setHealth(id, sdk.Healthy())
		k.moduleLogger("kernel").Info("plugin stopped", "plugin_id", id)
	}
	return firstErr
}

// Health 聚合插件健康状态。
func (k *Kernel) Health(ctx context.Context) sdk.Health {
	overall := sdk.Healthy()
	for _, id := range k.reg.order {
		h := k.callHealth(ctx, k.reg.records[id].plugin)
		k.setHealth(id, h)
		switch h.Status {
		case sdk.HealthFailed:
			overall = sdk.Health{Status: sdk.HealthFailed, Message: "plugin " + id + " failed", CheckedAt: k.opts.Clock.Now()}
		case sdk.HealthDegraded:
			if overall.Status == sdk.HealthOK {
				overall = sdk.Health{Status: sdk.HealthDegraded, Message: "plugin " + id + " degraded", CheckedAt: k.opts.Clock.Now()}
			}
		}
	}
	return overall
}

// Plugins 返回插件状态快照。
func (k *Kernel) Plugins() []PluginInfo {
	out := make([]PluginInfo, 0, len(k.reg.order))
	for _, id := range k.reg.order {
		rec := k.reg.records[id]
		if rec == nil {
			continue
		}
		out = append(out, PluginInfo{
			ID:     id,
			Name:   pluginName(rec.plugin),
			Health: k.getHealth(id),
		})
	}
	return out
}

type realClock struct{}

func (realClock) Now() time.Time { return time.Now() }

var _ sdk.Clock = realClock{}
