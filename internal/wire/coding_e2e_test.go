package wire

import (
	"context"
	"errors"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ycvk/acorn/internal/api"
	oakapi "github.com/ycvk/acorn/internal/oak/api"
	"github.com/ycvk/acorn/internal/oak/coding"
	"github.com/ycvk/acorn/internal/oak/domain"
)

// git runs git in dir for a test.
func git(t *testing.T, dir string, args ...string) string {
	t.Helper()
	out, err := exec.Command("git", append([]string{"-C", dir}, args...)...).CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

// newGitRepo is a repository with one commit on main, made with fixed names
// and dates so its commits are the same in every run, and kept from the
// user's git configuration.
func newGitRepo(t *testing.T) string {
	t.Helper()
	for name, value := range map[string]string{
		"GIT_CONFIG_NOSYSTEM": "1", "GIT_CONFIG_GLOBAL": os.DevNull,
		"GIT_AUTHOR_NAME": "Owner", "GIT_AUTHOR_EMAIL": "owner@example.com", "GIT_AUTHOR_DATE": "2026-12-01T09:00:00Z",
		"GIT_COMMITTER_NAME": "Owner", "GIT_COMMITTER_EMAIL": "owner@example.com", "GIT_COMMITTER_DATE": "2026-12-01T09:00:00Z",
	} {
		t.Setenv(name, value)
	}
	repo := filepath.Join(t.TempDir(), "notes-app")
	if err := os.MkdirAll(repo, 0o755); err != nil {
		t.Fatal(err)
	}
	git(t, repo, "init", "-q", "-b", "main")
	if err := os.WriteFile(filepath.Join(repo, "README.md"), []byte("# notes\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(repo, "old.txt"), []byte("old\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	git(t, repo, "add", "-A")
	git(t, repo, "commit", "-q", "-m", "start")
	return repo
}

// A coding thread works in a worktree on a branch of its own: the agent's
// commands run there, its changes are listed against the commit it started
// from, and deleting the thread takes the worktree away and leaves the branch.
// A thread in the checkout makes no directory.
func TestCodingThreadsWorkInTheirWorktree(t *testing.T) {
	ctx := context.Background()
	provider := &fakeOpenAI{}
	server := httptest.NewServer(provider)
	defer server.Close()
	cfg := writeTestConfig(t, server.URL, "", briefingOff)
	c, err := NewContainer(ctx, cfg, Options{})
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	repo := newGitRepo(t)
	base := git(t, repo, "rev-parse", "HEAD")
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
	if got := git(t, work, "branch", "--show-current"); got != opened.Branch {
		t.Fatalf("the worktree is on %s", got)
	}

	provider.add(
		toolCallChunk("pwd", "shell", map[string]any{"command": "pwd"}),
		toolCallChunk("edit", "shell", map[string]any{"command": "printf 'more\\n' >> README.md && git commit -qam 'readme' && printf 'draft\\n' > draft.md && git rm -q old.txt"}),
		textReply("改好了"),
	)
	run, err := startOwnerRun(ctx, c, opened.Thread.ID, "改一下 README")
	if err != nil {
		t.Fatal(err)
	}
	waitRunStatus(t, c, run.ID, "completed")
	var pwd struct {
		Output string `json:"output"`
	}
	decodeJSON(t, toolResult(t, provider.request(1), "pwd"), &pwd)
	if !sameDir(t, strings.TrimSpace(pwd.Output), work) {
		t.Fatalf("pwd = %q, want %s", pwd.Output, work)
	}
	if text := requestText(provider.request(0)); !strings.Contains(text, "[Coding thread]\nRepository: "+opened.Repo+"\nWorking directory: "+work+", a worktree of the repository\nBranch: "+opened.Branch+"\nStarted from commit: "+base) {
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
	if git(t, repo, "branch", "--show-current") != "main" || git(t, repo, "status", "--porcelain") != "" {
		t.Fatal("the repository's own checkout changed")
	}

	if err := coded.DeleteThread(ctx, opened.Thread.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(work); !os.IsNotExist(err) {
		t.Fatalf("the worktree is still there: %v", err)
	}
	if got := git(t, repo, "log", "--format=%s", "-1", opened.Branch); got != "readme" {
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
	repo := newGitRepo(t)
	provider := &fakeOpenAI{replies: []string{textReply("看过了。")}}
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
