package logger

import (
	"context"
	"io"
	"log/slog"
	"os"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Entry 是一条结构化日志记录。
type Entry struct {
	Time    time.Time      `json:"time"`
	Level   string         `json:"level"`
	Module  string         `json:"module,omitempty"`
	Message string         `json:"message"`
	Line    string         `json:"line"`
	Fields  map[string]any `json:"fields,omitempty"`
}

// Buffer 是一个内存日志环形缓冲，可作为 io.Writer 使用。
type Buffer struct {
	mu      sync.Mutex
	entries []Entry
	max     int
	subs    map[chan string]struct{}
}

// NewBuffer 创建一个最多保存 max 行的日志缓冲。
func NewBuffer(max int) *Buffer {
	if max <= 0 {
		max = 500
	}
	return &Buffer{max: max, subs: make(map[chan string]struct{})}
}

// Write 实现 io.Writer，把日志文本写入环形缓冲，并推送给订阅者。
func (b *Buffer) Write(p []byte) (int, error) {
	now := time.Now()
	for _, line := range strings.Split(string(p), "\n") {
		line = strings.TrimRight(line, "\r")
		if line == "" {
			continue
		}
		b.AppendEntry(Entry{Time: now, Level: "info", Message: line, Line: line})
	}
	return len(p), nil
}

// AppendEntry 写入一条结构化日志记录并推送给订阅者。
func (b *Buffer) AppendEntry(e Entry) {
	if e.Time.IsZero() {
		e.Time = time.Now()
	}
	if e.Level == "" {
		e.Level = "info"
	}
	if e.Line == "" {
		e.Line = e.Message
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	b.entries = append(b.entries, e)
	if len(b.entries) > b.max {
		b.entries = b.entries[len(b.entries)-b.max:]
	}
	for ch := range b.subs {
		select {
		case ch <- e.Line:
		default:
		}
	}
}

// Subscribe 订阅新的日志行。返回的取消函数会关闭订阅通道。
func (b *Buffer) Subscribe() (<-chan string, func()) {
	ch := make(chan string, 64)
	b.mu.Lock()
	b.subs[ch] = struct{}{}
	b.mu.Unlock()

	cancel := func() {
		b.mu.Lock()
		if _, ok := b.subs[ch]; ok {
			delete(b.subs, ch)
			close(ch)
		}
		b.mu.Unlock()
	}
	return ch, cancel
}

// Recent 返回最近最多 limit 行日志。
func (b *Buffer) Recent(limit int) []string {
	b.mu.Lock()
	defer b.mu.Unlock()

	if limit <= 0 || limit > len(b.entries) {
		limit = len(b.entries)
	}
	out := make([]string, limit)
	start := len(b.entries) - limit
	for i := 0; i < limit; i++ {
		out[i] = b.entries[start+i].Line
	}
	return out
}

// RecentEntries 返回最近的结构化日志，支持按最低级别、模块与关键字过滤。
// 结果按时间顺序（旧到新）返回。
func (b *Buffer) RecentEntries(limit int, level, module, search string) []Entry {
	b.mu.Lock()
	entries := append([]Entry(nil), b.entries...)
	b.mu.Unlock()

	minLevel := 0
	if strings.TrimSpace(level) != "" {
		minLevel = levelRank(level)
	}
	search = strings.ToLower(strings.TrimSpace(search))
	module = strings.TrimSpace(module)
	filtered := make([]Entry, 0, len(entries))
	for _, e := range entries {
		if levelRank(e.Level) < minLevel {
			continue
		}
		if module != "" && e.Module != module {
			continue
		}
		if search != "" && !entryMatches(e, search) {
			continue
		}
		filtered = append(filtered, e)
	}
	if limit > 0 && len(filtered) > limit {
		filtered = filtered[len(filtered)-limit:]
	}
	return filtered
}

// Count 返回缓冲中的日志条数。
func (b *Buffer) Count() int {
	b.mu.Lock()
	defer b.mu.Unlock()
	return len(b.entries)
}

func entryMatches(e Entry, search string) bool {
	if strings.Contains(strings.ToLower(e.Line), search) ||
		strings.Contains(strings.ToLower(e.Message), search) ||
		strings.Contains(strings.ToLower(e.Module), search) {
		return true
	}
	for k, v := range e.Fields {
		if strings.Contains(strings.ToLower(k), search) {
			return true
		}
		if strings.Contains(strings.ToLower(toString(v)), search) {
			return true
		}
	}
	return false
}

func toString(v any) string {
	switch t := v.(type) {
	case string:
		return t
	case []byte:
		return string(t)
	default:
		return strings.TrimSpace(strings.ReplaceAll(strings.ReplaceAll(fmtAny(v), "\n", " "), "\t", " "))
	}
}

func fmtAny(v any) string {
	if v == nil {
		return ""
	}
	if s, ok := v.(interface{ String() string }); ok {
		return s.String()
	}
	return strings.TrimSpace(strings.ReplaceAll(strings.ReplaceAll(sprint(v), "\n", " "), "\t", " "))
}

// NewWithBuffer 创建同时输出到 stdout 和内存缓冲的 logger。
func NewWithBuffer(level string, size int) (*slog.Logger, *Buffer) {
	buf := NewBuffer(size)
	multi := io.MultiWriter(os.Stdout, buf)
	return NewWithWriter(level, multi), buf
}

// NewRuntime 创建同时把文本日志写到 out、并把结构化记录写入内存缓冲的 logger。
func NewRuntime(level string, out io.Writer, size int) (*slog.Logger, *Buffer) {
	if out == nil {
		out = io.Discard
	}
	lvl := parseLevel(level)
	buf := NewBuffer(size)
	text := slog.NewTextHandler(out, &slog.HandlerOptions{Level: lvl})
	return slog.New(&runtimeHandler{text: text, buf: buf, min: lvl}), buf
}

// WithModule 返回带 module 字段的 logger。
func WithModule(log *slog.Logger, module string) *slog.Logger {
	if log == nil {
		log = slog.Default()
	}
	return log.With("module", module)
}

// NewWithWriter 创建输出到指定 writer 的 logger。
func NewWithWriter(level string, w io.Writer) *slog.Logger {
	if w == nil {
		w = io.Discard
	}
	return slog.New(slog.NewTextHandler(w, &slog.HandlerOptions{
		Level: parseLevel(level),
	}))
}

func parseLevel(level string) slog.Level {
	switch strings.ToLower(strings.TrimSpace(level)) {
	case "debug":
		return slog.LevelDebug
	case "warn", "warning":
		return slog.LevelWarn
	case "error":
		return slog.LevelError
	default:
		return slog.LevelInfo
	}
}

func levelRank(level string) int {
	switch strings.ToLower(strings.TrimSpace(level)) {
	case "debug":
		return 0
	case "warn", "warning":
		return 2
	case "error":
		return 3
	case "", "info":
		return 1
	default:
		return 1
	}
}

type runtimeHandler struct {
	text   slog.Handler
	buf    *Buffer
	min    slog.Level
	pre    []slog.Attr // 已按添加时的分组展开的属性
	groups []string
}

func (h *runtimeHandler) Enabled(_ context.Context, level slog.Level) bool {
	return level >= h.min
}

func (h *runtimeHandler) Handle(ctx context.Context, r slog.Record) error {
	if err := h.text.Handle(ctx, r); err != nil {
		return err
	}
	fields := make(map[string]any)
	for _, a := range h.pre {
		addAttr(fields, nil, a)
	}
	r.Attrs(func(a slog.Attr) bool {
		addAttr(fields, h.groups, a)
		return true
	})
	module, _ := fields["module"].(string)
	entry := Entry{
		Time:    r.Time,
		Level:   strings.ToLower(r.Level.String()),
		Module:  module,
		Message: r.Message,
		Line:    formatLine(r, fields),
		Fields:  fields,
	}
	h.buf.AppendEntry(entry)
	return nil
}

func (h *runtimeHandler) WithAttrs(attrs []slog.Attr) slog.Handler {
	if len(attrs) == 0 {
		return h
	}
	cp := *h
	cp.text = h.text.WithAttrs(attrs)
	cp.pre = append([]slog.Attr(nil), h.pre...)
	for _, a := range attrs {
		cp.pre = append(cp.pre, qualifyAttr(h.groups, a)...)
	}
	return &cp
}

// qualifyAttr 按 slog 语义把属性键加上分组前缀；空键分组属性直接展开子项。
func qualifyAttr(groups []string, a slog.Attr) []slog.Attr {
	a.Value = a.Value.Resolve()
	if a.Value.Kind() == slog.KindGroup {
		sub := groups
		if a.Key != "" {
			sub = append(append([]string(nil), groups...), a.Key)
		}
		var out []slog.Attr
		for _, child := range a.Value.Group() {
			out = append(out, qualifyAttr(sub, child)...)
		}
		return out
	}
	if a.Key == "" {
		return nil
	}
	if len(groups) > 0 {
		a.Key = strings.Join(append(append([]string(nil), groups...), a.Key), ".")
	}
	return []slog.Attr{a}
}

func (h *runtimeHandler) WithGroup(name string) slog.Handler {
	if name == "" {
		return h
	}
	cp := *h
	cp.text = h.text.WithGroup(name)
	cp.groups = append(append([]string(nil), h.groups...), name)
	return &cp
}

func formatLine(r slog.Record, fields map[string]any) string {
	var b strings.Builder
	if !r.Time.IsZero() {
		b.WriteString("time=")
		b.WriteString(r.Time.Format(time.RFC3339))
		b.WriteByte(' ')
	}
	b.WriteString("level=")
	b.WriteString(strings.ToLower(r.Level.String()))
	b.WriteString(" msg=")
	b.WriteString(quoteValue(r.Message))
	keys := make([]string, 0, len(fields))
	for k := range fields {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		b.WriteByte(' ')
		b.WriteString(k)
		b.WriteByte('=')
		b.WriteString(quoteValue(toString(fields[k])))
	}
	return b.String()
}

func quoteValue(s string) string {
	if s == "" {
		return `""`
	}
	if strings.ContainsAny(s, " \t\n\"") {
		return strconv.Quote(s)
	}
	return s
}

func addAttr(fields map[string]any, groups []string, a slog.Attr) {
	a.Value = a.Value.Resolve()
	if a.Value.Kind() == slog.KindGroup {
		subGroups := groups
		if a.Key != "" {
			subGroups = append(append([]string(nil), groups...), a.Key)
		}
		for _, child := range a.Value.Group() {
			addAttr(fields, subGroups, child)
		}
		return
	}
	if a.Key == "" {
		return
	}
	key := a.Key
	if len(groups) > 0 {
		key = strings.Join(append(append([]string(nil), groups...), a.Key), ".")
	}
	fields[key] = a.Value.Any()
}
