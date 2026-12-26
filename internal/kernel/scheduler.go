package kernel

import (
	"context"
	"errors"
	"log/slog"
	"sync"
	"sync/atomic"
	"time"

	"icarosu/internal/sdk"
)

var (
	ErrSchedulerClosed = errors.New("scheduler is closed")
	ErrBackpressure    = errors.New("scheduler queue is full")
)

// SchedulerOptions 是调度器的可选观测参数。
type SchedulerOptions struct {
	Logger  *slog.Logger
	Metrics *Metrics
	IdleTTL time.Duration
}

// Scheduler 为每个会话保序、跨会话并行，并用全局 worker 信号量限制并发。
type Scheduler struct {
	ctx         context.Context
	cancel      context.CancelFunc
	handler     func(context.Context, sdk.Event) error
	workers     int
	buffer      int
	sem         chan struct{}
	idleTTL     time.Duration
	janitorC    context.CancelFunc
	janitorDone chan struct{}
	logger      *slog.Logger
	metrics     *Metrics

	submitted atomic.Int64
	processed atomic.Int64
	dropped   atomic.Int64

	mu     sync.Mutex
	queues map[sdk.ConversationID]*conversationQueue
	closed bool
	wg     sync.WaitGroup
}

type conversationQueue struct {
	mu         sync.Mutex
	cond       *sync.Cond
	jobs       chan sdk.Event
	done       chan struct{}
	closed     bool
	active     int
	processing bool
	lastUsed   time.Time
}

func newConversationQueue(buffer int) *conversationQueue {
	q := &conversationQueue{
		jobs:     make(chan sdk.Event, buffer),
		done:     make(chan struct{}),
		lastUsed: time.Now(),
	}
	q.cond = sync.NewCond(&q.mu)
	return q
}

func NewScheduler(ctx context.Context, workers, buffer int, handler func(context.Context, sdk.Event) error) *Scheduler {
	return NewSchedulerWithIdle(ctx, workers, buffer, 10*time.Minute, handler)
}

// NewSchedulerWithIdle 允许自定义空闲会话队列回收时间（测试/运维用）。
func NewSchedulerWithIdle(ctx context.Context, workers, buffer int, idleTTL time.Duration, handler func(context.Context, sdk.Event) error) *Scheduler {
	return NewSchedulerWithOptions(ctx, workers, buffer, handler, SchedulerOptions{IdleTTL: idleTTL})
}

// NewSchedulerWithOptions 创建带日志与指标上报的调度器。
func NewSchedulerWithOptions(ctx context.Context, workers, buffer int, handler func(context.Context, sdk.Event) error, opts SchedulerOptions) *Scheduler {
	if workers <= 0 {
		workers = 4
	}
	if buffer <= 0 {
		buffer = 32
	}
	idleTTL := opts.IdleTTL
	if idleTTL <= 0 {
		idleTTL = 10 * time.Minute
	}
	logger := opts.Logger
	if logger == nil {
		logger = slog.Default()
	}
	sctx, cancel := context.WithCancel(ctx)
	s := &Scheduler{
		ctx:         sctx,
		cancel:      cancel,
		handler:     handler,
		workers:     workers,
		buffer:      buffer,
		idleTTL:     idleTTL,
		janitorDone: make(chan struct{}),
		sem:         make(chan struct{}, workers),
		queues:      make(map[sdk.ConversationID]*conversationQueue),
		logger:      logger,
		metrics:     opts.Metrics,
	}
	jctx, jcancel := context.WithCancel(context.Background())
	s.janitorC = jcancel
	go s.janitor(jctx)
	return s
}

func (s *Scheduler) janitor(ctx context.Context) {
	defer close(s.janitorDone)
	interval := s.idleTTL / 2
	if interval < 10*time.Millisecond {
		interval = 10 * time.Millisecond
	}
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case now := <-ticker.C:
			s.mu.Lock()
			for id, q := range s.queues {
				q.mu.Lock()
				if !q.closed && !q.processing && q.active == 0 && len(q.jobs) == 0 && now.Sub(q.lastUsed) > s.idleTTL {
					q.closed = true
					close(q.done)
					delete(s.queues, id)
					s.logger.Debug("scheduler reclaimed idle queue", "conversation", id)
				}
				q.mu.Unlock()
			}
			s.mu.Unlock()
		}
	}
}

func (s *Scheduler) QueueCount() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.queues)
}

// SchedulerStats 是调度器累计统计快照。
type SchedulerStats struct {
	Submitted int64
	Processed int64
	Dropped   int64
}

// Stats 返回调度器累计统计。
func (s *Scheduler) Stats() SchedulerStats {
	return SchedulerStats{
		Submitted: s.submitted.Load(),
		Processed: s.processed.Load(),
		Dropped:   s.dropped.Load(),
	}
}

// QueuedEvents 返回当前各会话队列中等待处理的事件总数。
func (s *Scheduler) QueuedEvents() int {
	s.mu.Lock()
	queues := make([]*conversationQueue, 0, len(s.queues))
	for _, q := range s.queues {
		queues = append(queues, q)
	}
	s.mu.Unlock()
	total := 0
	for _, q := range queues {
		total += len(q.jobs)
	}
	return total
}

