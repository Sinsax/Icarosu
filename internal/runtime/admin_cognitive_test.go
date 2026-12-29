package runtime_test

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"path/filepath"
	"testing"

	"icarosu/internal/config"
	localadapter "icarosu/internal/plugins/adapter/local"
	"icarosu/internal/plugins/adapter/onebot"
	webuiplugin "icarosu/internal/plugins/interface/webui"
	"icarosu/internal/runtime"
	"icarosu/internal/sdk"
	"icarosu/internal/store"
)

func TestRuntimeCognitiveDebugEndpoints(t *testing.T) {
	llmSrv := mockLLMServer(t, "你好")
	corePath := writeCoreConfig(t,
		llmSrv.URL,
		onebot.Config{Enabled: false, WSURL: "ws://127.0.0.1:6700"},
		webuiplugin.Config{Addr: "127.0.0.1:0", Token: "webui-token-value"},
	)
	cfg, err := config.Load(corePath)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	cfg.Store.DSN = filepath.Join(t.TempDir(), "cognitive.db")

	// Pre-populate entries from two scopes so the admin review endpoints can prove that
	// an empty scope is intentionally cross-conversation while an explicit scope is isolated.
	st, err := store.Open(cfg.Store)
	if err != nil {
		t.Fatalf("open prepopulate store: %v", err)
	}
	if _, err := st.SaveLearningItem(store.LearningItemRecord{
		Scope: "local:main", Kind: "preference", Title: "回复偏好", Content: "喜欢简洁回答",
		Status: "candidate", Confidence: 0.7,
	}); err != nil {
		t.Fatalf("save local learning item: %v", err)
	}
	if _, err := st.SaveLearningItem(store.LearningItemRecord{
		Scope: "qq:group:42", Kind: "jargon", Title: "群内黑话", Content: "上分=开始游戏",
		Status: "active", Confidence: 0.9,
	}); err != nil {
		t.Fatalf("save group learning item: %v", err)
	}
	if _, err := st.SaveMemoryItem(store.MemoryItemRecord{
		Scope: "local:main", Kind: "fact", Content: "部署窗口在周末", Strength: 0.7, Confidence: 0.8,
		Tags: []string{"deploy"}, Source: "test",
	}); err != nil {
		t.Fatalf("save local memory item: %v", err)
	}
	if _, err := st.SaveMemoryItem(store.MemoryItemRecord{
		Scope: "qq:group:42", Kind: "fact", Content: "群公告：周五维护", Strength: 0.6, Confidence: 0.8,
		Tags: []string{"maintenance"}, Source: "test",
	}); err != nil {
		t.Fatalf("save group memory item: %v", err)
	}
	if err := st.Close(); err != nil {
		t.Fatalf("close prepopulate store: %v", err)
	}

	rt, err := runtime.New(cfg, runtime.Options{
		Adapter:    runtime.AdapterNone,
		WebUI:      true,
		LogWriter:  io.Discard,
		ConfigPath: corePath,
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	if err := rt.Start(context.Background()); err != nil {
		t.Fatalf("Start: %v", err)
	}
	defer func() { _ = rt.Stop(context.Background()) }()

	res, err := rt.Ask(context.Background(), "谢谢，在吗")
	if err != nil {
		t.Fatalf("Ask: %v", err)
	}
	if res.Text != "你好" {
		t.Fatalf("unexpected reply: %+v", res)
	}

	base := "http://" + rt.WebUIAddr()
	getJSON := func(path string, dst any) {
		t.Helper()
		req, _ := http.NewRequest(http.MethodGet, base+path, nil)
		req.Header.Set("Authorization", "Bearer webui-token-value")
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatalf("GET %s: %v", path, err)
		}
		defer resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			body, _ := io.ReadAll(resp.Body)
			t.Fatalf("GET %s: status=%d body=%s", path, resp.StatusCode, body)
		}
		if err := json.NewDecoder(resp.Body).Decode(dst); err != nil {
			t.Fatalf("decode %s: %v", path, err)
		}
	}

	var emotion sdk.EmotionState
	getJSON("/api/emotion?conversation_id="+url.QueryEscape(string(localadapter.ConvID)), &emotion)
	if emotion.UpdatedAt.IsZero() {
		t.Fatalf("expected persisted emotion snapshot, got %+v", emotion)
	}

	var working sdk.WorkingSet
	getJSON("/api/memory/working?conversation_id="+url.QueryEscape(string(localadapter.ConvID)), &working)
	if working.ConversationID != localadapter.ConvID || len(working.Recent) == 0 {
		t.Fatalf("expected populated working set, got %+v", working)
	}
	foundUser := false
	for _, msg := range working.Recent {
		if msg.Text == "谢谢，在吗" {
			foundUser = true
			break
		}
	}
	if !foundUser {
		t.Fatalf("working set missing current user message: %+v", working.Recent)
	}

	var allLearning []sdk.LearningItem
	getJSON("/api/learning", &allLearning)
	if len(allLearning) != 2 {
		t.Fatalf("expected cross-scope review list with 2 items, got %+v", allLearning)
	}
	scopedPath := "/api/learning?scope=" + url.QueryEscape("local:main") + "&status=candidate"
	var scopedLearning []sdk.LearningItem
	getJSON(scopedPath, &scopedLearning)
	if len(scopedLearning) != 1 || scopedLearning[0].Scope != "local:main" || scopedLearning[0].Content != "喜欢简洁回答" {
		t.Fatalf("unexpected scoped learning items: %+v", scopedLearning)
	}

	var traces []sdk.Trace
	getJSON("/api/traces?limit=20", &traces)
	var turnTrace *sdk.Trace
	for i := range traces {
		if traces[i].TurnID == res.TurnID {
			turnTrace = &traces[i]
			break
		}
	}
	if turnTrace == nil {
		t.Fatalf("trace %q not found in %+v", res.TurnID, traces)
	}
	if turnTrace.WorkingRecentTokens <= 0 || turnTrace.EmotionBefore == nil || turnTrace.EmotionAfter == nil || turnTrace.ToolSelection == nil {
		t.Fatalf("trace missing cognitive snapshots: %+v", *turnTrace)
	}

	// Admin cognitive query tools are registered alongside the existing admin toolset.
	for _, name := range []string{"admin_emotion", "admin_working_set", "admin_learning", "admin_memory_recall", "emotion_set", "learning_teach", "learning_review"} {
		if _, ok := rt.Kernel().ToolSchema(name); !ok {
			t.Fatalf("tool schema %q not registered", name)
		}
	}
}
