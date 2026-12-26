package llm

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"icarosu/internal/sdk"
)

// Config 是 OpenAI 兼容 API 客户端的配置。
type Config struct {
	Provider    string
	BaseURL     string
	APIKey      string
	Model       string
	Temperature float64
	MaxTokens   int
	Timeout     time.Duration
	LogCache    bool
}

// Tool 是可供模型调用的工具定义。
type Tool struct {
	Type     string       `json:"type"`
	Function ToolFunction `json:"function"`
}

// ToolFunction 是工具函数定义。
type ToolFunction struct {
	Name        string         `json:"name"`
	Description string         `json:"description"`
	Parameters  map[string]any `json:"parameters"`
}

// ToolCall 是模型返回的工具调用请求。
type ToolCall struct {
	ID       string           `json:"id"`
	Type     string           `json:"type"`
	Function ToolCallFunction `json:"function"`
}

// ToolCallFunction 是工具调用的函数部分。
type ToolCallFunction struct {
	Name      string `json:"name"`
	Arguments string `json:"arguments"`
}

// Message 是对话消息。
type Message struct {
	Role       string     `json:"role"`
	Content    string     `json:"content"`
	ToolCallID string     `json:"tool_call_id,omitempty"`
	ToolCalls  []ToolCall `json:"tool_calls,omitempty"`
}

// Response 是一次模型返回的完整结果。
type Response struct {
	Content   string
	Reasoning string
	ToolCalls []ToolCall
}

type chatRequest struct {
	Model       string    `json:"model"`
	Messages    []Message `json:"messages"`
	Tools       []Tool    `json:"tools,omitempty"`
	Temperature float64   `json:"temperature,omitempty"`
	MaxTokens   int       `json:"max_tokens,omitempty"`
	Stream      bool      `json:"stream"`
}

type responseMessage struct {
	Role             string          `json:"role"`
	Content          string          `json:"content"`
	ReasoningContent string          `json:"reasoning_content,omitempty"`
	Reasoning        json.RawMessage `json:"reasoning,omitempty"`
	ToolCalls        []ToolCall      `json:"tool_calls,omitempty"`
}

type usage struct {
	PromptTokens          int `json:"prompt_tokens,omitempty"`
	CompletionTokens      int `json:"completion_tokens,omitempty"`
	TotalTokens           int `json:"total_tokens,omitempty"`
	PromptCacheHitTokens  int `json:"prompt_cache_hit_tokens,omitempty"`
	PromptCacheMissTokens int `json:"prompt_cache_miss_tokens,omitempty"`
}

type chatResponse struct {
	Choices []struct {
		Message responseMessage `json:"message"`
	} `json:"choices"`
	Usage *usage `json:"usage,omitempty"`
	Error *struct {
		Message string `json:"message"`
	} `json:"error"`
}

// Client 是一个轻量 OpenAI 兼容 Chat Completions 客户端。
type Client struct {
	mu     sync.RWMutex
	config Config
	http   *http.Client
	logger *slog.Logger

	requests atomic.Int64
	tokens   atomic.Int64
	errors   atomic.Int64
	lastMS   atomic.Int64

	stateMu   sync.RWMutex
	lastError string
	lastAt    time.Time
}

// Stats 是 LLM 客户端的累计统计。
type Stats struct {
	Requests int64 `json:"requests"`
	Tokens   int64 `json:"tokens"`
	Errors   int64 `json:"errors"`
}

// Stats 返回当前累计统计。
func (c *Client) Stats() Stats {
	return Stats{
		Requests: c.requests.Load(),
		Tokens:   c.tokens.Load(),
		Errors:   c.errors.Load(),
	}
}

