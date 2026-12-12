package wire

import (
	"context"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ycvk/acorn/acorntest"
	oakapi "github.com/ycvk/acorn/internal/oak/api"
)

// Oak's first version, end to end with the scripted model: in a coding
// thread of a repository whose remote is a local bare repository, the agent
// edits a file in the thread's worktree, commits it and pushes; the push
// waits for the owner's approval and lands once approved. A later run cut
// off by Oak quitting is carried on by a new run once Oak opens again.
func TestOakCodingThreadPushesAfterApprovalAndContinuesAfterRestart(t *testing.T) {
	ctx := context.Background()
	repo := acorntest.NewGitRepo(t)
	remote := filepath.Join(t.TempDir(), "notes-app.git")
	acorntest.Git(t, filepath.Dir(remote), "init", "-q", "--bare", remote)
	acorntest.Git(t, repo, "remote", "add", "origin", remote)
	acorntest.Git(t, repo, "push", "-q", "origin", "main")

	provider := newModel(
		acorntest.Call("edit", "files", map[string]any{"action": "write", "path": "login.css", "content": "button { margin: 0 auto; }\n"}),
		acorntest.Call("commit", "shell", map[string]any{"command": "git add login.css && git commit -q -m 'Center the login button'"}),
		acorntest.Call("push", "shell", map[string]any{"command": "git push -q origin HEAD"}),
		acorntest.Answer("改好并推送了。"),
	)
	server := httptest.NewServer(provider)
	defer server.Close()
	cfg := writeTestConfig(t, server.URL, "", briefingOff)
	c, err := NewContainer(ctx, cfg, Options{})
	if err != nil {
		t.Fatal(err)
	}
	opened, err := c.coding.OpenThread(ctx, oakapi.OpenThreadRequest{Repo: repo, Title: "登录按钮居中"})
	if err != nil {
		_ = c.Close()
		t.Fatal(err)
	}
	thread, worktree := opened.Thread.ID, opened.Thread.WorkDir
	run, err := startOwnerRun(ctx, c, thread, "把登录按钮居中，提交并推送")
	if err != nil {
		_ = c.Close()
		t.Fatal(err)
	}
	waitRunStatus(t, c, run.ID, "interrupted")
	actions, err := c.pendingAction.List(ctx, 10)
	if err != nil || len(actions) != 1 || actions[0].ToolName != "shell" || !strings.Contains(actions[0].ToolSummary, "git push") {
		_ = c.Close()
		t.Fatalf("pending actions = %+v, %v", actions, err)
	}
	if _, err := os.Stat(filepath.Join(repo, "login.css")); !os.IsNotExist(err) {
		_ = c.Close()
		t.Fatalf("the edit reached the repository's own checkout: %v", err)
	}
	if out := acorntest.Git(t, worktree, "log", "-1", "--format=%s"); out != "Center the login button" {
		_ = c.Close()
		t.Fatalf("the worktree's last commit = %q", out)
	}
	if out := acorntest.Git(t, remote, "branch", "--list", opened.Branch); out != "" {
		_ = c.Close()
		t.Fatalf("the branch reached the remote before approval: %q", out)
	}
	decide(t, c, actions[0].ActionID, "accept")
	waitRunStatus(t, c, run.ID, "completed")
	if out := acorntest.Git(t, remote, "log", "-1", "--format=%s", opened.Branch); out != "Center the login button" {
		t.Fatalf("the remote's %s = %q", opened.Branch, out)
	}

	provider.Add(sleepCall("check"))
	cut, err := startOwnerRun(ctx, c, thread, "再跑一遍检查")
	if err != nil {
		_ = c.Close()
		t.Fatal(err)
	}
	cutWhileInShell(t, c, thread)
	provider.Add(acorntest.Call("status", "shell", map[string]any{"command": "git status --short"}), acorntest.Answer("检查跑完了，工作树干净。"))
	reopened := reopen(t, cfg)
	defer reopened.Close()
	continued := waitNewRun(t, reopened, thread, cut.ID)
	messages, err := reopened.threads.ListMessages(ctx, thread, 20)
	if err != nil {
		t.Fatal(err)
	}
	last := messages[len(messages)-1]
	if last.RunID != continued.RunID || last.Content.Text != "检查跑完了，工作树干净。" {
		t.Fatalf("last message = %+v", last)
	}
}
