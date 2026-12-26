// Package local 提供本地直接循环适配器：从输入流读取一行文本，提交为事件，
// 再把回合产生的回复写回输出流，不依赖任何外部平台。
package local

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"log/slog"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"icarosu/internal/observe"
	"icarosu/internal/sdk"
)

const (
	AdapterID  = "local"
	ConvID     = sdk.ConversationID("local:main")
	SelfID     = sdk.ActorID("local:self")
	UserID     = sdk.ActorID("local:user")
	manualText = "# 本地直接循环\n\n从 stdin 读取一行作为一条消息直接提交给内核，回合回复写回 stdout；无需 OneBot。\n"
)

// Plugin 同时实现 sdk.Plugin、sdk.AdapterProvider 与 sdk.Adapter。
type Plugin struct {
	in      io.Reader
	out     io.Writer
	logger  *slog.Logger
	tracker *observe.Tracker

	mu       sync.Mutex
	emit     sdk.EmitFunc
	outMu    sync.Mutex
	closed   bool
	done     chan struct{}
	doneOnce sync.Once
	seq      atomic.Uint64
	convGen  atomic.Uint64
}

// New 使用标准输入输出创建本地适配器。
func New(logger *slog.Logger) *Plugin { return NewWithIO(os.Stdin, os.Stdout, logger) }

// NewWithIO 允许注入输入输出流（测试/嵌入用）。
func NewWithIO(in io.Reader, out io.Writer, logger *slog.Logger) *Plugin {
	if logger == nil {
		logger = slog.Default()
	}
	logger = logger.With("module", "adapter", "adapter", "local", "plugin_id", "adapter.local")
	if in == nil {
		in = strings.NewReader("")
	}
	if out == nil {
		out = io.Discard
	}
	tracker := observe.New("adapter.local", "adapter")
	tracker.SetDetail("conversation", string(ConvID))
	return &Plugin{in: in, out: out, logger: logger, tracker: tracker, done: make(chan struct{})}
}

func (p *Plugin) ID() string { return "adapter.local" }

func (p *Plugin) Adapter() sdk.Adapter { return &Adapter{p: p} }

// Adapter 把本地插件暴露为 adapter id 为 "local" 的 sdk.Adapter。
type Adapter struct{ p *Plugin }

func (a *Adapter) ID() string                                         { return AdapterID }
func (a *Adapter) Start(ctx context.Context, emit sdk.EmitFunc) error { return a.p.Start(ctx, emit) }
func (a *Adapter) Send(ctx context.Context, action sdk.Action) error  { return a.p.Send(ctx, action) }
func (a *Adapter) Close() error                                       { return a.p.Close() }
func (a *Adapter) Capabilities() []string                             { return a.p.Capabilities() }

func (p *Plugin) Manual() string { return manualText }

// Done 在输入流结束（EOF）后关闭。
func (p *Plugin) Done() <-chan struct{} { return p.done }

// Start 实现 sdk.Adapter：启动读取循环。
func (p *Plugin) Start(ctx context.Context, emit sdk.EmitFunc) error {
	p.mu.Lock()
	p.emit = emit
	p.mu.Unlock()
	p.tracker.MarkStart()
	p.logger.Info("local adapter started")
	go p.readLoop(ctx)
	return nil
}

func (p *Plugin) readLoop(ctx context.Context) {
	defer p.finish()
	scanner := bufio.NewScanner(p.in)
	scanner.Buffer(make([]byte, 0, 64*1024), 1<<20)
	for scanner.Scan() {
		if p.isClosed() || ctx.Err() != nil {
			return
		}
		line := strings.TrimSpace(scanner.Text())
		if line == "" {
			continue
		}
		p.mu.Lock()
		emit := p.emit
		p.mu.Unlock()
		if p.handleCommand(line) {
			if p.isClosed() {
				return
			}
			continue
		}
		if emit == nil {
			continue
		}
		p.tracker.Inc("events_received", 1)
		p.tracker.Touch()
		p.logger.Debug("local message received", "conversation_id", string(p.ConversationID()))
		emit(ctx, p.Event(line))
	}
	if err := scanner.Err(); err != nil {
		p.tracker.Inc("errors", 1)
		p.tracker.SetError(err)
		p.logger.Warn("local adapter read failed", "error", err)
	}
}

