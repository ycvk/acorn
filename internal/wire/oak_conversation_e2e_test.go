package wire

import (
	"context"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"

	"github.com/ycvk/acorn/internal/config"
	oakui "github.com/ycvk/acorn/internal/oak/ui"
)

// conversationWindow opens a container on the scripted provider and a
// window on one thread of it, chosen.
func conversationWindow(t *testing.T, provider *fakeOpenAI, configure func(*testing.T, string) *config.Config) (*Container, *ui.Tester, string) {
	t.Helper()
	server := httptest.NewServer(provider)
	t.Cleanup(server.Close)
	c, err := NewContainer(context.Background(), configure(t, server.URL), Options{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = c.Close() })
	thread, err := c.threads.CreateThread(context.Background(), "登录页", "")
	if err != nil {
		t.Fatal(err)
	}
	app := oakui.NewApp(c.Services(), oakui.Desktop{})
	app.ShowThread(thread.ID)
	tt := ui.NewTester(app.View, 1000, 800)
	t.Cleanup(tt.Close)
	waitText(t, tt, "登录页")
	return c, tt, thread.ID
}

// say writes text in the composer and sends it with Enter.
func say(t *testing.T, tt *ui.Tester, text string) {
	t.Helper()
	if err := tt.Focus("消息"); err != nil {
		t.Fatal(err)
	}
	tt.Type(text)
	tt.Key(0, ui.KeyEnter)
}

// waitExactText runs frames of tt until it shows text whole, as a button
// whose label another text holds.
func waitExactText(t *testing.T, tt *ui.Tester, text string) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for !tt.HasExactText(text) {
		if time.Now().After(deadline) {
			t.Fatalf("the window never showed %q; it shows %q", text, tt.Texts())
		}
		time.Sleep(5 * time.Millisecond)
		tt.Frame()
	}
}

func untracked(t *testing.T, tt *ui.Tester) {
	t.Helper()
	if u := tt.Untracked(); len(u) > 0 {
		t.Fatalf("untracked reads: %v", u)
	}
}

// The owner writes in a thread and the reply streams in; a run's tool
// calls show as steps.
func TestTheConversationShowsRepliesAndSteps(t *testing.T) {
	provider := &fakeOpenAI{replies: []string{
		streamedReply("我先", "看看登录页。"),
		toolCallChunk("look", "shell", map[string]any{"command": "printf ok"}),
		textReply("看完了。"),
	}}
	_, tt, _ := conversationWindow(t, provider, func(t *testing.T, url string) *config.Config { return writeTestConfig(t, url, "", briefingOff) })
	say(t, tt, "看看登录页")
	waitText(t, tt, "看看登录页", "我先看看登录页。")
	say(t, tt, "跑一下")
	waitText(t, tt, "1 个步骤", "✓ shell printf ok", "看完了。")
	untracked(t, tt)
}

// A call that waits for the owner shows as a card; approving it lets the
// run go on to its end.
func TestTheConversationAsksForApproval(t *testing.T) {
	provider := &fakeOpenAI{replies: []string{sseChunks(recallCallStream, toolCallsFinish), textReply("查过了。")}}
	_, tt, _ := conversationWindow(t, provider, func(t *testing.T, url string) *config.Config { return writeApprovalTestConfig(t, url) })
	say(t, tt, "查一下 probe")
	waitText(t, tt, "recall 等你批准", "等你决定")
	waitExactText(t, tt, "批准")
	if err := tt.Click("批准"); err != nil {
		t.Fatal(err)
	}
	waitText(t, tt, "查过了。", "批准了 recall")
	waitGone(t, tt, "recall 等你批准")
	untracked(t, tt)
}

// A message the owner sends while a run goes waits for it, then joins the
// conversation once the run takes it.
func TestTheConversationTakesMessagesWhileARunGoes(t *testing.T) {
	gate := make(chan struct{})
	var once sync.Once
	release := func() { once.Do(func() { close(gate) }) }
	provider := &fakeOpenAI{
		replies: []string{toolCallChunk("look", "shell", map[string]any{"command": "true"}), textReply("好，颜色也改了。")},
		gates:   map[int]chan struct{}{0: gate},
	}
	_, tt, _ := conversationWindow(t, provider, func(t *testing.T, url string) *config.Config { return writeTestConfig(t, url, "", briefingOff) })
	// Released before the server closes, which waits for the request held.
	t.Cleanup(release)
	say(t, tt, "改按钮")
	waitExactText(t, tt, "停止")
	say(t, tt, "顺便改颜色")
	waitText(t, tt, "排队中：顺便改颜色")
	release()
	waitText(t, tt, "好，颜色也改了。")
	waitGone(t, tt, "排队中：顺便改颜色")
	if !tt.HasExactText("顺便改颜色") {
		t.Fatalf("the window shows %q", tt.Texts())
	}
	untracked(t, tt)
}

// Stop ends the run at work, which then shows as failed with why.
func TestTheConversationStopsARun(t *testing.T) {
	gate := make(chan struct{})
	provider := &fakeOpenAI{replies: []string{textReply("不会到这里")}, gates: map[int]chan struct{}{0: gate}}
	c, tt, thread := conversationWindow(t, provider, func(t *testing.T, url string) *config.Config { return writeTestConfig(t, url, "", briefingOff) })
	// Released before the server closes, which waits for the request held.
	t.Cleanup(func() { close(gate) })
	say(t, tt, "跑一个很久的任务")
	waitExactText(t, tt, "停止")
	deadline := time.Now().Add(10 * time.Second)
	for provider.requestCount() == 0 && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	if err := tt.Click("停止"); err != nil {
		t.Fatal(err)
	}
	waitText(t, tt, "失败：")
	waitGone(t, tt, "在跑")
	latest, err := c.store.LoadLatestRunForSession(context.Background(), thread)
	if err != nil || latest.Status != "failed" {
		t.Fatalf("run = %+v, %v", latest, err)
	}
	untracked(t, tt)
}