func (s *Scheduler) Submit(ctx context.Context, ev sdk.Event) error {
	s.submitted.Add(1)
	if s.metrics != nil {
		s.metrics.SchedulerSubmitted.Add(1)
	}
	for attempt := 0; attempt < 2; attempt++ {
		q, err := s.queueFor(ev.Conversation.ID)
		if err != nil {
			s.dropped.Add(1)
			if s.metrics != nil {
				s.metrics.SchedulerDropped.Add(1)
			}
			return err
		}
		err = q.submit(ctx, ev)
		if !errors.Is(err, ErrSchedulerClosed) {
			if err != nil {
				s.dropped.Add(1)
				if s.metrics != nil {
					s.metrics.SchedulerDropped.Add(1)
				}
				s.logger.Warn("event submit failed", "event", ev.ID, "conversation", ev.Conversation.ID, "error", err)
			} else {
				s.logger.Debug("event submitted", "event", ev.ID, "conversation", ev.Conversation.ID, "kind", ev.Kind)
			}
			return err
		}
		s.mu.Lock()
		closed := s.closed
		s.mu.Unlock()
		if closed {
			s.dropped.Add(1)
			if s.metrics != nil {
				s.metrics.SchedulerDropped.Add(1)
			}
			return ErrSchedulerClosed
		}
		// 队列被 janitor 回收；换新队列重试。
	}
	return ErrSchedulerClosed
}

func (s *Scheduler) queueFor(id sdk.ConversationID) (*conversationQueue, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return nil, ErrSchedulerClosed
	}
	if q, ok := s.queues[id]; ok {
		return q, nil
	}
	q := newConversationQueue(s.buffer)
	s.queues[id] = q
	s.wg.Add(1)
	go s.run(q)
	return q, nil
}

func (s *Scheduler) run(q *conversationQueue) {
	defer s.wg.Done()
	for {
		select {
		case ev := <-q.jobs:
			s.process(q, ev)
		case <-q.done:
			// 关闭后不再接收新提交；等所有正在提交的 goroutine 退出，
			// 再排空已经进入队列的事件，避免丢事件。
			q.mu.Lock()
			for q.active > 0 {
				q.cond.Wait()
			}
			remaining := len(q.jobs)
			q.mu.Unlock()
			for i := 0; i < remaining; i++ {
				s.process(q, <-q.jobs)
			}
			return
		case <-s.ctx.Done():
			return
		}
	}
}

func (s *Scheduler) process(q *conversationQueue, ev sdk.Event) {
	select {
	case s.sem <- struct{}{}:
	case <-s.ctx.Done():
		return
	}
	defer func() { <-s.sem }()

	q.mu.Lock()
	q.processing = true
	q.lastUsed = time.Now()
	q.mu.Unlock()
	defer func() {
		q.mu.Lock()
		q.processing = false
		q.lastUsed = time.Now()
		q.mu.Unlock()
	}()

	if s.handler == nil {
		return
	}
	started := time.Now()
	defer func() {
		if r := recover(); r != nil {
			s.logger.Error("scheduler handler panic", "event", ev.ID, "conversation", ev.Conversation.ID, "panic", r)
		}
		s.processed.Add(1)
		if s.metrics != nil {
			s.metrics.SchedulerProcessed.Add(1)
		}
		s.logger.Debug("event processed", "event", ev.ID, "conversation", ev.Conversation.ID, "duration_ms", time.Since(started).Milliseconds())
	}()
	if err := s.handler(s.ctx, ev); err != nil {
		s.logger.Debug("event handler returned error", "event", ev.ID, "conversation", ev.Conversation.ID, "error", err)
	}
}

func (q *conversationQueue) submit(ctx context.Context, ev sdk.Event) error {
	q.mu.Lock()
	if q.closed {
		q.mu.Unlock()
		return ErrSchedulerClosed
	}
	q.active++
	q.lastUsed = time.Now()
	q.mu.Unlock()

	defer func() {
		q.mu.Lock()
		q.active--
		if q.active == 0 {
			q.cond.Broadcast()
		}
		q.mu.Unlock()
	}()

	select {
	case q.jobs <- ev:
		return nil
	case <-q.done:
		return ErrSchedulerClosed
	case <-ctx.Done():
		return ctx.Err()
	default:
		// 非阻塞背压：让 adapter 丢弃/记录过载事件，而不是为每条消息
		// 生成一个永久阻塞的 goroutine。
		return ErrBackpressure
	}
}

func (q *conversationQueue) close() {
	q.mu.Lock()
	if !q.closed {
		q.closed = true
		close(q.done)
	}
	for q.active > 0 {
		q.cond.Wait()
	}
	q.mu.Unlock()
}

// Close 停止接收新事件，排空已有队列后取消 worker。
func (s *Scheduler) Close(ctx context.Context) error {
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return nil
	}
	s.closed = true
	if s.janitorC != nil {
		s.janitorC()
		<-s.janitorDone
	}
	queues := make([]*conversationQueue, 0, len(s.queues))
	for _, q := range s.queues {
		queues = append(queues, q)
	}
	s.mu.Unlock()
	s.logger.Debug("scheduler closing", "queues", len(queues))

	for _, q := range queues {
		q.close()
	}

	done := make(chan struct{})
	go func() {
		s.wg.Wait()
		close(done)
	}()
	select {
	case <-done:
	case <-ctx.Done():
		s.cancel()
		s.logger.Warn("scheduler close timed out", "error", ctx.Err())
		return ctx.Err()
	}
	s.cancel()
	return nil
}
