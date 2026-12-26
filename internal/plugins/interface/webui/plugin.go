package webui

import (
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

	"icarosu/internal/sdk"
)

//go:embed index.html
var indexHTML string

//go:embed MANUAL.md
var manual string

type Config struct {
	Enabled bool   `json:"enabled"`
	Addr    string `json:"addr"`
	Token   string `json:"token"`
}

type Plugin struct {
	view    sdk.AdminView
	cfg     Config
	logger  *slog.Logger
	mu      sync.Mutex
	server  *http.Server
	started bool
}

func New(view sdk.AdminView, logger *slog.Logger) sdk.Plugin {
	return NewWithConfig(view, Config{Enabled: true, Addr: "127.0.0.1:8081"}, logger)
}

// NewWithConfig 允许测试/嵌入方显式指定 token/addr。
func NewWithConfig(view sdk.AdminView, cfg Config, logger *slog.Logger) sdk.Plugin {
	if logger == nil {
		logger = slog.Default()
	}
	if cfg.Addr == "" {
		cfg.Addr = "127.0.0.1:8081"
	}
	return &Plugin{view: view, cfg: cfg, logger: logger}
}

func (p *Plugin) ID() string { return "interface.webui" }

func (p *Plugin) Start(ctx context.Context) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.started {
		return nil
	}
	if !p.cfg.Enabled {
		return nil
	}
	if p.cfg.Token == "" && !isLoopbackAddr(p.cfg.Addr) {
		return fmt.Errorf("webui token is required when listening on non-loopback address %q", p.cfg.Addr)
	}
	ln, err := net.Listen("tcp", p.cfg.Addr)
	if err != nil {
		return fmt.Errorf("listen webui %q: %w", p.cfg.Addr, err)
	}
	p.server = &http.Server{
		Addr:              p.cfg.Addr,
		Handler:           p.Handler(),
		ReadHeaderTimeout: 5 * time.Second,
	}
	p.started = true
	server := p.server
	p.logger.Info("webui plugin started", "addr", p.cfg.Addr)
	go func() {
		if err := server.Serve(ln); err != nil && err != http.ErrServerClosed {
			p.logger.Error("webui plugin server error", "error", err)
		}
	}()
	return nil
}

func (p *Plugin) Stop(ctx context.Context) error {
	p.mu.Lock()
	server := p.server
	p.server = nil
	p.started = false
	p.mu.Unlock()
	if server == nil {
		return nil
	}
	if err := server.Shutdown(ctx); err != nil {
		return server.Close()
	}
	return nil
}

func (p *Plugin) Health(ctx context.Context) sdk.Health {
	p.mu.Lock()
	started, enabled := p.started, p.cfg.Enabled
	p.mu.Unlock()
	if !enabled {
		return sdk.Degraded("disabled")
	}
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
	mux.HandleFunc("/api/tools/schema", p.handleToolSchema)
	mux.HandleFunc("/api/traces", p.handleTraces)
	mux.HandleFunc("/metrics", p.handleMetrics)
	return p.auth(mux)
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
	origin := r.Header.Get("Origin")
	if origin == "" {
		return true
	}
	u, err := url.Parse(origin)
	if err != nil {
		return false
	}
	return strings.EqualFold(u.Host, r.Host)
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
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	_, _ = w.Write([]byte(indexHTML))
}

func (p *Plugin) handleHealth(w http.ResponseWriter, r *http.Request) {
	p.writeJSON(w, p.view.Health(r.Context()))
}

func (p *Plugin) handleStatus(w http.ResponseWriter, r *http.Request) {
	p.writeJSON(w, map[string]any{
		"health":  p.view.Health(r.Context()),
		"plugins": p.view.PluginStatuses(),
		"traces":  len(p.view.RecentTraces(200)),
		"metrics": p.view.Metrics(),
	})
}

func (p *Plugin) handlePlugins(w http.ResponseWriter, r *http.Request) {
	p.writeJSON(w, p.view.PluginStatuses())
}

func (p *Plugin) handleToolSchema(w http.ResponseWriter, r *http.Request) {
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
	limit := 20
	if v := r.URL.Query().Get("limit"); v != "" {
		if n, err := strconv.Atoi(v); err == nil && n > 0 && n <= 200 {
			limit = n
		}
	}
	p.writeJSON(w, p.view.RecentTraces(limit))
}

func (p *Plugin) handleMetrics(w http.ResponseWriter, r *http.Request) {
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
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	if err := json.NewEncoder(w).Encode(v); err != nil {
		http.Error(w, fmt.Sprintf("encode: %v", err), http.StatusInternalServerError)
	}
}

func (p *Plugin) Manual() string { return manual }

var _ sdk.Plugin = (*Plugin)(nil)