// handleCommand 处理本地交互命令；返回 true 表示已消费该行。
func (p *Plugin) handleCommand(line string) bool {
	switch strings.TrimSpace(line) {
	case "/exit", "/quit":
		p.tracker.Inc("commands", 1)
		p.logger.Info("local adapter exit command")
		_ = p.Close()
		return true
	case "/help":
		p.tracker.Inc("commands", 1)
		p.writeOutput("本地命令：\n/help 显示帮助\n/clear 清空当前会话上下文\n/exit 退出")
		return true
	case "/clear":
		p.tracker.Inc("commands", 1)
		p.convGen.Add(1)
		p.tracker.SetDetail("conversation", string(p.ConversationID()))
		p.logger.Info("local conversation cleared", "conversation_id", string(p.ConversationID()))
		p.writeOutput("已清空当前会话上下文，开始新会话")
		return true
	default:
		return false
	}
}

// ConversationID 返回当前本地会话 ID；/clear 后切换到新的会话以隔离上下文。
func (p *Plugin) ConversationID() sdk.ConversationID {
	gen := p.convGen.Load()
	if gen == 0 {
		return ConvID
	}
	return sdk.ConversationID(fmt.Sprintf("%s:%d", ConvID, gen))
}

func (p *Plugin) writeOutput(text string) {
	p.outMu.Lock()
	defer p.outMu.Unlock()
	_, _ = fmt.Fprintln(p.out, text)
}

// Event 构造一条本地用户消息事件。
func (p *Plugin) Event(text string) sdk.Event {
	seq := p.seq.Add(1)
	return sdk.Event{
		ID:         sdk.EventID(fmt.Sprintf("local:message:%d", seq)),
		Kind:       "message.created",
		OccurredAt: time.Now(),
		Source:     sdk.SourceRef{AdapterID: AdapterID, Platform: "local"},
		Conversation: sdk.Conversation{
			ID:        p.ConversationID(),
			AdapterID: AdapterID,
			Kind:      "local",
			Title:     "本地",
		},
		Actor: sdk.Actor{ID: UserID, Name: "本地用户", IsAdmin: true},
		Self:  SelfID,
		Parts: []sdk.Part{{Type: sdk.PartText, Text: text}},
	}
}

// Send 实现 sdk.Adapter：把回复文本写到输出流。
func (p *Plugin) Send(ctx context.Context, action sdk.Action) error {
	if action.Silent {
		return nil
	}
	var lines []string
	for _, part := range action.Parts {
		if part.Type == sdk.PartText && part.Text != "" {
			lines = append(lines, part.Text)
		}
	}
	if len(lines) == 0 {
		return nil
	}
	p.outMu.Lock()
	defer p.outMu.Unlock()
	_, err := fmt.Fprintln(p.out, strings.Join(lines, "\n"))
	if err != nil {
		p.tracker.Inc("errors", 1)
		p.tracker.SetError(err)
		p.logger.Warn("local reply write failed", "error", err)
		return err
	}
	p.tracker.Inc("replies_sent", 1)
	p.tracker.Touch()
	return nil
}

func (p *Plugin) Capabilities() []string { return []string{"text"} }

// Close 关闭本地输入循环并唤醒等待 Done 的调用方。
func (p *Plugin) Close() error {
	p.mu.Lock()
	p.closed = true
	p.mu.Unlock()
	p.tracker.MarkStop()
	p.logger.Info("local adapter stopped")
	p.finish()
	return nil
}

// Report 实现 sdk.Reporter。
func (p *Plugin) Report(ctx context.Context) sdk.ModuleReport { return p.tracker.Report() }

func (p *Plugin) finish() {
	p.doneOnce.Do(func() { close(p.done) })
}

func (p *Plugin) isClosed() bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.closed
}

var _ sdk.Plugin = (*Plugin)(nil)
var _ sdk.AdapterProvider = (*Plugin)(nil)
var _ sdk.Adapter = (*Adapter)(nil)
var _ sdk.Reporter = (*Plugin)(nil)
