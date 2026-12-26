package onebot_test

import (
	"context"
	"testing"
	"time"

	"icarosu/bundles/standard"
	"icarosu/internal/kernel"
	"icarosu/internal/plugins/adapter/onebot"
	"icarosu/internal/sdk"
	"icarosu/internal/sdk/testkit"
)

func waitFor(t *testing.T, cond func() bool, msg string) {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatal(msg)
}

func TestPluginKernelEndToEnd(t *testing.T) {
	client := &fakeClient{}
	k := kernel.New(kernel.Options{LLM: &testkit.FakeLLM{Reply: "在的"}})
	p := onebot.NewPluginWithClient(client, func() onebot.Config {
		cfg := onebot.DefaultConfig()
		cfg.Enabled = true
		return cfg
	}(), nil)
	plugins := append(standard.Plugins(), p)
	if err := k.Register(plugins...); err != nil {
		t.Fatalf("register: %v", err)
	}
	if err := k.Start(context.Background()); err != nil {
		t.Fatalf("start: %v", err)
	}
	defer func() { _ = k.Stop(context.Background()) }()

	waitFor(t, func() bool { return p.Status().Connected }, "adapter should connect after kernel start")
	waitFor(t, func() bool { return client.handlerSnapshot() != nil }, "adapter should set message handler")

	if _, err := k.HandleEvent(context.Background(), sdk.Event{
		ID:   "e1",
		Kind: "message.created",
		Conversation: sdk.Conversation{
			ID:        "qq:user:200",
			AdapterID: "onebot",
			Kind:      "private",
			Metadata:  map[string]string{"native_id": "200"},
		},
		Actor: sdk.Actor{ID: "qq:user:200", Name: "小明"},
		Self:  "qq:user:1",
		Parts: []sdk.Part{{Type: sdk.PartText, Text: "在吗"}},
		Meta:  map[string]string{"native_message_id": "9"},
	}); err != nil {
		t.Fatalf("HandleEvent: %v", err)
	}
	waitFor(t, func() bool { return client.privateCount() == 1 }, "expected private send")
}

func TestPluginDisabledDoesNotConnect(t *testing.T) {
	client := &fakeClient{}
	cfg := onebot.DefaultConfig()
	cfg.Enabled = false
	p := onebot.NewPluginWithClient(client, cfg, nil)
	k := kernel.New(kernel.Options{LLM: &testkit.FakeLLM{Reply: "x"}})
	if err := k.Register(append(standard.Plugins(), p)...); err != nil {
		t.Fatalf("register: %v", err)
	}
	if err := k.Start(context.Background()); err != nil {
		t.Fatalf("start: %v", err)
	}
	defer func() { _ = k.Stop(context.Background()) }()

	time.Sleep(30 * time.Millisecond)
	if client.connectCount() != 0 {
		t.Fatal("disabled adapter should not connect")
	}
	st := p.Status()
	if st.State != "stopped" || st.Connected || st.Enabled {
		t.Fatalf("unexpected status: %+v", st)
	}
	if err := p.Adapter().Send(context.Background(), sdk.Action{
		Conversation: sdk.Conversation{ID: "qq:user:200", AdapterID: "onebot", Kind: "private", Metadata: map[string]string{"native_id": "200"}},
		Parts:        []sdk.Part{{Type: sdk.PartText, Text: "hi"}},
	}); err == nil {
		t.Fatal("expected send error while disconnected")
	}
	if _, err := p.Adapter().(sdk.MemberDirectory).ListMembers(context.Background(), sdk.Conversation{
		ID: "qq:group:100", AdapterID: "onebot", Kind: "group", Metadata: map[string]string{"native_id": "100"},
	}); err == nil {
		t.Fatal("expected member list error while disconnected")
	}
}

