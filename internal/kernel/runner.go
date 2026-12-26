package kernel

import (
	"context"
	"fmt"
	"sync"
	"sync/atomic"
	"time"

	"icarosu/internal/sdk"
)

// backgroundRunner 是内核的通用后台任务执行器：有界并发、CancelKey 替换、
// 超时取消、panic 隔离，Stop 时取消全部任务并等待退出。
type backgroundRunner struct {
	kernel *Kernel
	sem    chan struct{}

	mu       sync.Mutex
	closed   bool
	wg       sync.WaitGroup
	seq      atomic.Uint64
	inflight map[uint64]context.CancelFunc
	byKey    map[string]uint64
}

func newBackgroundRunner(k *Kernel) *backgroundRunner {
	workers := k.opts.RunnerWorkers
	if workers <= 0 {
		workers = 4
	}
	return &backgroundRunner{
		kernel:   k,
		sem:      make(chan struct{}, workers),
		inflight: make(map[uint64]context.CancelFunc),
		byKey:    make(map[string]uint64),
	}
}

func (r *backgroundRunner) Go(ctx context.Context, job sdk.Job, fn func(context.Context) error) (cancel func()) {
	if fn == nil {
		return func() {}
	}
	r.mu.Lock()
	if r.closed {
		r.mu.Unlock()
		r.kernel.metrics.JobsDropped.Add(1)
		r.kernel.moduleLogger("runner").Warn("background job dropped", "job", job.Name, "reason", "runner closed")
		return func() {}
	}
	if job.CancelKey != "" {
		if id, ok := r.byKey[job.CancelKey]; ok {
			if prev := r.inflight[id]; prev != nil {
				prev()
			}
		}
	}
	id := r.seq.Add(1)
	var jobCtx context.Context
	var jobCancel context.CancelFunc
	if job.Deadline > 0 {
		jobCtx, jobCancel = context.WithTimeout(ctx, job.Deadline)
	} else {
		jobCtx, jobCancel = context.WithCancel(ctx)
	}
	r.inflight[id] = jobCancel
	if job.CancelKey != "" {
		r.byKey[job.CancelKey] = id
	}
	r.wg.Add(1)
	r.mu.Unlock()

	r.kernel.metrics.JobsStarted.Add(1)
	r.kernel.moduleLogger("runner").Debug("background job started", "job", job.Name, "cancel_key", job.CancelKey)
	go func() {
		defer r.wg.Done()
		defer func() {
			jobCancel()
			r.mu.Lock()
			delete(r.inflight, id)
			if job.CancelKey != "" && r.byKey[job.CancelKey] == id {
				delete(r.byKey, job.CancelKey)
			}
			r.mu.Unlock()
		}()
		defer func() {
			if rec := recover(); rec != nil {
				r.kernel.moduleLogger("runner").Error("background job panic", "job", job.Name, "panic", rec)
				r.kernel.metrics.JobsFailed.Add(1)
			}
		}()

		select {
		case r.sem <- struct{}{}:
			defer func() { <-r.sem }()
		case <-jobCtx.Done():
			return
		}
		started := time.Now()
		if err := fn(jobCtx); err != nil {
			r.kernel.metrics.JobsFailed.Add(1)
			r.kernel.moduleLogger("runner").Warn("background job failed", "job", job.Name, "duration_ms", time.Since(started).Milliseconds(), "error", err)
		} else {
			r.kernel.moduleLogger("runner").Debug("background job completed", "job", job.Name, "duration_ms", time.Since(started).Milliseconds())
		}
	}()
	return jobCancel
}

func (r *backgroundRunner) inflightCount() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return len(r.inflight)
}

func (r *backgroundRunner) reopen() {
	r.mu.Lock()
	r.closed = false
	r.mu.Unlock()
}

func (r *backgroundRunner) stop(ctx context.Context) {
	r.mu.Lock()
	r.closed = true
	for _, cancel := range r.inflight {
		cancel()
	}
	r.inflight = make(map[uint64]context.CancelFunc)
	r.byKey = make(map[string]uint64)
	r.mu.Unlock()

	done := make(chan struct{})
	go func() {
		r.wg.Wait()
		close(done)
	}()
	select {
	case <-done:
	case <-ctx.Done():
	}
}

// agentRunner 是通用 Runner 的一种用法：后台运行 LLM + 工具循环（子 Agent）。
type agentRunner struct {
	kernel *Kernel
	seq    atomic.Uint64
}

func newAgentRunner(k *Kernel) *agentRunner { return &agentRunner{kernel: k} }

func (a *agentRunner) Go(ctx context.Context, req sdk.AgentRequest, done func(sdk.AgentResult)) (cancel func()) {
	a.kernel.metrics.AgentTasks.Add(1)
	job := sdk.Job{Name: req.Name, CancelKey: req.CancelKey, Deadline: req.Deadline}
	return a.kernel.runner.Go(ctx, job, func(jobCtx context.Context) error {
		res := a.run(jobCtx, req)
		if done != nil {
			done(res)
		}
		return res.Err
	})
}

func (a *agentRunner) run(ctx context.Context, req sdk.AgentRequest) sdk.AgentResult {
	engine := a.kernel.Engine()
	if engine == nil {
		return sdk.AgentResult{Err: fmt.Errorf("kernel engine is not initialized")}
	}
	if a.kernel.opts.LLM == nil {
		return sdk.AgentResult{Err: fmt.Errorf("llm is not configured")}
	}
	maxRounds := req.MaxRounds
	if maxRounds <= 0 {
		maxRounds = a.kernel.opts.MaxToolRounds
	}
	seq := a.seq.Add(1)
	trace := &sdk.Trace{
		TurnID:         sdk.TurnID(fmt.Sprintf("agent_%s_%d", req.Name, seq)),
		ParentTurnID:   req.ParentTurn,
		JobName:        req.Name,
		ConversationID: req.Conversation.ID,
		ActorID:        req.Actor.ID,
		StartedAt:      time.Now(),
	}
	turn := &sdk.Turn{
		ID: trace.TurnID,
		Event: sdk.Event{
			Kind:         "agent.task",
			Conversation: req.Conversation,
			Actor:        req.Actor,
		},
		Trace: trace,
	}
	defer func() { trace.LatencyMS = time.Since(trace.StartedAt).Milliseconds() }()

	messages := append([]sdk.Message(nil), req.Messages...)
	reply, err := engine.GenerateWithContext(ctx, turn, messages, req.Tools, maxRounds, req.NextContext)
	if err != nil {
		a.kernel.metrics.AgentErrors.Add(1)
		trace.Errors = append(trace.Errors, sdk.TraceError{Stage: "agent", Code: "agent_error", Message: err.Error()})
		a.kernel.addTrace(*trace)
		a.kernel.moduleLogger("agent").Warn("agent task failed", "job", req.Name, "turn_id", trace.TurnID, "parent_turn_id", req.ParentTurn, "conversation_id", req.Conversation.ID, "duration_ms", trace.LatencyMS, "error", err)
		return sdk.AgentResult{Trace: *trace, Err: err}
	}
	a.kernel.addTrace(*trace)
	a.kernel.moduleLogger("agent").Info("agent task completed", "job", req.Name, "turn_id", trace.TurnID, "parent_turn_id", req.ParentTurn, "conversation_id", req.Conversation.ID, "duration_ms", trace.LatencyMS)
	return sdk.AgentResult{Text: reply, Trace: *trace}
}
