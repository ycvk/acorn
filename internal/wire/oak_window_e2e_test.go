package wire

import (
	"context"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"

	"github.com/ycvk/acorn/acorntest"
	oakui "github.com/ycvk/acorn/internal/oak/ui"
)

// waitText runs frames of tt until it shows each of texts, which the
// window's services read off the main thread.
func waitText(t *testing.T, tt *ui.Tester, texts ...string) {
	t.Helper()
	waitTextWithin(t, tt, 10*time.Second, texts...)
}

// waitTextWithin runs frames of tt until it shows every text, for at most d.
func waitTextWithin(t *testing.T, tt *ui.Tester, d time.Duration, texts ...string) {
	t.Helper()
	deadline := time.Now().Add(d)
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
	server := httptest.NewServer(newModel())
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
	tt := ui.NewTester(oakui.NewApp(c.Services(), oakui.Desktop{}).View, 1000, 700)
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
	provider := newModel(acorntest.Answer("第一次的回复"), streamedReply("第二次", "的回复"))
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
	tt := ui.NewTester(oakui.NewApp(c.Services(), oakui.Desktop{}).View, 1000, 700)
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

// waitGone runs frames of tt until it no longer shows text.
func waitGone(t *testing.T, tt *ui.Tester, text string) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for tt.HasText(text) {
		if time.Now().After(deadline) {
			t.Fatalf("the window still shows %q", text)
		}
		time.Sleep(5 * time.Millisecond)
		tt.Frame()
	}
}

// The owner starts a thread from the window in a repository they choose:
// the list groups it under the repository's name, it runs in a worktree of
// its own, and deleting it takes it and its worktree away. A directory that
// is no repository is refused as it is chosen, with what to do.
func TestTheWindowStartsAndDeletesThreads(t *testing.T) {
	ctx := context.Background()
	repo := acorntest.NewGitRepo(t)
	provider := newModel(acorntest.Answer("我先看看登录页。"))
	server := httptest.NewServer(provider)
	defer server.Close()
	c, err := NewContainer(ctx, writeTestConfig(t, server.URL, "", briefingOff), Options{})
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	if _, err := c.threads.CreateThread(ctx, "闲聊", ""); err != nil {
		t.Fatal(err)
	}
	chosen := t.TempDir()
	var confirmed []string
	desktop := oakui.Desktop{
		ChooseDirectory: func() (string, error) { return chosen, nil },
		Confirm: func(message, detail, action string) (bool, error) {
			confirmed = append(confirmed, message+" "+detail)
			return true, nil
		},
	}
	tt := ui.NewTester(oakui.NewApp(c.Services(), desktop).View, 1000, 700)
	t.Cleanup(tt.Close)
	waitText(t, tt, "其他", "闲聊")

	for _, step := range []func() error{
		func() error { return tt.Click("新建线程") },
		func() error { return tt.Click("选择仓库…") },
	} {
		if err := step(); err != nil {
			t.Fatal(err)
		}
	}
	waitText(t, tt, chosen+" 不在 git 仓库里，换一个仓库里的目录", "还没有选仓库")
	if err := tt.Focus("第一条消息"); err != nil {
		t.Fatal(err)
	}
	tt.Type("把登录按钮居中")

	chosen = repo
	if err := tt.Click("选择仓库…"); err != nil {
		t.Fatal(err)
	}
	waitText(t, tt, repo+"（main）")
	waitGone(t, tt, "不在 git 仓库里")
	if err := tt.Click("开始"); err != nil {
		t.Fatal(err)
	}
	waitText(t, tt, "notes-app", "我先看看登录页。")
	threads, err := c.coding.Threads(ctx)
	if err != nil || len(threads) != 1 || threads[0].Mode != "worktree" {
		t.Fatalf("coding threads = %+v, %v", threads, err)
	}
	worktree := threads[0].WorkDir
	if _, err := os.Stat(worktree); err != nil {
		t.Fatal(err)
	}
	if err := tt.RightClick("把登录按钮居中"); err != nil {
		t.Fatal(err)
	}
	if err := tt.ChooseMenuItem("删除线程"); err != nil {
		t.Fatalf("menu %q: %v", tt.Menu(), err)
	}
	waitGone(t, tt, "把登录按钮居中")
	if len(confirmed) != 1 || !strings.Contains(confirmed[0], "删除线程「把登录按钮居中」？") || !strings.Contains(confirmed[0], worktree) {
		t.Fatalf("confirmations = %q", confirmed)
	}
	if _, err := os.Stat(worktree); !os.IsNotExist(err) {
		t.Fatalf("the worktree is still there: %v", err)
	}
	if !tt.HasText("闲聊") || tt.HasText("notes-app") {
		t.Fatalf("the list shows %q", tt.Texts())
	}
	if u := tt.Untracked(); len(u) > 0 {
		t.Fatalf("untracked reads: %v", u)
	}
}

// A notification the owner clicks shows its thread, before the window is
// made as after.
func TestTheWindowShowsTheThreadOfANotification(t *testing.T) {
	ctx := context.Background()
	provider := newModel(acorntest.Answer("构建好了。"), acorntest.Answer("测试也过了。"))
	server := httptest.NewServer(provider)
	defer server.Close()
	c, err := NewContainer(ctx, writeTestConfig(t, server.URL, "", briefingOff), Options{})
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	var threads []string
	for _, input := range []string{"跑构建", "跑测试"} {
		thread, err := c.threads.CreateThread(ctx, input, "")
		if err != nil {
			t.Fatal(err)
		}
		run, err := startOwnerRun(ctx, c, thread.ID, input)
		if err != nil {
			t.Fatal(err)
		}
		waitRunStatus(t, c, run.ID, "completed")
		threads = append(threads, thread.ID)
	}
	app := oakui.NewApp(c.Services(), oakui.Desktop{})
	app.ShowThread(threads[0])
	tt := ui.NewTester(app.View, 1000, 700)
	t.Cleanup(tt.Close)
	waitText(t, tt, "构建好了。")
	app.ShowThread(threads[1])
	waitText(t, tt, "测试也过了。")
	waitGone(t, tt, "构建好了。")
}
