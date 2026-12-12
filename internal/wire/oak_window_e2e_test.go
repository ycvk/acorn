package wire

import (
	"context"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"

	oakui "github.com/ycvk/acorn/internal/oak/ui"
)

// waitText runs frames of tt until it shows each of texts, which the
// window's services read off the main thread.
func waitText(t *testing.T, tt *ui.Tester, texts ...string) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for _, text := range texts {
		for !tt.HasText(text) {
			if time.Now().After(deadline) {
				t.Fatalf("the window never showed %q; it shows %q", text, tt.Texts())
			}
			time.Sleep(5 * time.Millisecond)
			tt.Frame()
		}
	}
}

// Oak's window lists the threads there are.
func TestTheWindowListsTheThreads(t *testing.T) {
	ctx := context.Background()
	server := httptest.NewServer(&fakeOpenAI{})
	defer server.Close()
	c, err := NewContainer(ctx, writeTestConfig(t, server.URL, "", briefingOff), Options{})
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	for _, title := range []string{"修登录页的样式", "给导出加进度条"} {
		if _, err := c.threads.CreateThread(ctx, title, ""); err != nil {
			t.Fatal(err)
		}
	}
	tt := ui.NewTester(oakui.Main(c.Services()), 1000, 700)
	t.Cleanup(tt.Close)
	waitText(t, tt, "修登录页的样式", "给导出加进度条")
	if u := tt.Untracked(); len(u) > 0 {
		t.Fatalf("untracked reads: %v", u)
	}
}

// A thread chosen in the window shows its conversation, and follows a run
// the owner starts in it to its reply.
func TestTheWindowFollowsAChosenThread(t *testing.T) {
	ctx := context.Background()
	provider := &fakeOpenAI{replies: []string{textReply("第一次的回复"), streamedReply("第二次", "的回复")}}
	server := httptest.NewServer(provider)
	defer server.Close()
	c, err := NewContainer(ctx, writeTestConfig(t, server.URL, "", briefingOff), Options{})
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	thread, err := c.threads.CreateThread(ctx, "改登录页", "")
	if err != nil {
		t.Fatal(err)
	}
	first, err := startOwnerRun(ctx, c, thread.ID, "先看看登录页")
	if err != nil {
		t.Fatal(err)
	}
	waitRunStatus(t, c, first.ID, "completed")
	tt := ui.NewTester(oakui.Main(c.Services()), 1000, 700)
	t.Cleanup(tt.Close)
	waitText(t, tt, "改登录页")
	if err := tt.Click("改登录页"); err != nil {
		t.Fatal(err)
	}
	waitText(t, tt, "先看看登录页", "第一次的回复")
	if _, err := startOwnerRun(ctx, c, thread.ID, "再改改按钮"); err != nil {
		t.Fatal(err)
	}
	waitText(t, tt, "再改改按钮", "第二次的回复")
	if u := tt.Untracked(); len(u) > 0 {
		t.Fatalf("untracked reads: %v", u)
	}
}