// Report 实现 sdk.Reporter，暴露 LLM 客户端运行状态（不包含密钥）。
func (c *Client) Report(ctx context.Context) sdk.ModuleReport {
	cfg := c.configSnapshot()
	c.stateMu.RLock()
	lastErr := c.lastError
	lastAt := c.lastAt
	c.stateMu.RUnlock()
	report := sdk.ModuleReport{
		ID:     "service.llm",
		Name:   "llm",
		Kind:   "service",
		Status: "running",
		Health: sdk.Healthy(),
		Counters: map[string]int64{
			"requests_total": c.requests.Load(),
			"tokens_total":   c.tokens.Load(),
			"errors_total":   c.errors.Load(),
		},
		Details: map[string]any{
			"provider":        cfg.Provider,
			"model":           cfg.Model,
			"base_url":        cfg.BaseURL,
			"last_latency_ms": c.lastMS.Load(),
		},
	}
	if !lastAt.IsZero() {
		report.LastActivity = &lastAt
	}
	if lastErr != "" {
		report.LastError = lastErr
	}
	return report
}

func (c *Client) recordError(err error) {
	if err == nil {
		return
	}
	now := time.Now()
	c.stateMu.Lock()
	c.lastError = err.Error()
	c.lastAt = now
	c.stateMu.Unlock()
}

func NewClient(cfg Config, logger *slog.Logger) *Client {
	if logger == nil {
		logger = slog.Default()
	}
	return &Client{
		config: cfg,
		// 超时由每次请求的 context 控制。
		http:   &http.Client{},
		logger: logger,
	}
}

func (c *Client) configSnapshot() Config {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.config
}

// Chat 发送一轮对话，返回模型回复文本（不启用工具调用）。
func (c *Client) Chat(ctx context.Context, messages []Message) (string, error) {
	resp, err := c.completeWithRetry(ctx, messages, nil)
	if err != nil {
		return "", err
	}
	if resp.Reasoning != "" {
		c.logger.Debug("llm reasoning", "reasoning", resp.Reasoning)
	}
	if len(resp.ToolCalls) > 0 {
		return "", fmt.Errorf("llm requested tools in chat mode")
	}
	if resp.Content == "" {
		return "", fmt.Errorf("llm returned empty reply")
	}
	c.logger.Debug("llm reply", "reply", resp.Content)
	return resp.Content, nil
}

// completeWithRetry 调用 Complete，并对可重试错误做简单退避重试。
func (c *Client) completeWithRetry(ctx context.Context, messages []Message, tools []Tool) (*Response, error) {
	const maxRetries = 2
	var lastErr error
	for attempt := 0; attempt <= maxRetries; attempt++ {
		resp, err := c.Complete(ctx, messages, tools)
		if err == nil {
			return resp, nil
		}
		lastErr = err
		if !shouldRetryLLM(err) || attempt == maxRetries {
			break
		}
		wait := time.Duration(attempt+1) * 500 * time.Millisecond
		c.logger.Warn("llm request failed, retrying", "module", "llm", "attempt", attempt+1, "error", err, "wait", wait.String())
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(wait):
		}
	}
	return nil, lastErr
}

func shouldRetryLLM(err error) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return false
	}
	s := err.Error()
	// 鉴权/参数类错误不重试；只匹配状态码上下文，避免 "4000" 之类误判。
	for _, code := range []string{"returned 400", "returned 401", "returned 403", "returned 404", "returned 422"} {
		if strings.Contains(s, code) {
			return false
		}
	}
	return true
}

