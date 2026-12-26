package testkit

import (
	"context"
	"encoding/json"
	"sync"
	"time"

	"icarosu/internal/sdk"
)

// FakeClock 是可推进的测试时钟。
type FakeClock struct {
	mu  sync.Mutex
	now time.Time
}

func NewFakeClock(t time.Time) *FakeClock {
	return &FakeClock{now: t}
}

func (c *FakeClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *FakeClock) Advance(d time.Duration) {
	c.mu.Lock()
	c.now = c.now.Add(d)
	c.mu.Unlock()
}

// FakeLLM 是返回固定回复的 LLM。
// ToolCalls 首次 Complete 返回一次；after first round it replies with Reply.
// Rounds 可选：按轮次返回不同 ToolCalls（下标从 0 开始）。
type FakeLLM struct {
	mu        sync.Mutex
	Reply     string
	Err       error
	Calls     int
	ToolCalls []sdk.LLMToolCall
	Rounds    [][]sdk.LLMToolCall
	Messages  [][]sdk.Message
}

func (f *FakeLLM) Chat(ctx context.Context, messages []sdk.Message) (string, error) {
	f.mu.Lock()
	f.Calls++
	f.Messages = append(f.Messages, append([]sdk.Message(nil), messages...))
	f.mu.Unlock()
	return f.Reply, f.Err
}

func (f *FakeLLM) Complete(ctx context.Context, messages []sdk.Message, tools []sdk.ToolDefinition) (sdk.Response, error) {
	f.mu.Lock()
	round := f.Calls
	f.Calls++
	f.Messages = append(f.Messages, append([]sdk.Message(nil), messages...))
	var calls []sdk.LLMToolCall
	switch {
	case round < len(f.Rounds):
		calls = append([]sdk.LLMToolCall(nil), f.Rounds[round]...)
	case round == 0:
		calls = append([]sdk.LLMToolCall(nil), f.ToolCalls...)
	}
	reply := f.Reply
	err := f.Err
	f.mu.Unlock()
	if len(calls) > 0 {
		return sdk.Response{Content: reply, ToolCalls: calls}, nil
	}
	return sdk.Response{Content: reply}, err
}

// FakeActionSink 记录发送的动作。
type FakeActionSink struct {
	mu      sync.Mutex
	Actions []sdk.Action
	Err     error
}

func (s *FakeActionSink) Send(ctx context.Context, a sdk.Action) error {
	s.mu.Lock()
	s.Actions = append(s.Actions, a)
	s.mu.Unlock()
	return s.Err
}

// FakeVision 是可配置的图片理解。
type FakeVision struct {
	mu       sync.Mutex
	Analysis sdk.ImageAnalysis
	Err      error
	Calls    int
}

func (v *FakeVision) AnalyzeImage(ctx context.Context, url, persona string) (sdk.ImageAnalysis, error) {
	v.mu.Lock()
	v.Calls++
	v.mu.Unlock()
	return v.Analysis, v.Err
}

// FakeMemeStore 记录收藏的图片。
type FakeMemeStore struct {
	mu    sync.Mutex
	Saved []string
	Err   error
}

func (m *FakeMemeStore) SaveFromURL(ctx context.Context, url string) (string, error) {
	m.mu.Lock()
	m.Saved = append(m.Saved, url)
	m.mu.Unlock()
	return url, m.Err
}

func (m *FakeMemeStore) SavedURLs() []string {
	m.mu.Lock()
	defer m.mu.Unlock()
	return append([]string(nil), m.Saved...)
}

// FakeMemberDirectory 返回固定成员列表。
type FakeMemberDirectory struct {
	Members []sdk.Member
	Err     error
}

func (d *FakeMemberDirectory) ListMembers(ctx context.Context, c sdk.Conversation) ([]sdk.Member, error) {
	return d.Members, d.Err
}

// MustJSON 是测试里构造 JSON schema 的小工具。
func MustJSON(s string) json.RawMessage {
	if !json.Valid([]byte(s)) {
		panic("invalid json: " + s)
	}
	return json.RawMessage(s)
}

var (
	_ sdk.LLM             = (*FakeLLM)(nil)
	_ sdk.ActionSink      = (*FakeActionSink)(nil)
	_ sdk.Clock           = (*FakeClock)(nil)
	_ sdk.MemberDirectory = (*FakeMemberDirectory)(nil)
	_ sdk.Vision          = (*FakeVision)(nil)
	_ sdk.MemeStore       = (*FakeMemeStore)(nil)
)
