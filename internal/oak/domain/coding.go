package domain

import (
	"context"
	"errors"
	"time"
)

// ErrCodingThreadNotFound means the thread is not a coding thread.
var ErrCodingThreadNotFound = errors.New("coding thread not found")

// Coding thread modes: a worktree of its own on a new branch, or the
// repository's checkout as it is.
const (
	CodingWorktree = "worktree"
	CodingCheckout = "checkout"
)

// CodingThread is a thread that works in a git repository: in WorkDir, a
// worktree of Repo on Branch made from BaseCommit, or Repo's own checkout.
// Changes are counted from BaseCommit.
type CodingThread struct {
	ThreadID   string
	Repo       string
	WorkDir    string
	Branch     string
	BaseCommit string
	Mode       string
	CreatedAt  time.Time
}

// CodingStore keeps the coding threads.
type CodingStore interface {
	// CreateCodingThread creates the thread, titled title and working in
	// thread.WorkDir, with what makes it a coding thread, at once.
	CreateCodingThread(ctx context.Context, thread CodingThread, title string) error
	// CodingThread reads one, failing with ErrCodingThreadNotFound for a
	// thread that is not one.
	CodingThread(ctx context.Context, threadID string) (CodingThread, error)
	CodingThreads(ctx context.Context) ([]CodingThread, error)
}
