package coding

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// isolateGit keeps git away from the user's own configuration.
func isolateGit(t *testing.T) {
	t.Helper()
	t.Setenv("HOME", t.TempDir())
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	t.Setenv("GIT_AUTHOR_NAME", "Test")
	t.Setenv("GIT_AUTHOR_EMAIL", "test@example.com")
	t.Setenv("GIT_COMMITTER_NAME", "Test")
	t.Setenv("GIT_COMMITTER_EMAIL", "test@example.com")
}

func run(t *testing.T, dir string, args ...string) string {
	t.Helper()
	out, err := exec.Command("git", append([]string{"-C", dir}, args...)...).CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

func write(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

// newRepo is a repository with one commit on main.
func newRepo(t *testing.T) string {
	t.Helper()
	isolateGit(t)
	repo := t.TempDir()
	run(t, repo, "init", "-q", "-b", "main")
	write(t, filepath.Join(repo, "a.txt"), "one\ntwo\n")
	write(t, filepath.Join(repo, "b.txt"), "b\n")
	write(t, filepath.Join(repo, "c.txt"), "c\n")
	run(t, repo, "add", "-A")
	run(t, repo, "commit", "-q", "-m", "start")
	return repo
}

func TestInspectReadsTheRepositoryAPathIsIn(t *testing.T) {
	repo := newRepo(t)
	if err := os.Mkdir(filepath.Join(repo, "sub"), 0o755); err != nil {
		t.Fatal(err)
	}
	got, err := Inspect(t.Context(), filepath.Join(repo, "sub"))
	if err != nil {
		t.Fatal(err)
	}
	real, _ := filepath.EvalSymlinks(repo)
	if (got.Top != repo && got.Top != real) || got.Branch != "main" || got.Head != run(t, repo, "rev-parse", "HEAD") {
		t.Fatalf("repo = %+v", got)
	}
	if _, err := Inspect(t.Context(), t.TempDir()); !errors.Is(err, ErrNotRepository) {
		t.Fatalf("a plain directory: %v", err)
	}
	if _, err := Inspect(t.Context(), "relative"); err == nil {
		t.Fatal("a relative path was inspected")
	}
}

// A thread's worktree is made on a branch of its own; removing it leaves the
// branch and what was committed on it.
func TestWorktreesAreMadeOnTheirOwnBranchAndRemovedWithoutIt(t *testing.T) {
	repo := newRepo(t)
	head := run(t, repo, "rev-parse", "HEAD")
	dir := WorktreeDir(t.TempDir(), repo, "session_1797075471450783000")
	branch := Branch("session_1797075471450783000")
	if !strings.HasPrefix(branch, "oak/") || len(branch) != len("oak/")+8 || filepath.Base(dir) != ShortID("session_1797075471450783000") {
		t.Fatalf("branch %s, dir %s", branch, dir)
	}
	if err := AddWorktree(t.Context(), repo, dir, branch, head); err != nil {
		t.Fatal(err)
	}
	if got := run(t, dir, "branch", "--show-current"); got != branch {
		t.Fatalf("worktree branch = %s", got)
	}
	if run(t, repo, "branch", "--show-current") != "main" {
		t.Fatal("the repository's checkout moved")
	}
	write(t, filepath.Join(dir, "new.txt"), "new\n")
	run(t, dir, "add", "new.txt")
	run(t, dir, "commit", "-q", "-m", "work")
	write(t, filepath.Join(dir, "draft.txt"), "not committed\n")
	if err := RemoveWorktree(t.Context(), repo, dir); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(dir); !os.IsNotExist(err) {
		t.Fatalf("the worktree is still there: %v", err)
	}
	if got := run(t, repo, "log", "--format=%s", "-1", branch); got != "work" {
		t.Fatalf("the branch lost its commit: %s", got)
	}
}

// Changes count from the commit the thread began at: what was committed
// since, what was changed and not committed, and what git does not track.
func TestChangesListWhatWasCommittedChangedAndAdded(t *testing.T) {
	repo := newRepo(t)
	base := run(t, repo, "rev-parse", "HEAD")
	write(t, filepath.Join(repo, "a.txt"), "one\n2\nthree\n")
	run(t, repo, "commit", "-q", "-am", "edit a")
	write(t, filepath.Join(repo, "b.txt"), "b\nmore\n")
	if err := os.Remove(filepath.Join(repo, "c.txt")); err != nil {
		t.Fatal(err)
	}
	write(t, filepath.Join(repo, "docs", "d.md"), "# d\nlast line")
	write(t, filepath.Join(repo, "e.bin"), "\x00\x01\x02")
	write(t, filepath.Join(repo, ".gitignore"), "*.log\n")
	write(t, filepath.Join(repo, "skip.log"), "ignored\n")
	got, err := Changes(t.Context(), repo, base)
	if err != nil {
		t.Fatal(err)
	}
	want := []Change{
		{Path: ".gitignore", Status: Untracked, Added: 1},
		{Path: "a.txt", Status: Modified, Added: 2, Deleted: 1},
		{Path: "b.txt", Status: Modified, Added: 1},
		{Path: "c.txt", Status: Deleted, Deleted: 1},
		{Path: "docs/d.md", Status: Untracked, Added: 2},
		{Path: "e.bin", Status: Untracked, Binary: true},
	}
	if !slices.Equal(got, want) {
		t.Fatalf("changes =\n%+v\nwant\n%+v", got, want)
	}
}

func TestDiffReadsAFileAtTheStartAndOnDisk(t *testing.T) {
	repo := newRepo(t)
	base := run(t, repo, "rev-parse", "HEAD")
	write(t, filepath.Join(repo, "a.txt"), "one\nTWO\n")
	write(t, filepath.Join(repo, "n.txt"), "new\n")
	write(t, filepath.Join(repo, "big.txt"), strings.Repeat("x", MaxDiffBytes+1))
	write(t, filepath.Join(repo, "bin.dat"), "\x00x")
	if err := os.Remove(filepath.Join(repo, "c.txt")); err != nil {
		t.Fatal(err)
	}
	for path, want := range map[string]FileDiff{
		"a.txt":   {Path: "a.txt", Old: "one\ntwo\n", New: "one\nTWO\n"},
		"n.txt":   {Path: "n.txt", New: "new\n", OldMissing: true},
		"c.txt":   {Path: "c.txt", Old: "c\n", NewMissing: true},
		"big.txt": {Path: "big.txt", OldMissing: true, TooLarge: true},
		"bin.dat": {Path: "bin.dat", OldMissing: true, Binary: true},
	} {
		got, err := Diff(t.Context(), repo, base, path)
		if err != nil || got != want {
			t.Errorf("%s: diff = %+v, %v; want %+v", path, got, err, want)
		}
	}
	for _, path := range []string{"../outside.txt", "/etc/hosts", ""} {
		if _, err := Diff(t.Context(), repo, base, path); err == nil {
			t.Errorf("%q: a path outside the tree was read", path)
		}
	}
}
