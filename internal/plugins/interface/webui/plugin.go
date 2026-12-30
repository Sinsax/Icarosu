package webui

import (
	"bytes"
	"context"
	"crypto/subtle"
	_ "embed"
	"encoding/json"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"

	"icarosu/internal/observe"
	"icarosu/internal/sdk"
)

//go:embed index.html
var indexHTML string

//go:embed MANUAL.md
var manual string

// Config 是 interface.webui 的配置。是否启用由 runtime.Options.WebUI 决定。
type Config struct {
	Addr  string `json:"addr"`
	Token string `json:"token"`
}

// Plugin 提供内置 Web 管理界面与 JSON API。
type Plugin struct {
	view    sdk.AdminView
	cfg     Config
	logger  *slog.Logger
	tracker *observe.Tracker

	mu      sync.Mutex
	server  *http.Server
	started bool
	addr    string
}

// DefaultConfig 返回 interface.webui 的默认配置。
func DefaultConfig() Config {
	return Config{Addr: "127.0.0.1:8080", Token: ""}
}

func New(view sdk.AdminView, logger *slog.Logger) sdk.Plugin {
	return NewWithConfig(view, DefaultConfig(), logger)
}

// NewWithConfig 允许测试/嵌入方显式指定 token/addr。
func NewWithConfig(view sdk.AdminView, cfg Config, logger *slog.Logger) sdk.Plugin {
	if logger == nil {
		logger = slog.Default()
	}
	if cfg.Addr == "" {
		cfg.Addr = DefaultConfig().Addr
	}
	logger = logger.With("module", "plugin", "plugin_id", "interface.webui")
	tracker := observe.New("interface.webui", "plugin")
	tracker.SetDetails(map[string]any{
		"addr":      cfg.Addr,
		"token_set": cfg.Token != "",
	})
	return &Plugin{view: view, cfg: cfg, logger: logger, tracker: tracker}
}

func (p *Plugin) ID() string { return "interface.webui" }

// Addr 返回实际监听地址（Start 之前为配置的地址）。
func (p *Plugin) Addr() string {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.addr != "" {
		return p.addr
	}
	return p.cfg.Addr
}

func (p *Plugin) Start(ctx context.Context) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.started {
		return nil
	}
	if p.cfg.Token == "" && !isLoopbackAddr(p.cfg.Addr) {
		return fmt.Errorf("webui token is required when listening on non-loopback address %q", p.cfg.Addr)
	}
	ln, err := net.Listen("tcp", p.cfg.Addr)
	if err != nil {
		p.tracker.SetError(err)
		p.logger.Error("webui listen failed", "addr", p.cfg.Addr, "error", err)
		return fmt.Errorf("listen webui %q: %w", p.cfg.Addr, err)
	}
	p.addr = ln.Addr().String()
	p.server = &http.Server{
		Addr:              p.addr,
		Handler:           p.Handler(),
		ReadHeaderTimeout: 5 * time.Second,
	}
	p.started = true
	server := p.server
	p.tracker.MarkStart()
	p.tracker.SetDetail("addr", p.addr)
	p.logger.Info("webui listening", "addr", p.addr, "token_set", p.cfg.Token != "")
	go func() {
		if err := server.Serve(ln); err != nil && err != http.ErrServerClosed {
			p.tracker.Inc("errors_total", 1)
			p.tracker.SetError(err)
			p.logger.Error("webui server error", "addr", p.addr, "error", err)
		}
	}()
	return nil
}

func (p *Plugin) Stop(ctx context.Context) error {
	p.mu.Lock()
	server := p.server
	p.server = nil
	p.started = false
	addr := p.addr
	p.mu.Unlock()
	if server == nil {
		return nil
	}
	p.tracker.MarkStop()
	p.logger.Info("webui stopping", "addr", addr)
	if err := server.Shutdown(ctx); err != nil {
		return server.Close()
	}
	return nil
}

func (p *Plugin) Health(ctx context.Context) sdk.Health {
	p.mu.Lock()
	started := p.started
	p.mu.Unlock()
	if !started {
		return sdk.Degraded("not started")
	}
	return sdk.Healthy()
}

