package wire

import (
	"context"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"

	"github.com/ycvk/acorn/acorntest"
	oakapi "github.com/ycvk/acorn/internal/oak/api"
	oakui "github.com/ycvk/acorn/internal/oak/ui"
)

// A coding thread's diff tab lists the files that differ from the commit
// it began at once refreshed, and shows the one chosen in one column, or
// side by side, as it was and is, on request.
func TestTheDiffTabShowsTheChanges(t *testing.T) {
	ctx := context.Background()
	repo := acorntest.NewGitRepo(t)
	server := httptest.NewServer(newModel())
	defer server.Close()
	c, err := NewContainer(ctx, writeTestConfig(t, server.URL, "", briefingOff), Options{})
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	opened, err := c.coding.OpenThread(ctx, oakapi.OpenThreadRequest{Repo: repo, Title: "整理说明"})
	if err != nil {
		t.Fatal(err)
	}
	app := oakui.NewApp(c.Services(), oakui.Desktop{})
	app.ShowThread(opened.Thread.ID)
	tt := ui.NewTester(app.View, 1400, 900)
	t.Cleanup(tt.Close)
	waitText(t, tt, "差异", "终端", "没有改动")

	worktree := opened.Thread.WorkDir
	if err := os.WriteFile(filepath.Join(worktree, "README.md"), []byte("# notes app\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(worktree, "todo.md"), []byte("- 登录页\n- 导出\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := tt.Click("刷新"); err != nil {
		t.Fatal(err)
	}
	waitText(t, tt, "修改  README.md  +1 −1", "未跟踪  todo.md  +2 −0", "选一个文件看它的差异")
	if err := tt.Click("README.md"); err != nil {
		t.Fatal(err)
	}
	waitAccessValue(t, tt, "New text", "# notes app\n")
	if old, ok := tt.AccessNamed("Old text"); ok {
		t.Fatalf("the diff opens side by side: %+v", old)
	}
	if err := tt.Click("并排"); err != nil {
		t.Fatal(err)
	}
	for _, file := range []struct{ path, old, new string }{
		{"README.md", "# notes\n", "# notes app\n"},
		{"todo.md", "", "- 登录页\n- 导出\n"},
	} {
		if err := tt.Click(file.path); err != nil {
			t.Fatal(err)
		}
		waitAccessValue(t, tt, "Old text", file.old)
		waitAccessValue(t, tt, "New text", file.new)
	}
	untracked(t, tt)
}

// waitAccessValue runs frames of tt until the element named name, as
// assistive technology reads it, has value.
func waitAccessValue(t *testing.T, tt *ui.Tester, name, value string) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for {
		a, ok := tt.AccessNamed(name)
		if ok && a.Value == value {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("%s = %+v (%t), want %q", name, a, ok, value)
		}
		time.Sleep(5 * time.Millisecond)
		tt.Frame()
	}
}
