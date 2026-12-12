package api

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"time"

	kernel "github.com/ycvk/acorn/internal/api"
	"github.com/ycvk/acorn/internal/core"
	"github.com/ycvk/acorn/internal/oak/coding"
	"github.com/ycvk/acorn/internal/oak/domain"
)

// codingThreads is what the coding service needs of the kernel's threads.
type codingThreads interface {
	GetThread(ctx context.Context, threadID string) (*kernel.Thread, error)
	DeleteThread(ctx context.Context, threadID string) error
}

// CodingService opens and deletes coding threads and reads their changes.
// Worktrees go under worktrees.
type CodingService struct {
	threads   codingThreads
	store     domain.CodingStore
	worktrees string
	clock     func() time.Time
}

func NewCodingService(threads codingThreads, store domain.CodingStore, worktrees string, clock func() time.Time) (*CodingService, error) {
	if threads == nil || store == nil || clock == nil {
		return nil, errors.New("coding service: threads, store and clock are required")
	}
	if !filepath.IsAbs(worktrees) {
		return nil, fmt.Errorf("coding service: the worktrees directory must be absolute: %q", worktrees)
	}
	return &CodingService{threads: threads, store: store, worktrees: worktrees, clock: clock}, nil
}

// OpenThreadRequest opens a coding thread in the git repository Repo is in:
// in a worktree on a new branch, or, with Here, in the repository's checkout.
// An empty Title takes the repository's name.
type OpenThreadRequest struct {
	Repo  string
	Here  bool
	Title string
}

// CodingThread is a coding thread and its thread.
type CodingThread struct {
	Thread     kernel.Thread
	Repo       string
	Branch     string
	BaseCommit string
	Mode       string
}

// Repository reads the git repository dir is in, which a thread opened
// there starts from. A directory in none is refused with
// coding.ErrNotRepository, and a repository without a commit with
// coding.ErrNoCommit.
func (s *CodingService) Repository(ctx context.Context, dir string) (coding.Repo, error) {
	repo, err := coding.Inspect(ctx, strings.TrimSpace(dir))
	if err != nil {
		return coding.Repo{}, fmt.Errorf("%w: %w", kernel.ErrInvalidRequest, err)
	}
	return repo, nil
}

// OpenThread checks that Repo is in a git repository and starts from its
// HEAD: it makes the worktree and its branch, or takes the checkout, then
// creates the thread working there. A worktree made for a thread that could
// not be created is taken away with its branch.
func (s *CodingService) OpenThread(ctx context.Context, req OpenThreadRequest) (_ *CodingThread, err error) {
	repo, err := s.Repository(ctx, req.Repo)
	if err != nil {
		return nil, err
	}
	thread := domain.CodingThread{ThreadID: core.NewSessionID(), Repo: repo.Top, BaseCommit: repo.Head, CreatedAt: s.clock().UTC()}
	if req.Here {
		thread.Mode, thread.WorkDir, thread.Branch = domain.CodingCheckout, repo.Top, repo.Branch
	} else {
		thread.Mode = domain.CodingWorktree
		thread.WorkDir = coding.WorktreeDir(s.worktrees, repo.Top, thread.ThreadID)
		thread.Branch = coding.Branch(thread.ThreadID)
		if err := coding.AddWorktree(ctx, repo.Top, thread.WorkDir, thread.Branch, repo.Head); err != nil {
			return nil, fmt.Errorf("make the worktree: %w", err)
		}
		defer func() {
			if err != nil {
				err = errors.Join(err, coding.RemoveWorktree(context.WithoutCancel(ctx), repo.Top, thread.WorkDir), coding.DeleteBranch(context.WithoutCancel(ctx), repo.Top, thread.Branch))
			}
		}()
	}
	title := strings.TrimSpace(req.Title)
	if title == "" {
		title = filepath.Base(repo.Top)
	}
	if err := s.store.CreateCodingThread(ctx, thread, title); err != nil {
		return nil, err
	}
	created, err := s.threads.GetThread(ctx, thread.ThreadID)
	if err != nil {
		return nil, err
	}
	return &CodingThread{Thread: *created, Repo: thread.Repo, Branch: thread.Branch, BaseCommit: thread.BaseCommit, Mode: thread.Mode}, nil
}

// Thread reads what makes a thread a coding thread; a thread that is not one
// fails with domain.ErrCodingThreadNotFound.
func (s *CodingService) Thread(ctx context.Context, threadID string) (domain.CodingThread, error) {
	return s.store.CodingThread(ctx, threadID)
}

// Threads lists the coding threads.
func (s *CodingService) Threads(ctx context.Context) ([]domain.CodingThread, error) {
	return s.store.CodingThreads(ctx)
}

// DeleteThread deletes a thread as the kernel does, then the worktree of a
// coding thread that has one, with what was not committed in it; its branch
// stays. A worktree git cannot remove is named in the error.
func (s *CodingService) DeleteThread(ctx context.Context, threadID string) error {
	thread, err := s.store.CodingThread(ctx, threadID)
	coded := err == nil
	if err != nil && !errors.Is(err, domain.ErrCodingThreadNotFound) {
		return err
	}
	if err := s.threads.DeleteThread(ctx, threadID); err != nil {
		return err
	}
	if !coded || thread.Mode != domain.CodingWorktree {
		return nil
	}
	if err := coding.RemoveWorktree(ctx, thread.Repo, thread.WorkDir); err != nil {
		return fmt.Errorf("the thread is deleted, but its worktree %s is left: %w", thread.WorkDir, err)
	}
	return nil
}

// Changes lists what differs in a coding thread's working directory from
// the commit it began at.
func (s *CodingService) Changes(ctx context.Context, threadID string) ([]coding.Change, error) {
	thread, err := s.store.CodingThread(ctx, threadID)
	if err != nil {
		return nil, err
	}
	return coding.Changes(ctx, thread.WorkDir, thread.BaseCommit)
}

// FileDiff reads a file of a coding thread at the commit it began at and on
// disk.
func (s *CodingService) FileDiff(ctx context.Context, threadID, path string) (coding.FileDiff, error) {
	thread, err := s.store.CodingThread(ctx, threadID)
	if err != nil {
		return coding.FileDiff{}, err
	}
	return coding.Diff(ctx, thread.WorkDir, thread.BaseCommit, path)
}
