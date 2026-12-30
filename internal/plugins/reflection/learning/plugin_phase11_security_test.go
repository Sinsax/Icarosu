package learning_test

import (
	"context"
	"testing"

	"icarosu/internal/plugins/reflection/learning"
	"icarosu/internal/sdk"
	"icarosu/internal/store"
)

func TestLearningLLMOutputRejectsNewCredentialFormsBeforeStore(t *testing.T) {
	st := openLearningTestStore(t)
	llm := &scriptedLearningLLM{replies: []scriptedReply{{
		text: `{"items":[{"kind":"expression","title":"凭据候选","content":"OPENAI_API_KEY=plainsecret123","confidence":0.9}]}`,
	}}}
	p := newStoredLearningPlugin(st, learning.Config{SampleEvery: 1}, llm)
	conv := sdk.ConversationID("qq:group:phase11-learning-output")
	p.(sdk.Observer).Observe(context.Background(), messageEvent(conv, "请记录这个普通表达用于测试"))
	waitForLearningCounter(t, p, "extract_ok", 1)
	if items := learningItems(t, st, string(conv)); len(items) != 0 {
		t.Fatalf("unsafe LLM output was stored: %+v", items)
	}
	if items, err := st.ListLearningItems(string(conv), "", 10); err != nil || len(items) != 0 {
		t.Fatalf("unsafe LLM output visible in store: %+v err=%v", items, err)
	}
	report := p.(sdk.Reporter).Report(context.Background())
	if report.Counters["rejected_candidates"] < 1 {
		t.Fatalf("unsafe LLM output was not counted as rejected: %+v", report.Counters)
	}
	if err := p.(sdk.Stopper).Stop(context.Background()); err != nil {
		t.Fatalf("Stop: %v", err)
	}
}

func TestLearningProviderAndTeachFilterNewCredentialForms(t *testing.T) {
	st := openLearningTestStore(t)
	conv := sdk.ConversationID("qq:group:phase11-learning-provider")
	if _, err := st.SaveLearningItem(store.LearningItemRecord{
		Scope: string(conv), Kind: store.LearningKindExpression, Title: "危险凭据",
		Content: "OPENAI_API_KEY=plainsecret123", Status: store.LearningStatusActive, Confidence: 0.9,
	}); err != nil {
		t.Fatalf("seed unsafe learning record: %v", err)
	}
	if _, err := st.SaveLearningItem(store.LearningItemRecord{
		Scope: string(conv), Kind: store.LearningKindJargon, Title: "私钥残留",
		Content: "-----BEGIN EC PRIVATE KEY-----\nMIIE_material\n-----END EC PRIVATE KEY-----",
		Status:  store.LearningStatusActive, Confidence: 0.9,
	}); err != nil {
		t.Fatalf("seed unsafe private key record: %v", err)
	}
	p := newStoredLearningPlugin(st, learning.Config{}, nil)
	items, err := p.(sdk.LearningProvider).Learning(context.Background(), conv)
	if err != nil || len(items) != 0 {
		t.Fatalf("unsafe learning records reached provider: items=%+v err=%v", items, err)
	}
	blocks, err := p.(sdk.ContextProvider).Provide(context.Background(), &sdk.Turn{
		Event: messageEvent(conv, "普通对话"),
	})
	if err != nil || len(blocks) != 0 {
		t.Fatalf("unsafe learning records reached context: blocks=%+v err=%v", blocks, err)
	}
	teach := learningTool(t, p, "learning_teach")
	if _, err := teach.Execute(context.Background(), sdk.ToolCall{
		Conversation: sdk.Conversation{ID: conv}, Actor: sdk.Actor{ID: "admin", IsAdmin: true},
		Arguments: []byte(`{"kind":"expression","content":"AKIAABCDEFGHIJKLMNOP"}`),
	}); err == nil {
		t.Fatal("learning_teach accepted AKIA credential form")
	}
	if items, _ := st.ListLearningItems(string(conv), "", 10); len(items) != 2 {
		t.Fatalf("rejected teach added unexpected records: %+v", items)
	}
}
