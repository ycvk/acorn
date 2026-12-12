package store

import (
	"context"
	"database/sql"
	"fmt"

	"github.com/ycvk/acorn/internal/oak/domain"
	kernel "github.com/ycvk/acorn/internal/store"
)

// codingThreadsTable records the threads that work in a git repository.
const codingThreadsTable = `CREATE TABLE IF NOT EXISTS coding_threads (
    thread_id TEXT PRIMARY KEY,
    repo_path TEXT NOT NULL,
    branch TEXT NOT NULL DEFAULT '',
    base_commit TEXT NOT NULL,
    mode TEXT NOT NULL CHECK (mode IN ('worktree', 'checkout')),
    created_at TEXT NOT NULL
);`

// addCodingThreads is the oak schema's step to version 3.
func addCodingThreads(ctx context.Context, tx *sql.Tx) error {
	_, err := tx.ExecContext(ctx, codingThreadsTable)
	return err
}

func (s *Store) CreateCodingThread(ctx context.Context, thread domain.CodingThread, title string) (err error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer kernel.RollbackOnErr(tx, &err, "create coding thread")
	created := kernel.FormatTimestamp(thread.CreatedAt)
	if _, err := tx.ExecContext(ctx, `INSERT INTO sessions(session_id, title, created_at, updated_at, work_dir) VALUES(?, ?, ?, ?, ?)`,
		thread.ThreadID, title, created, created, thread.WorkDir); err != nil {
		return fmt.Errorf("create the thread: %w", err)
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO coding_threads(thread_id, repo_path, branch, base_commit, mode, created_at) VALUES(?, ?, ?, ?, ?, ?)`,
		thread.ThreadID, thread.Repo, thread.Branch, thread.BaseCommit, thread.Mode, created); err != nil {
		return fmt.Errorf("record the coding thread: %w", err)
	}
	return tx.Commit()
}

const codingThreadColumns = `c.thread_id, c.repo_path, s.work_dir, c.branch, c.base_commit, c.mode, c.created_at
 FROM coding_threads c JOIN sessions s ON s.session_id = c.thread_id`

func (s *Store) CodingThread(ctx context.Context, threadID string) (domain.CodingThread, error) {
	rows, err := s.read.QueryContext(ctx, `SELECT `+codingThreadColumns+` WHERE c.thread_id = ?`, threadID)
	if err != nil {
		return domain.CodingThread{}, err
	}
	threads, err := scanCodingThreads(rows)
	if err != nil {
		return domain.CodingThread{}, err
	}
	if len(threads) == 0 {
		return domain.CodingThread{}, fmt.Errorf("%w: %s", domain.ErrCodingThreadNotFound, threadID)
	}
	return threads[0], nil
}

func (s *Store) CodingThreads(ctx context.Context) ([]domain.CodingThread, error) {
	rows, err := s.read.QueryContext(ctx, `SELECT `+codingThreadColumns+` ORDER BY c.created_at, c.thread_id`)
	if err != nil {
		return nil, err
	}
	return scanCodingThreads(rows)
}

func scanCodingThreads(rows *sql.Rows) ([]domain.CodingThread, error) {
	var out []domain.CodingThread
	err := scanRows(rows, func(scan func(...any) error) error {
		var (
			t       domain.CodingThread
			created string
		)
		if err := scan(&t.ThreadID, &t.Repo, &t.WorkDir, &t.Branch, &t.BaseCommit, &t.Mode, &created); err != nil {
			return err
		}
		at, err := kernel.ParseTimestamp(created, "coding_threads.created_at")
		if err != nil {
			return err
		}
		t.CreatedAt = at
		out = append(out, t)
		return nil
	})
	return out, err
}
