package learning_test

import (
	"context"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"icarosu/internal/config"
	"icarosu/internal/plugins/reflection/learning"
	"icarosu/internal/sdk"
	"icarosu/internal/store"
)

func openLearningTestStore(t *testing.T) *store.Store {
	t.Helper()
	st, err := store.Open(config.StoreConfig{Driver: "sqlite", DSN: filepath.Join(t.TempDir(), "learning.db")})
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })
	return st
}

type scriptedReply struct {
	text string
	err  error
}

// scriptedLearningLLM is race-safe and records every Chat call. The optional
// gate blocks calls until closed or until the caller context is canceled.
type scriptedLearningLLM struct {
	mu       sync.Mutex
	replies  []scriptedReply
	calls    int
	messages [][]sdk.Message
	gate     <-chan struct{}
}

func (l *scriptedLearningLLM) Chat(ctx context.Context, messages []sdk.Message) (string, error) {
	l.mu.Lock()
	idx := l.calls
	l.calls++
	l.messages = append(l.messages, append([]sdk.Message(nil), messages...))
	var reply scriptedReply
	if idx < len(l.replies) {
		reply = l.replies[idx]
	} else if len(l.replies) > 0 {
		reply = l.replies[len(l.replies)-1]
	}
	l.mu.Unlock()
	if l.gate != nil {
		select {
		case <-l.gate:
		case <-ctx.Done():
			return "", ctx.Err()
		}
	}
	return reply.text, reply.err
}

func (l *scriptedLearningLLM) Complete(context.Context, []sdk.Message, []sdk.ToolDefinition) (sdk.Response, error) {
	return sdk.Response{}, nil
}

func (l *scriptedLearningLLM) Calls() int {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.calls
}

func (l *scriptedLearningLLM) Messages() [][]sdk.Message {
	l.mu.Lock()
	defer l.mu.Unlock()
	out := make([][]sdk.Message, len(l.messages))
	for i := range l.messages {
		out[i] = append([]sdk.Message(nil), l.messages[i]...)
	}
	return out
}

// cancelLearningLLM blocks until the extraction context is canceled.
type cancelLearningLLM struct {
	started chan struct{}
	once    sync.Once
	mu      sync.Mutex
	calls   int
}

func newCancelLearningLLM() *cancelLearningLLM {
	return &cancelLearningLLM{started: make(chan struct{})}
}

func (l *cancelLearningLLM) Chat(ctx context.Context, _ []sdk.Message) (string, error) {
	l.mu.Lock()
	l.calls++
	l.mu.Unlock()
	l.once.Do(func() { close(l.started) })
	<-ctx.Done()
	return "", ctx.Err()
}

func (l *cancelLearningLLM) Complete(context.Context, []sdk.Message, []sdk.ToolDefinition) (sdk.Response, error) {
	return sdk.Response{}, nil
}

func (l *cancelLearningLLM) Calls() int {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.calls
}

type fakeLearningClock struct {
	mu  sync.Mutex
	now time.Time
}

func (c *fakeLearningClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *fakeLearningClock) Set(t time.Time) {
	c.mu.Lock()
	c.now = t
	c.mu.Unlock()
}

func learningTool(t *testing.T, p sdk.Plugin, name string) sdk.Tool {
	t.Helper()
	for _, tool := range p.(sdk.ToolProvider).Tools() {
		if tool.Name == name {
			return tool
		}
	}
	t.Fatalf("tool %q not found", name)
	return sdk.Tool{}
}

func messageEvent(convID sdk.ConversationID, text string) sdk.Event {
	return sdk.Event{
		ID:           sdk.EventID("evt-" + string(convID)),
		Kind:         "message.created",
		Conversation: sdk.Conversation{ID: convID, Kind: "group"},
		Actor:        sdk.Actor{ID: "user-1", Name: "tester"},
		Parts:        []sdk.Part{{Type: sdk.PartText, Text: text}},
	}
}

func waitForLearning(t *testing.T, timeout time.Duration, cond func() bool, msg string) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("condition not reached: %s", msg)
}

func waitForLearningCounter(t *testing.T, p sdk.Plugin, counter string, want int64) {
	t.Helper()
	waitForLearning(t, 3*time.Second, func() bool {
		return p.(sdk.Reporter).Report(context.Background()).Counters[counter] >= want
	}, "counter "+counter)
}

func learningItems(t *testing.T, st *store.Store, scope string) []store.LearningItemRecord {
	t.Helper()
	items, err := st.ListAllLearningItems(scope)
	if err != nil {
		t.Fatalf("list learning items: %v", err)
	}
	return items
}

func newStoredLearningPlugin(st *store.Store, cfg learning.Config, llm sdk.LLM) sdk.Plugin {
	return learning.NewWithStore(st, cfg, llm, nil)
}

func newStoredLearningPluginWithClock(st *store.Store, cfg learning.Config, llm sdk.LLM, clock sdk.Clock) sdk.Plugin {
	return learning.NewWithClock(st, cfg, llm, clock, nil)
}
