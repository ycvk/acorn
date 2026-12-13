package acorn

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ycvk/acorn/acorntest"
	"github.com/ycvk/acorn/api"
	"github.com/ycvk/acorn/core"
)

// sameDir reports whether got names dir, through its symbolic links or not.
func sameDir(t *testing.T, got, dir string) bool {
	t.Helper()
	real, err := filepath.EvalSymlinks(dir)
	if err != nil {
		t.Fatal(err)
	}
	return got == dir || got == real
}

// Each thread runs its commands and resolves its relative paths in the
// directory it was created with, lists only its own jobs, and a write outside
// its directory waits for the owner.
func TestThreadsWorkInTheirOwnDirectories(t *testing.T) {
	ctx := context.Background()
	provider := acorntest.NewModel()
	c := openKernel(t, serveModel(t, provider, ""), core.ApprovalRules{})
	defer closeKernel(t, c)
	dirA, dirB, elsewhere := t.TempDir(), t.TempDir(), t.TempDir()
	if _, err := c.Services().Threads.CreateThread(ctx, "missing", filepath.Join(dirA, "missing"), ""); !errors.Is(err, api.ErrInvalidRequest) {
		t.Fatalf("a thread in a missing directory: %v", err)
	}
	if _, err := c.Services().Threads.CreateThread(ctx, "relative", "repo", ""); !errors.Is(err, api.ErrInvalidRequest) {
		t.Fatalf("a thread in a relative directory: %v", err)
	}
	a, err := c.Services().Threads.CreateThread(ctx, "A", dirA, "")
	if err != nil || a.WorkDir != dirA {
		t.Fatalf("thread A = %+v, %v", a, err)
	}
	b, err := c.Services().Threads.CreateThread(ctx, "B", dirB, "")
	if err != nil {
		t.Fatal(err)
	}

	provider.Add(
		acorntest.Call("a_pwd", "shell", map[string]any{"command": "pwd"}),
		acorntest.Call("a_write", "files", map[string]any{"action": "write", "path": "notes/a.md", "content": "甲"}),
		acorntest.Call("a_job", "shell", map[string]any{"command": "sleep 30", "wait_seconds": 0}),
		acorntest.Answer("A 好了"),
	)
	runA := sendOwner(t, c, a.ID, "在 A 里干活")
	waitRun(t, c, runA.ID, "completed")
	var pwd struct {
		Output string `json:"output"`
	}
	decodeJSON(t, toolResult(t, provider.Request(1), "a_pwd"), &pwd)
	if !sameDir(t, strings.TrimSpace(pwd.Output), dirA) {
		t.Fatalf("pwd in thread A = %q, want %s", pwd.Output, dirA)
	}
	if data, err := os.ReadFile(filepath.Join(dirA, "notes", "a.md")); err != nil || string(data) != "甲" {
		t.Fatalf("thread A's relative write = %q, %v", data, err)
	}

	provider.Add(
		acorntest.Call("b_pwd", "shell", map[string]any{"command": "pwd"}),
		acorntest.Call("b_read", "files", map[string]any{"action": "read", "path": "notes/a.md"}),
		acorntest.Call("b_jobs", "job", map[string]any{"action": "list"}),
		acorntest.Call("b_outside", "files", map[string]any{"action": "write", "path": filepath.Join(elsewhere, "b.md"), "content": "乙"}),
	)
	before := len(provider.Requests())
	runB := sendOwner(t, c, b.ID, "在 B 里干活")
	waitRun(t, c, runB.ID, "interrupted")
	decodeJSON(t, toolResult(t, provider.Request(before+1), "b_pwd"), &pwd)
	if !sameDir(t, strings.TrimSpace(pwd.Output), dirB) {
		t.Fatalf("pwd in thread B = %q, want %s", pwd.Output, dirB)
	}
	if read := toolResult(t, provider.Request(before+2), "b_read"); !strings.Contains(read, "no such file") {
		t.Fatalf("thread B read thread A's relative file: %s", read)
	}
	var listed struct {
		Jobs []struct {
			Command string `json:"command"`
		} `json:"jobs"`
	}
	decodeJSON(t, toolResult(t, provider.Request(before+3), "b_jobs"), &listed)
	if len(listed.Jobs) != 1 || listed.Jobs[0].Command != "pwd" {
		t.Fatalf("thread B's jobs = %+v, want only its own pwd", listed.Jobs)
	}
	actions, err := c.Services().PendingAction.List(ctx, 10)
	if err != nil || len(actions) != 1 || actions[0].ThreadID != b.ID || actions[0].ToolName != "files" {
		t.Fatalf("pending actions = %+v, %v", actions, err)
	}
	if detail, err := c.Services().PendingAction.Get(ctx, actions[0].ActionID); err != nil || detail.Reason != "这个文件在线程的工作目录之外" {
		t.Fatalf("pending action = %+v, %v", detail, err)
	}
	if _, err := os.Stat(filepath.Join(elsewhere, "b.md")); !os.IsNotExist(err) {
		t.Fatalf("the write outside ran before approval: %v", err)
	}
}