// Handler 返回 HTTP 路由，便于测试或嵌入。
func (p *Plugin) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("/", p.handleIndex)
	mux.HandleFunc("/healthz", p.handleHealth)
	mux.HandleFunc("/api/status", p.handleStatus)
	mux.HandleFunc("/api/plugins", p.handlePlugins)
	mux.HandleFunc("/api/modules", p.handleModules)
	mux.HandleFunc("/api/logs", p.handleLogs)
	mux.HandleFunc("/api/adapters", p.handleAdapters)
	mux.HandleFunc("/api/adapters/", p.handleAdapterAction)
	mux.HandleFunc("/api/tools/schema", p.handleToolSchema)
	mux.HandleFunc("/api/traces", p.handleTraces)
	mux.HandleFunc("/api/emotion", p.handleEmotion)
	mux.HandleFunc("/api/memory/working", p.handleWorkingSet)
	mux.HandleFunc("/api/learning", p.handleLearning)
	mux.HandleFunc("/api/cognition/audits", p.handleCognitiveAudits)
	mux.HandleFunc("/api/cognition/diagnostics", p.handleDiagnostics)
	mux.HandleFunc("/metrics", p.handleMetrics)
	return p.requestLogger(p.securityHeaders(p.auth(mux)))
}

type statusRecorder struct {
	http.ResponseWriter
	status int
}

func (r *statusRecorder) WriteHeader(code int) {
	r.status = code
	r.ResponseWriter.WriteHeader(code)
}

func (p *Plugin) requestLogger(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		started := time.Now()
		rec := &statusRecorder{ResponseWriter: w, status: http.StatusOK}
		next.ServeHTTP(rec, r)
		duration := time.Since(started).Milliseconds()
		p.tracker.Inc("requests_total", 1)
		p.tracker.Touch()
		if isWriteMethod(r.Method) {
			p.tracker.Inc("writes_total", 1)
		}
		if strings.HasPrefix(r.URL.Path, "/api/adapters") && isWriteMethod(r.Method) {
			p.tracker.Inc("adapter_controls_total", 1)
		}
		if rec.status >= 400 {
			p.tracker.Inc("errors_total", 1)
		}
		if rec.status >= 500 {
			p.logger.Warn("http request failed", "method", r.Method, "path", r.URL.Path, "status", rec.status, "duration_ms", duration)
			return
		}
		p.logger.Debug("http request", "method", r.Method, "path", r.URL.Path, "status", rec.status, "duration_ms", duration)
	})
}

func (p *Plugin) auth(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/" || r.URL.Path == "/healthz" {
			next.ServeHTTP(w, r)
			return
		}
		if p.cfg.Token == "" {
			if isWriteMethod(r.Method) {
				http.Error(w, "webui token is required for writes", http.StatusForbidden)
				return
			}
			next.ServeHTTP(w, r)
			return
		}
		auth := r.Header.Get("Authorization")
		got := strings.TrimSpace(strings.TrimPrefix(auth, "Bearer "))
		if !strings.HasPrefix(auth, "Bearer ") || len(got) != len(p.cfg.Token) || subtle.ConstantTimeCompare([]byte(got), []byte(p.cfg.Token)) != 1 {
			w.Header().Set("WWW-Authenticate", `Bearer realm="webui"`)
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		if isWriteMethod(r.Method) && !sameOrigin(r) {
			http.Error(w, "cross-origin write rejected", http.StatusForbidden)
			return
		}
		next.ServeHTTP(w, r)
	})
}

func isWriteMethod(method string) bool {
	switch method {
	case http.MethodPost, http.MethodPut, http.MethodPatch, http.MethodDelete:
		return true
	default:
		return false
	}
}

func sameOrigin(r *http.Request) bool {
	origin := strings.TrimSpace(r.Header.Get("Origin"))
	if origin == "" {
		return true
	}
	if strings.EqualFold(origin, "null") {
		return false
	}
	u, err := url.Parse(origin)
	if err != nil || u.Scheme == "" || u.Host == "" || u.User != nil ||
		u.Opaque != "" || u.Path != "" || u.RawQuery != "" || u.Fragment != "" {
		return false
	}
	scheme := "http"
	if r.TLS != nil {
		scheme = "https"
	}
	if !strings.EqualFold(u.Scheme, scheme) {
		return false
	}
	originHost, okOrigin := canonicalHostPort(u.Host, scheme)
	requestHost, okRequest := canonicalHostPort(r.Host, scheme)
	return okOrigin && okRequest && originHost == requestHost
}