// Complete 发送一次请求，返回包含思考过程、文本和工具调用的完整响应。
func (c *Client) Complete(ctx context.Context, messages []Message, tools []Tool) (resp *Response, err error) {
	started := time.Now()
	c.requests.Add(1)
	defer func() {
		ms := time.Since(started).Milliseconds()
		c.lastMS.Store(ms)
		if err != nil {
			c.errors.Add(1)
			c.recordError(err)
			c.logger.Warn("llm request failed", "module", "llm", "model", c.configSnapshot().Model, "duration_ms", ms, "error", err)
		}
	}()

	cfg := c.configSnapshot()
	if cfg.BaseURL == "" {
		return nil, fmt.Errorf("llm base_url is empty")
	}
	if cfg.Model == "" {
		return nil, fmt.Errorf("llm model is empty")
	}

	timeout := cfg.Timeout
	if timeout <= 0 {
		timeout = 30 * time.Second
	}
	reqCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	url := strings.TrimRight(cfg.BaseURL, "/") + "/chat/completions"

	body, err := json.Marshal(chatRequest{
		Model:       cfg.Model,
		Messages:    messages,
		Tools:       tools,
		Temperature: cfg.Temperature,
		MaxTokens:   cfg.MaxTokens,
		Stream:      false,
	})
	if err != nil {
		return nil, fmt.Errorf("marshal llm request: %w", err)
	}

	req, err := http.NewRequestWithContext(reqCtx, http.MethodPost, url, bytes.NewReader(body))
	if err != nil {
		return nil, fmt.Errorf("create llm request: %w", err)
	}
	req.Header.Set("Content-Type", "application/json")
	if cfg.APIKey != "" {
		req.Header.Set("Authorization", "Bearer "+cfg.APIKey)
	}

	c.logger.Debug("llm request", "module", "llm", "model", cfg.Model, "messages", len(messages), "tools", len(tools))

	httpResp, err := c.http.Do(req)
	if err != nil {
		return nil, fmt.Errorf("call llm api: %w", err)
	}
	defer httpResp.Body.Close()

	data, err := io.ReadAll(io.LimitReader(httpResp.Body, 4<<20))
	if err != nil {
		return nil, fmt.Errorf("read llm response: %w", err)
	}

	if httpResp.StatusCode < 200 || httpResp.StatusCode >= 300 {
		return nil, fmt.Errorf("llm api returned %d: %s", httpResp.StatusCode, strings.TrimSpace(string(data)))
	}

	var result chatResponse
	if err := json.Unmarshal(data, &result); err != nil {
		return nil, fmt.Errorf("parse llm response: %w", err)
	}
	if result.Error != nil {
		return nil, fmt.Errorf("llm api error: %s", result.Error.Message)
	}
	if len(result.Choices) == 0 {
		return nil, fmt.Errorf("llm response has no choices")
	}

	msg := result.Choices[0].Message

	if result.Usage != nil {
		c.tokens.Add(int64(result.Usage.TotalTokens))
	}
	c.stateMu.Lock()
	c.lastAt = time.Now()
	c.stateMu.Unlock()
	c.logger.Info("llm response", "module", "llm", "model", cfg.Model, "duration_ms", time.Since(started).Milliseconds(), "prompt_tokens", usagePrompt(result.Usage), "completion_tokens", usageCompletion(result.Usage), "total_tokens", usageTotal(result.Usage), "tool_calls", len(msg.ToolCalls))

	if cfg.LogCache && result.Usage != nil {
		hit := result.Usage.PromptCacheHitTokens
		miss := result.Usage.PromptCacheMissTokens
		if hit > 0 || miss > 0 {
			ratio := 0.0
			if total := hit + miss; total > 0 {
				ratio = float64(hit) / float64(total) * 100
			}
			c.logger.Info("llm cache", "module", "llm",
				"hit_tokens", hit,
				"miss_tokens", miss,
				"hit_ratio", fmt.Sprintf("%.1f%%", ratio),
				"prompt_tokens", result.Usage.PromptTokens,
				"completion_tokens", result.Usage.CompletionTokens,
				"total_tokens", result.Usage.TotalTokens,
			)
		}
	}

	return &Response{
		Content:   strings.TrimSpace(msg.Content),
		Reasoning: extractReasoning(msg),
		ToolCalls: msg.ToolCalls,
	}, nil
}

func usagePrompt(u *usage) int {
	if u == nil {
		return 0
	}
	return u.PromptTokens
}

func usageCompletion(u *usage) int {
	if u == nil {
		return 0
	}
	return u.CompletionTokens
}

func usageTotal(u *usage) int {
	if u == nil {
		return 0
	}
	return u.TotalTokens
}

func extractReasoning(msg responseMessage) string {
	if s := strings.TrimSpace(msg.ReasoningContent); s != "" {
		return s
	}
	if len(msg.Reasoning) > 0 && string(msg.Reasoning) != "null" {
		return string(msg.Reasoning)
	}
	return ""
}