func TestPluginStartStopRestartAndConfig(t *testing.T) {
	client := &fakeClient{}
	cfg := onebot.DefaultConfig()
	cfg.WSURL = "ws://127.0.0.1:6700"
	cfg.AccessToken = "top-secret-token-value"
	cfg.AdminIDs = []int64{123456789}
	p := onebot.NewPluginWithClient(client, cfg, nil)
	k := kernel.New(kernel.Options{LLM: &testkit.FakeLLM{Reply: "x"}})
	if err := k.Register(append(standard.Plugins(), p)...); err != nil {
		t.Fatalf("register: %v", err)
	}
	if err := k.Start(context.Background()); err != nil {
		t.Fatalf("start: %v", err)
	}
	defer func() { _ = k.Stop(context.Background()) }()

	// 状态与配置脱敏。
	st := p.Status()
	if st.Config["access_token"] != "***" {
		t.Fatalf("access_token should be redacted, got %v", st.Config["access_token"])
	}
	if st.Config["ws_url"] != "ws://127.0.0.1:6700" {
		t.Fatalf("unexpected ws_url: %v", st.Config["ws_url"])
	}
	report := p.Report(context.Background())
	if report.Kind != "adapter" || report.Details["has_token"] != true || report.Details["ws_url"] != "ws://127.0.0.1:6700" {
		t.Fatalf("unexpected report: %+v", report)
	}
	if strings, _ := report.Details["has_token"].(bool); !strings {
		t.Fatalf("report should indicate token presence without value: %+v", report.Details)
	}

	if err := p.StartAdapter(context.Background()); err != nil {
		t.Fatalf("StartAdapter: %v", err)
	}
	waitFor(t, func() bool { return p.Status().Connected }, "adapter should connect after StartAdapter")
	if client.connectCount() != 1 {
		t.Fatalf("expected 1 connect, got %d", client.connectCount())
	}

	if err := p.RestartAdapter(context.Background()); err != nil {
		t.Fatalf("RestartAdapter: %v", err)
	}
	waitFor(t, func() bool { return p.Status().Connected && client.connectCount() >= 2 }, "adapter should reconnect after restart")

	if err := p.StopAdapter(context.Background()); err != nil {
		t.Fatalf("StopAdapter: %v", err)
	}
	if st := p.Status(); st.State != "stopped" || st.Connected || st.Enabled {
		t.Fatalf("unexpected stopped status: %+v", st)
	}
	if !client.closedSnapshot() {
		t.Fatal("client should be closed after stop")
	}

	// 配置更新：空 ws_url 拒绝。
	if err := p.ApplyConfig(onebot.Config{WSURL: "  "}); err == nil {
		t.Fatal("expected empty ws_url error")
	}
	next := p.Config()
	next.WSURL = "ws://127.0.0.1:7000"
	next.Enabled = true
	next.AdminIDs = []int64{1, 2}
	if err := p.ApplyConfig(next); err != nil {
		t.Fatalf("ApplyConfig: %v", err)
	}
	waitFor(t, func() bool { return p.Status().Connected }, "adapter should connect after config apply")
	if got := p.Config(); got.WSURL != "ws://127.0.0.1:7000" || len(got.AdminIDs) != 2 || !got.Enabled {
		t.Fatalf("unexpected config after apply: %+v", got)
	}
}

func TestPluginEventsAndCounters(t *testing.T) {
	client := &fakeClient{}
	cfg := onebot.DefaultConfig()
	cfg.Enabled = true
	p := onebot.NewPluginWithClient(client, cfg, nil)
	k := kernel.New(kernel.Options{LLM: &testkit.FakeLLM{Reply: "收到"}})
	if err := k.Register(append(standard.Plugins(), p)...); err != nil {
		t.Fatalf("register: %v", err)
	}
	if err := k.Start(context.Background()); err != nil {
		t.Fatalf("start: %v", err)
	}
	defer func() { _ = k.Stop(context.Background()) }()
	waitFor(t, func() bool { return p.Status().Connected }, "adapter should connect")
	waitFor(t, func() bool { return client.handlerSnapshot() != nil }, "handler should be set")

	handler := client.handlerSnapshot()
	handler(context.Background(), groupMessage())
	// 自消息会被丢弃并计入 events_dropped。
	self := groupMessage()
	self.UserID = self.SelfID
	handler(context.Background(), self)

	waitFor(t, func() bool {
		st := p.Status()
		return st.Counters["events_received"] >= 1 && st.Counters["events_dropped"] >= 1 && st.Counters["actions_sent"] >= 1
	}, "expected event and action counters")
	report := p.Report(context.Background())
	if report.LastActivity == nil {
		t.Fatal("expected last activity on report")
	}
}