func canonicalHostPort(hostport, scheme string) (string, bool) {
	host, port := hostport, ""
	if parsedHost, parsedPort, err := net.SplitHostPort(hostport); err == nil {
		host, port = parsedHost, parsedPort
	} else if strings.Contains(hostport, ":") && !strings.HasPrefix(hostport, "[") {
		return "", false
	}
	host = strings.TrimSuffix(strings.ToLower(strings.Trim(host, "[]")), ".")
	if host == "" {
		return "", false
	}
	if (scheme == "http" && port == "80") || (scheme == "https" && port == "443") {
		port = ""
	}
	return host + "|" + port, true
}

func isLoopbackAddr(addr string) bool {
	host, _, err := net.SplitHostPort(addr)
	if err != nil {
		return false
	}
	if strings.EqualFold(host, "localhost") {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

func (p *Plugin) handleIndex(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path != "/" {
		http.NotFound(w, r)
		return
	}
	if !requireReadMethod(w, r) {
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Content-Security-Policy", "default-src 'self'; connect-src 'self'; img-src 'self' data:; style-src 'unsafe-inline'; script-src 'unsafe-inline'; base-uri 'none'; form-action 'none'; frame-ancestors 'none'")
	w.Header().Set("Cache-Control", "no-store")
	_, _ = w.Write([]byte(indexHTML))
}

func (p *Plugin) securityHeaders(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("Referrer-Policy", "no-referrer")
		w.Header().Set("X-Frame-Options", "DENY")
		if strings.HasPrefix(r.URL.Path, "/api/") {
			w.Header().Set("Cache-Control", "no-store")
		}
		next.ServeHTTP(w, r)
	})
}

func (p *Plugin) handleHealth(w http.ResponseWriter, r *http.Request) {
	if !requireReadMethod(w, r) {
		return
	}
	p.writeJSON(w, p.view.Health(r.Context()))
}

func (p *Plugin) moduleReports(ctx context.Context) []sdk.ModuleReport {
	if mv, ok := p.view.(sdk.ModuleView); ok {
		reports := mv.ModuleReports(ctx)
		if reports != nil {
			return reports
		}
	}
	return []sdk.ModuleReport{}
}

func (p *Plugin) adapterStatuses() []sdk.AdapterStatus {
	if ac, ok := p.view.(sdk.AdapterController); ok {
		statuses := ac.AdapterStatuses()
		if statuses != nil {
			return statuses
		}
	}
	return []sdk.AdapterStatus{}
}

func (p *Plugin) recentLogs(filter sdk.LogFilter) []sdk.LogEntry {
	if ls, ok := p.view.(sdk.LogSource); ok {
		entries := ls.RecentLogs(filter)
		if entries != nil {
			return entries
		}
	}
	return []sdk.LogEntry{}
}

func (p *Plugin) handleStatus(w http.ResponseWriter, r *http.Request) {
	if !requireReadMethod(w, r) {
		return
	}
	ctx := r.Context()
	p.writeJSON(w, map[string]any{
		"health":   p.view.Health(ctx),
		"plugins":  p.view.PluginStatuses(),
		"modules":  p.moduleReports(ctx),
		"adapters": p.adapterStatuses(),
		"traces":   len(p.view.RecentTraces(200)),
		"logs":     len(p.recentLogs(sdk.LogFilter{})),
		"metrics":  p.view.Metrics(),
	})
}

func (p *Plugin) handlePlugins(w http.ResponseWriter, r *http.Request) {
	if !requireReadMethod(w, r) {
		return
	}
	p.writeJSON(w, p.view.PluginStatuses())
}

func (p *Plugin) handleModules(w http.ResponseWriter, r *http.Request) {
	if !requireReadMethod(w, r) {
		return
	}
	p.writeJSON(w, p.moduleReports(r.Context()))
}

func (p *Plugin) handleLogs(w http.ResponseWriter, r *http.Request) {
	if !requireReadMethod(w, r) {
		return
	}
	q := r.URL.Query()
	filter := sdk.LogFilter{
		Limit:  200,
		Level:  q.Get("level"),
		Module: q.Get("module"),
		Search: q.Get("search"),
	}
	if v := q.Get("limit"); v != "" {
		if n, err := strconv.Atoi(v); err == nil && n > 0 {
			if n > 1000 {
				n = 1000
			}
			filter.Limit = n
		}
	}
	p.writeJSON(w, p.recentLogs(filter))
}

func (p *Plugin) handleAdapters(w http.ResponseWriter, r *http.Request) {
	if !requireReadMethod(w, r) {
		return
	}
	p.writeJSON(w, p.adapterStatuses())
}

func (p *Plugin) handleAdapterAction(w http.ResponseWriter, r *http.Request) {
	rest := strings.TrimPrefix(r.URL.Path, "/api/adapters/")
	parts := strings.Split(strings.Trim(rest, "/"), "/")
	if len(parts) == 0 || parts[0] == "" {
		http.NotFound(w, r)
		return
	}
	id := parts[0]
	ac, ok := p.view.(sdk.AdapterController)
	if !ok {
		writeJSONError(w, http.StatusNotImplemented, "adapter controller is not available")
		return
	}
	if len(parts) == 2 && r.Method == http.MethodPost {
		var err error
		switch parts[1] {
		case "start":
			err = ac.StartAdapter(r.Context(), id)
		case "stop":
			err = ac.StopAdapter(r.Context(), id)
		case "restart":
			err = ac.RestartAdapter(r.Context(), id)
		default:
			http.NotFound(w, r)
			return
		}
		if err != nil {
			p.logger.Warn("adapter action failed", "adapter", id, "action", parts[1], "error", err)
			writeJSONError(w, http.StatusBadRequest, "adapter action failed")
			return
		}
		p.logger.Info("adapter action", "adapter", id, "action", parts[1])
		p.writeJSON(w, map[string]any{
			"ok":      true,
			"adapter": p.adapterStatus(id),
		})
		return
	}
	if len(parts) == 2 && parts[1] == "config" && (r.Method == http.MethodPut || r.Method == http.MethodPatch) {
		var patch map[string]any
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(&patch); err != nil {
			p.logger.Warn("adapter config request rejected", "adapter", id, "error", err)
			writeJSONError(w, http.StatusBadRequest, "invalid JSON body")
			return
		}
		status, err := ac.UpdateAdapterConfig(r.Context(), id, patch)
		if err != nil {
			p.logger.Warn("adapter config update failed", "adapter", id, "error", err)
			writeJSONError(w, http.StatusBadRequest, "adapter configuration update failed")
			return
		}
		p.logger.Info("adapter config updated", "adapter", id, "state", status.State)
		p.writeJSON(w, status)
		return
	}
	http.NotFound(w, r)
}

func (p *Plugin) adapterStatus(id string) any {
	for _, st := range p.adapterStatuses() {
		if st.ID == id {
			return st
		}
	}
	return nil
}

func (p *Plugin) handleToolSchema(w http.ResponseWriter, r *http.Request) {
	if !requireReadMethod(w, r) {
		return
	}
	name := r.URL.Query().Get("name")
	schema, ok := p.view.ToolSchema(name)
	if !ok {
		http.Error(w, "tool schema not found", http.StatusNotFound)
		return
	}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	_, _ = w.Write(schema)
}

func (p *Plugin) handleTraces(w http.ResponseWriter, r *http.Request) {
	if !requireReadMethod(w, r) {
		return
	}
	limit := 20
	if v := r.URL.Query().Get("limit"); v != "" {
		if n, err := strconv.Atoi(v); err == nil && n > 0 && n <= 200 {
			limit = n
		}
	}
	p.writeJSON(w, p.view.RecentTraces(limit))
}

func (p *Plugin) cognitiveView(w http.ResponseWriter) (sdk.CognitiveView, bool) {
	view, ok := p.view.(sdk.CognitiveView)
	if !ok {
		writeJSONError(w, http.StatusNotImplemented, "cognitive view is not available")
		return nil, false
	}
	return view, true
}

func requireReadMethod(w http.ResponseWriter, r *http.Request) bool {
	if r.Method == http.MethodGet || r.Method == http.MethodHead {
		return true
	}
	w.Header().Set("Allow", "GET, HEAD")
	writeJSONError(w, http.StatusMethodNotAllowed, "method not allowed")
	return false
}

func (p *Plugin) handleEmotion(w http.ResponseWriter, r *http.Request) {
	if !requireReadMethod(w, r) {
		return
	}
	view, ok := p.cognitiveView(w)
	if !ok {
		return
	}
	convID := strings.TrimSpace(r.URL.Query().Get("conversation_id"))
	if convID == "" {
		writeJSONError(w, http.StatusBadRequest, "conversation_id is required")
		return
	}
	state, err := view.Emotion(r.Context(), sdk.ConversationID(convID))
	if err != nil {
		p.logger.Warn("load emotion failed", "conversation_id", convID, "error", err)
		writeJSONError(w, http.StatusInternalServerError, "emotion state is unavailable")
		return
	}
	p.writeJSON(w, state)
}

func (p *Plugin) handleWorkingSet(w http.ResponseWriter, r *http.Request) {
	if !requireReadMethod(w, r) {
		return
	}
	view, ok := p.cognitiveView(w)
	if !ok {
		return
	}
	convID := strings.TrimSpace(r.URL.Query().Get("conversation_id"))
	if convID == "" {
		writeJSONError(w, http.StatusBadRequest, "conversation_id is required")
		return
	}
	workingSet, err := view.WorkingSet(r.Context(), sdk.ConversationID(convID))
	if err != nil {
		p.logger.Warn("load working set failed", "conversation_id", convID, "error", err)
		writeJSONError(w, http.StatusInternalServerError, "working set is unavailable")
		return
	}
	p.writeJSON(w, workingSet)
}

func validLearningStatus(status string) bool {
	switch strings.ToLower(strings.TrimSpace(status)) {
	case "candidate", "active", "pinned", "archived", "superseded", "deleted":
		return true
	default:
		return false
	}
}

func (p *Plugin) handleLearning(w http.ResponseWriter, r *http.Request) {
	if !requireReadMethod(w, r) {
		return
	}
	view, ok := p.cognitiveView(w)
	if !ok {
		return
	}
	q := r.URL.Query()
	scope := strings.TrimSpace(q.Get("scope"))
	status := strings.ToLower(strings.TrimSpace(q.Get("status")))
	if status != "" && !validLearningStatus(status) {
		writeJSONError(w, http.StatusBadRequest, "invalid learning status")
		return
	}
	limit := 50
	if raw := strings.TrimSpace(q.Get("limit")); raw != "" {
		parsed, err := strconv.Atoi(raw)
		if err != nil || parsed <= 0 {
			writeJSONError(w, http.StatusBadRequest, "limit must be a positive integer")
			return
		}
		limit = parsed
		if limit > 200 {
			limit = 200
		}
	}
	items, err := view.Learning(r.Context(), scope, status, limit)
	if err != nil {
		p.logger.Warn("load learning items failed", "scope", scope, "status", status, "error", err)
		writeJSONError(w, http.StatusInternalServerError, "learning items are unavailable")
		return
	}
	if items == nil {
		items = []sdk.LearningItem{}
	}
	p.writeJSON(w, items)
}

func validAuditQueryText(value string) bool {
	if len([]rune(strings.TrimSpace(value))) > 256 {
		return false
	}
	for _, r := range value {
		if r == 0 || unicode.IsControl(r) {
			return false
		}
	}
	return true
}

func (p *Plugin) handleCognitiveAudits(w http.ResponseWriter, r *http.Request) {
	if !requireReadMethod(w, r) {
		return
	}
	view, ok := p.view.(sdk.CognitiveAuditView)
	if !ok {
		writeJSONError(w, http.StatusNotImplemented, "cognitive audit view is not available")
		return
	}
	q := r.URL.Query()
	domain := strings.ToLower(strings.TrimSpace(q.Get("domain")))
	if domain != "" && domain != "memory" && domain != "learning" {
		writeJSONError(w, http.StatusBadRequest, "invalid cognitive audit domain")
		return
	}
	rawScope := q.Get("scope")
	if !validAuditQueryText(rawScope) {
		writeJSONError(w, http.StatusBadRequest, "invalid cognitive audit scope")
		return
	}
	scope := strings.TrimSpace(rawScope)
	rawTargetID := q.Get("target_id")
	if !validAuditQueryText(rawTargetID) {
		writeJSONError(w, http.StatusBadRequest, "invalid cognitive audit target_id")
		return
	}
	targetID := strings.TrimSpace(rawTargetID)
	var crossScope *bool
	if raw := strings.TrimSpace(q.Get("cross_scope")); raw != "" {
		parsed, err := strconv.ParseBool(raw)
		if err != nil {
			writeJSONError(w, http.StatusBadRequest, "cross_scope must be a boolean")
			return
		}
		crossScope = &parsed
	}
	limit := 50
	if raw := strings.TrimSpace(q.Get("limit")); raw != "" {
		parsed, err := strconv.Atoi(raw)
		if err != nil || parsed <= 0 {
			writeJSONError(w, http.StatusBadRequest, "limit must be a positive integer")
			return
		}
		limit = parsed
		if limit > 200 {
			limit = 200
		}
	}
	audits, err := view.ListCognitiveAudits(r.Context(), sdk.CognitiveAuditFilter{
		Domain:     domain,
		Scope:      scope,
		TargetID:   targetID,
		CrossScope: crossScope,
		Limit:      limit,
	})
	if err != nil {
		p.logger.Warn("load cognitive audits failed", "domain", domain, "scope", scope, "target_id", targetID, "error", err)
		writeJSONError(w, http.StatusInternalServerError, "cognitive audits are unavailable")
		return
	}
	if audits == nil {
		audits = []sdk.CognitiveAudit{}
	}
	p.writeJSON(w, audits)
}

const (
	defaultDiagnosticAuditLimit = 20
	maxDiagnosticAuditLimit     = 100
)

func (p *Plugin) handleDiagnostics(w http.ResponseWriter, r *http.Request) {
	if !requireReadMethod(w, r) {
		return
	}
	view, ok := p.view.(sdk.DiagnosticView)
	if !ok {
		writeJSONError(w, http.StatusNotImplemented, "diagnostic view is not available")
		return
	}
	q := r.URL.Query()
	rawConversationID := q.Get("conversation_id")
	if rawConversationID != "" && !validAuditQueryText(rawConversationID) {
		writeJSONError(w, http.StatusBadRequest, "invalid conversation_id")
		return
	}
	conversationID := strings.TrimSpace(rawConversationID)

	auditLimit := defaultDiagnosticAuditLimit
	if raw := strings.TrimSpace(q.Get("audit_limit")); raw != "" {
		parsed, err := strconv.Atoi(raw)
		if err != nil || parsed <= 0 {
			writeJSONError(w, http.StatusBadRequest, "audit_limit must be a positive integer")
			return
		}
		// 上限由 DiagnosticView 统一截断并设置 AuditsTruncated 标记，避免隐式丢失请求上限信息。
		auditLimit = parsed
	}
	snapshot, err := view.DiagnosticSnapshot(r.Context(), sdk.DiagnosticRequest{
		ConversationID: sdk.ConversationID(conversationID),
		AuditLimit:     auditLimit,
	})
	if err != nil {
		p.logger.Warn("load diagnostic snapshot failed", "conversation_id_set", conversationID != "", "audit_limit", auditLimit, "error", err)
		writeJSONError(w, http.StatusInternalServerError, "diagnostic snapshot is unavailable")
		return
	}
	p.writeJSON(w, snapshot)
}

func (p *Plugin) handleMetrics(w http.ResponseWriter, r *http.Request) {
	if !requireReadMethod(w, r) {
		return
	}
	w.Header().Set("Content-Type", "text/plain; version=0.0.4")
	metrics := p.view.Metrics()
	keys := make([]string, 0, len(metrics))
	for k := range metrics {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		_, _ = fmt.Fprintf(w, "%s %d\n", k, metrics[k])
	}
}

func (p *Plugin) writeJSON(w http.ResponseWriter, v any) {
	var body bytes.Buffer
	if err := json.NewEncoder(&body).Encode(v); err != nil {
		p.logger.Error("encode JSON response failed", "error", err)
		writeJSONError(w, http.StatusInternalServerError, "response encoding failed")
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	_, _ = w.Write(body.Bytes())
}

func writeJSONError(w http.ResponseWriter, status int, msg string) {
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(map[string]string{"error": msg})
}

// Report 实现 sdk.Reporter。
func (p *Plugin) Report(ctx context.Context) sdk.ModuleReport {
	report := p.tracker.Report()
	p.mu.Lock()
	report.Details["addr"] = p.AddrLocked()
	report.Details["started"] = p.started
	p.mu.Unlock()
	report.Details["token_set"] = p.cfg.Token != ""
	return report
}

// AddrLocked 要求调用方已持有 p.mu。
func (p *Plugin) AddrLocked() string {
	if p.addr != "" {
		return p.addr
	}
	return p.cfg.Addr
}

func (p *Plugin) Manual() string { return manual }

var _ sdk.Plugin = (*Plugin)(nil)
var _ sdk.Reporter = (*Plugin)(nil)
var _ sdk.Starter = (*Plugin)(nil)
var _ sdk.Stopper = (*Plugin)(nil)
var _ sdk.HealthChecker = (*Plugin)(nil)
