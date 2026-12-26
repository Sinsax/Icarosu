package kernel

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"sync"
	"time"
	"unicode/utf8"

	"icarosu/internal/sdk"
)

const maxToolResultBytes = 16 << 10

// toolRegistry 是内核的工具注册表，负责校验、超时与结果截断。
type toolStat struct {
	calls  int64
	errors int64
	last   string
}

type toolRegistry struct {
	mu      sync.RWMutex
	tools   map[string]sdk.Tool
	order   []string
	stats   map[string]*toolStat
	logger  *slog.Logger
	metrics *Metrics
}

func newToolRegistry(logger *slog.Logger, metrics *Metrics) *toolRegistry {
	if logger == nil {
		logger = slog.Default()
	}
	return &toolRegistry{tools: make(map[string]sdk.Tool), stats: make(map[string]*toolStat), logger: logger, metrics: metrics}
}

func (r *toolRegistry) Register(t sdk.Tool) error {
	if err := sdk.ValidateToolName(t.Name); err != nil {
		return err
	}
	if t.Execute == nil {
		return fmt.Errorf("tool %q has nil Execute", t.Name)
	}
	if len(t.Schema) > 0 && !json.Valid(t.Schema) {
		return fmt.Errorf("tool %q has invalid JSON schema", t.Name)
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if _, ok := r.tools[t.Name]; ok {
		return fmt.Errorf("duplicate tool %q", t.Name)
	}
	r.tools[t.Name] = t
	r.order = append(r.order, t.Name)
	if r.stats != nil {
		r.stats[t.Name] = &toolStat{}
	}
	return nil
}

func (r *toolRegistry) List() []sdk.ToolSpec {
	r.mu.RLock()
	defer r.mu.RUnlock()
	out := make([]sdk.ToolSpec, 0, len(r.order))
	for _, name := range r.order {
		out = append(out, r.tools[name].Spec())
	}
	return out
}

func definitionsFor(specs []sdk.ToolSpec) []sdk.ToolDefinition {
	out := make([]sdk.ToolDefinition, 0, len(specs))
	for _, spec := range specs {
		out = append(out, sdk.ToolDefinition{
			Name:        spec.Name,
			Description: spec.Summary,
			Parameters:  spec.Schema,
		})
	}
	return out
}

// ListTools 实现 sdk.ToolInvoker。
func (r *toolRegistry) ListTools() []sdk.ToolSpec { return r.List() }

// Invoke 实现 sdk.ToolInvoker。
func (r *toolRegistry) Invoke(ctx context.Context, call sdk.ToolCall) (sdk.ToolResult, error) {
	return r.Execute(ctx, call)
}

func (r *toolRegistry) Get(name string) (sdk.Tool, bool) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	t, ok := r.tools[name]
	return t, ok
}

func (r *toolRegistry) Execute(ctx context.Context, call sdk.ToolCall) (sdk.ToolResult, error) {
	t, ok := r.Get(call.Name)
	if !ok {
		return sdk.ToolResult{}, fmt.Errorf("unknown tool %q", call.Name)
	}
	if t.AdminOnly && !call.Actor.IsAdmin {
		return sdk.ToolResult{}, errPermissionDenied
	}
	timeout := t.Timeout
	if timeout <= 0 {
		timeout = 5 * time.Second
	}
	c, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	if r.metrics != nil {
		r.metrics.ToolCalls.Add(1)
	}
	started := time.Now()
	var res sdk.ToolResult
	var err error
	func() {
		defer func() {
			if r := recover(); r != nil {
				err = &sdk.Error{Code: sdk.ErrPluginPanic, Message: fmt.Sprintf("tool %q panic: %v", call.Name, r)}
			}
		}()
		res, err = t.Execute(c, call)
	}()
	r.mu.Lock()
	if r.stats == nil {
		r.stats = make(map[string]*toolStat)
	}
	st := r.stats[call.Name]
	if st == nil {
		st = &toolStat{}
		r.stats[call.Name] = st
	}
	st.calls++
	if err != nil {
		st.errors++
		st.last = err.Error()
	}
	r.mu.Unlock()
	if err != nil {
		if r.metrics != nil {
			r.metrics.ToolErrors.Add(1)
		}
		r.logger.Warn("tool call failed", "tool", call.Name, "turn_id", call.TurnID, "conversation_id", call.Conversation.ID, "duration_ms", time.Since(started).Milliseconds(), "error", err)
		return sdk.ToolResult{}, err
	}
	r.logger.Debug("tool call", "tool", call.Name, "turn_id", call.TurnID, "conversation_id", call.Conversation.ID, "duration_ms", time.Since(started).Milliseconds())
	if len(res.Text) > maxToolResultBytes {
		cut := maxToolResultBytes
		for cut > 0 && !utf8.ValidString(res.Text[:cut]) {
			cut--
		}
		res.Text = res.Text[:cut] + "\n[truncated]"
	}
	if len(res.Parts) > 8 {
		res.Parts = res.Parts[:8]
	}
	return res, nil
}

var errPermissionDenied = &sdk.Error{Code: sdk.ErrPermission, Message: "permission denied"}

func (r *toolRegistry) StatsSnapshot() map[string]toolStat {
	r.mu.RLock()
	defer r.mu.RUnlock()
	out := make(map[string]toolStat, len(r.stats))
	for name, st := range r.stats {
		out[name] = *st
	}
	return out
}

func (r *toolRegistry) Names() []string {
	r.mu.RLock()
	defer r.mu.RUnlock()
	out := append([]string(nil), r.order...)
	return out
}
