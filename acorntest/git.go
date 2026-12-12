package acorntest

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// Git runs git in dir and returns its trimmed output.
func Git(t testing.TB, dir string, args ...string) string {
	t.Helper()
	out, err := exec.CommandContext(t.Context(), "git", append([]string{"-C", dir}, args...)...).CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

// NewGitRepo is a repository with one commit on main, made with fixed names
// and dates so its commits are the same in every run, and kept from the
// user's git configuration.
func NewGitRepo(t testing.TB) string {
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
	Git(t, repo, "init", "-q", "-b", "main")
	if err := os.WriteFile(filepath.Join(repo, "README.md"), []byte("# notes\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(repo, "old.txt"), []byte("old\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	Git(t, repo, "add", "-A")
	Git(t, repo, "commit", "-q", "-m", "start")
	return repo
}
