package agent

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/ycvk/acorn/internal/oak/domain"
	"github.com/ycvk/acorn/internal/runtime"
)

// CodingReader reads what makes a thread a coding thread.
type CodingReader interface {
	CodingThread(ctx context.Context, threadID string) (domain.CodingThread, error)
}

// codingContext tells a run of a coding thread which repository, branch and
// commit it works from; other threads get nothing from it.
type codingContext struct {
	reader  CodingReader
	counter runtime.TokenCounter
}

func (s codingContext) Open(ctx context.Context, run runtime.ContextRun) (runtime.RunContext, int, error) {
	thread, err := s.reader.CodingThread(ctx, run.SessionID)
	if errors.Is(err, domain.ErrCodingThreadNotFound) {
		return runCoding(""), 0, nil
	}
	if err != nil {
		return nil, 0, err
	}
	text := codingText(thread)
	tokens, err := s.counter.CountText(ctx, text)
	if err != nil {
		return nil, 0, err
	}
	return runCoding(text), tokens, nil
}

// codingText is what a run of a coding thread is told of it.
func codingText(t domain.CodingThread) string {
	var b strings.Builder
	b.WriteString("[Coding thread]\n")
	fmt.Fprintf(&b, "Repository: %s\n", t.Repo)
	switch t.Mode {
	case domain.CodingWorktree:
		fmt.Fprintf(&b, "Working directory: %s, a worktree of the repository\n", t.WorkDir)
	default:
		fmt.Fprintf(&b, "Working directory: %s, the repository's own checkout\n", t.WorkDir)
	}
	branch := t.Branch
	if branch == "" {
		branch = "none, HEAD is detached"
	}
	fmt.Fprintf(&b, "Branch: %s\nStarted from commit: %s", branch, t.BaseCommit)
	return b.String()
}

type runCoding string

func (c runCoding) Render(context.Context, int64) (runtime.ContextText, error) {
	return runtime.ContextText{Text: string(c)}, nil
}
