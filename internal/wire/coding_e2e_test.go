package wire

import (
	"context"
	"errors"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ycvk/acorn/acorntest"
	"github.com/ycvk/acorn/api"
	oakapi "github.com/ycvk/acorn/internal/oak/api"
	"github.com/ycvk/acorn/internal/oak/coding"
	"github.com/ycvk/acorn/internal/oak/domain"
)

// A coding thread works in a worktree on a branch of its own: the agent's
// commands run there, its changes are listed against the commit it started
// from, and deleting the thread takes the worktree away and leaves the branch.
// A thread in the checkout makes no directory.
func TestCodingThreadsWorkInTheirWorktree(t *testing.T) {
	ctx := context.Background()
	provider := newModel()
	server := httptest.NewServer(provider)
	defer server.Close()
	cfg := writeTestConfig(t, server.URL, "", briefingOff)
	c, err := NewContainer(ctx, cfg, Options{})
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	repo := acorntest.NewGitRepo(t)
	base := acorntest.Git(t, repo, "rev-parse", "HEAD")
	coded := c.Services().Coding

	if _, err := coded.OpenThread(ctx, oakapi.OpenThreadRequest{Repo: t.TempDir()}); !errors.Is(err, api.ErrInvalidRequest) || !errors.Is(err, coding.ErrNotRepository) {
		t.Fatalf("a directory that is not a repository: %v", err)
	}
	opened, err := coded.OpenThread(ctx, oakapi.OpenThreadRequest{Repo: filepath.Join(repo)})
	if err != nil {
		t.Fatal(err)
	}
	work := opened.Thread.WorkDir
	if opened.Mode != domain.CodingWorktree || opened.BaseCommit != base || opened.Branch != coding.Branch(opened.Thread.ID) || opened.Thread.Title != "notes-app" || !strings.HasPrefix(work, filepath.Join(cfg.Runtime.StorageDir, "worktrees")) {
		t.Fatalf("opened = %+v", opened)
	}
	if got := acorntest.Git(t, work, "branch", "--show-current"); got != opened.Branch {
		t.Fatalf("the worktree is on %s", got)
	}

	provider.Add(
		acorntest.Call("pwd", "shell", map[string]any{"command": "pwd"}),
		acorntest.Call("edit", "shell", map[string]any{"command": "printf 'more\\n' >> README.md && git commit -qam 'readme' && printf 'draft\\n' > draft.md && git rm -q old.txt"}),
		acorntest.Answer("改好了"),
	)
	run, err := startOwnerRun(ctx, c, opened.Thread.ID, "改一下 README")
	if err != nil {
		t.Fatal(err)
	}
	waitRunStatus(t, c, run.ID, "completed")
	var pwd struct {
		Output string `json:"output"`
	}
	decodeJSON(t, toolResult(t, provider.Request(1), "pwd"), &pwd)
	if !sameDir(t, strings.TrimSpace(pwd.Output), work) {
		t.Fatalf("pwd = %q, want %s", pwd.Output, work)
	}
	if text := acorntest.Text(provider.Request(0)); !strings.Contains(text, "[Coding thread]\nRepository: "+opened.Repo+"\nWorking directory: "+work+", a worktree of the repository\nBranch: "+opened.Branch+"\nStarted from commit: "+base) {
		t.Fatalf("the run was not told of its repository:\n%s", text)
	}
	changes, err := coded.Changes(ctx, opened.Thread.ID)
	if err != nil {
		t.Fatal(err)
	}
	want := []coding.Change{
		{Path: "README.md", Status: coding.Modified, Added: 1},
		{Path: "draft.md", Status: coding.Untracked, Added: 1},
		{Path: "old.txt", Status: coding.Deleted, Deleted: 1},
	}
	if len(changes) != len(want) {
		t.Fatalf("changes = %+v", changes)
	}
	for i := range want {
		if changes[i] != want[i] {
			t.Fatalf("changes = %+v, want %+v", changes, want)
		}
	}
	diff, err := coded.FileDiff(ctx, opened.Thread.ID, "README.md")
	if err != nil || diff.Old != "# notes\n" || diff.New != "# notes\nmore\n" {
		t.Fatalf("diff = %+v, %v", diff, err)
	}
	if acorntest.Git(t, repo, "branch", "--show-current") != "main" || acorntest.Git(t, repo, "status", "--porcelain") != "" {
		t.Fatal("the repository's own checkout changed")
	}

	if err := coded.DeleteThread(ctx, opened.Thread.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(work); !os.IsNotExist(err) {
		t.Fatalf("the worktree is still there: %v", err)
	}
	if got := acorntest.Git(t, repo, "log", "--format=%s", "-1", opened.Branch); got != "readme" {
		t.Fatalf("the branch lost its commit: %q", got)
	}
	if _, err := coded.Thread(ctx, opened.Thread.ID); !errors.Is(err, domain.ErrCodingThreadNotFound) {
		t.Fatalf("the coding thread after delete: %v", err)
	}

	worktrees := filepath.Join(cfg.Runtime.StorageDir, "worktrees")
	before, _ := os.ReadDir(worktrees)
	here, err := coded.OpenThread(ctx, oakapi.OpenThreadRequest{Repo: repo, Here: true, Title: "就地"})
	if err != nil {
		t.Fatal(err)
	}
	if here.Mode != domain.CodingCheckout || here.Branch != "main" || !sameDir(t, here.Thread.WorkDir, repo) || here.Thread.Title != "就地" {
		t.Fatalf("checkout thread = %+v", here)
	}
	if after, _ := os.ReadDir(worktrees); len(after) != len(before) {
		t.Fatalf("a checkout thread made a directory: %v then %v", before, after)
	}
}

// acorn run --repo opens a coding thread and runs the task there as the
// owner's first message in it.
func TestRunOnceRunsInAnOpenedThread(t *testing.T) {
	ctx := context.Background()
	repo := acorntest.NewGitRepo(t)
	provider := newModel(acorntest.Answer("看过了。"))
	server := httptest.NewServer(provider)
	defer server.Close()
	c, err := NewContainer(ctx, writeTestConfig(t, server.URL, "", briefingOff), Options{})
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	opened, err := c.coding.OpenThread(ctx, oakapi.OpenThreadRequest{Repo: repo})
	if err != nil {
		t.Fatal(err)
	}
	result, err := c.RunOnce(ctx, opened.Thread.ID, "看看 README")
	if err != nil || result.Status != "succeeded" || result.Output != "看过了。" {
		t.Fatalf("run = %+v, %v", result, err)
	}
	messages, err := c.store.ListSessionMessages(ctx, opened.Thread.ID, 10)
	if err != nil || len(messages) != 2 || messages[0].Content != "看看 README" || messages[0].RunID != result.RunID {
		t.Fatalf("messages = %+v, %v", messages, err)
	}
}
