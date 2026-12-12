// Package coding keeps the git side of coding threads: the repository a
// thread opens, the worktree it may get, and its changes since it began.
package coding

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
)

// ErrNotRepository means a directory is not in a git repository, and
// ErrNoCommit that its repository has no commit a thread could start from.
var (
	ErrNotRepository = errors.New("not a git repository")
	ErrNoCommit      = errors.New("the repository has no commit")
)

// Repo is a git repository as a thread opens it: its top directory, the
// commit HEAD names and the branch checked out, empty when HEAD is detached.
type Repo struct {
	Top    string
	Head   string
	Branch string
}

// Inspect reads the repository that dir is in.
func Inspect(ctx context.Context, dir string) (Repo, error) {
	if !filepath.IsAbs(dir) {
		return Repo{}, fmt.Errorf("the repository path must be absolute: %q", dir)
	}
	if info, err := os.Stat(dir); err != nil {
		return Repo{}, err
	} else if !info.IsDir() {
		return Repo{}, fmt.Errorf("%s is not a directory", dir)
	}
	top, err := git(ctx, dir, "rev-parse", "--show-toplevel")
	if err != nil {
		return Repo{}, fmt.Errorf("%s: %w", dir, ErrNotRepository)
	}
	top = strings.TrimSpace(top)
	head, err := git(ctx, top, "rev-parse", "--verify", "HEAD")
	if err != nil {
		return Repo{}, fmt.Errorf("%s: %w: %w", top, ErrNoCommit, err)
	}
	branch, err := git(ctx, top, "branch", "--show-current")
	if err != nil {
		return Repo{}, err
	}
	return Repo{Top: top, Head: strings.TrimSpace(head), Branch: strings.TrimSpace(branch)}, nil
}

// ShortID is the part of a thread's id that names its branch and worktree:
// eight hex digits of its hash, as thread ids share their start.
func ShortID(threadID string) string {
	sum := sha256.Sum256([]byte(threadID))
	return hex.EncodeToString(sum[:4])
}

// Branch is the branch a thread's worktree is made on.
func Branch(threadID string) string {
	return "oak/" + ShortID(threadID)
}

// WorktreeDir is where a thread's worktree of repo goes under root: a
// directory per repository, named for it and the hash of its path, and one
// per thread in it.
func WorktreeDir(root, repo, threadID string) string {
	sum := sha256.Sum256([]byte(repo))
	return filepath.Join(root, filepath.Base(repo)+"-"+hex.EncodeToString(sum[:4]), ShortID(threadID))
}

// AddWorktree makes a worktree of repo in dir on a new branch from base.
func AddWorktree(ctx context.Context, repo, dir, branch, base string) error {
	if err := os.MkdirAll(filepath.Dir(dir), 0o755); err != nil {
		return err
	}
	_, err := git(ctx, repo, "worktree", "add", "-b", branch, dir, base)
	return err
}

// RemoveWorktree removes a worktree with what is in it, committed or not;
// its branch stays.
func RemoveWorktree(ctx context.Context, repo, dir string) error {
	_, err := git(ctx, repo, "worktree", "remove", "--force", dir)
	return err
}

// DeleteBranch deletes a branch of repo.
func DeleteBranch(ctx context.Context, repo, branch string) error {
	_, err := git(ctx, repo, "branch", "-D", branch)
	return err
}

// git runs git in dir and returns what it printed; a failure carries what
// git said.
func git(ctx context.Context, dir string, args ...string) (string, error) {
	cmd := exec.CommandContext(ctx, "git", append([]string{"-C", dir}, args...)...)
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	if err := cmd.Run(); err != nil {
		return "", fmt.Errorf("git %s: %w: %s", strings.Join(args, " "), err, strings.TrimSpace(stderr.String()))
	}
	return stdout.String(), nil
}
