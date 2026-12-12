package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/ycvk/acorn/internal/oak/domain"
	kernel "github.com/ycvk/acorn/internal/store"
)

// followUpClaimTimeout is how long a claimed follow-up may go without a run
// before it waits again.
const followUpClaimTimeout = 5 * time.Minute

const followUpColumns = `id,session_id,source_run_id,task,job_id,output_contains,path,deadline_at,state,scanned_offset,path_size,reason,run_id,created_at,updated_at`

// AddFollowUp implements domain.FollowUpStore.
func (s *Store) AddFollowUp(ctx context.Context, f domain.FollowUp) (domain.FollowUp, error) {
	switch {
	case strings.TrimSpace(f.SessionID) == "" || strings.TrimSpace(f.Task) == "":
		return domain.FollowUp{}, errors.New("follow-up requires session_id and task")
	case f.CreatedAt.IsZero() || !f.DeadlineAt.After(f.CreatedAt):
		return domain.FollowUp{}, errors.New("follow-up requires created_at and a later deadline_at")
	case (f.JobID == "") == (f.Path == ""):
		return domain.FollowUp{}, errors.New("follow-up requires either job_id or path")
	case f.OutputContains != "" && f.JobID == "":
		return domain.FollowUp{}, errors.New("follow-up output_contains requires job_id")
	}
	f.State, f.ScannedOffset, f.PathSize, f.Reason, f.RunID, f.UpdatedAt = domain.FollowUpWaiting, 0, nil, "", "", f.CreatedAt
	err := s.Transaction(ctx, func(tx *sql.Tx) error {
		if err := kernel.RequireSession(ctx, tx, f.SessionID); err != nil {
			return err
		}
		result, err := tx.ExecContext(ctx, `INSERT INTO follow_ups(session_id,source_run_id,task,job_id,output_contains,path,deadline_at,state,created_at,updated_at) VALUES(?,?,?,?,?,?,?,?,?,?)`,
			f.SessionID, f.SourceRunID, f.Task, f.JobID, f.OutputContains, f.Path, kernel.FormatTimestamp(f.DeadlineAt), f.State, kernel.FormatTimestamp(f.CreatedAt), kernel.FormatTimestamp(f.UpdatedAt))
		if err != nil {
			return err
		}
		f.ID, err = result.LastInsertId()
		return err
	})
	if err != nil {
		return domain.FollowUp{}, fmt.Errorf("add follow-up: %w", err)
	}
	return f, nil
}

// WaitingFollowUps implements domain.FollowUpStore.
func (s *Store) WaitingFollowUps(ctx context.Context, sessionID string) ([]domain.FollowUp, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT `+followUpColumns+` FROM follow_ups WHERE state = ? AND (? = '' OR session_id = ?) ORDER BY deadline_at, id`, domain.FollowUpWaiting, sessionID, sessionID)
	if err != nil {
		return nil, fmt.Errorf("list follow-ups: %w", err)
	}
	out := []domain.FollowUp{}
	err = scanRows(rows, func(scan func(...any) error) error {
		f, err := scanFollowUp(scannerFunc(scan))
		if err == nil {
			out = append(out, f)
		}
		return err
	})
	return out, err
}

func scanFollowUp(row interface{ Scan(...any) error }) (domain.FollowUp, error) {
	var f domain.FollowUp
	var deadline, created, updated string
	var size sql.NullInt64
	if err := row.Scan(&f.ID, &f.SessionID, &f.SourceRunID, &f.Task, &f.JobID, &f.OutputContains, &f.Path, &deadline, &f.State, &f.ScannedOffset, &size, &f.Reason, &f.RunID, &created, &updated); err != nil {
		return f, err
	}
	if size.Valid {
		f.PathSize = &size.Int64
	}
	var err error
	if f.DeadlineAt, err = kernel.ParseTimestamp(deadline, "follow_ups.deadline_at"); err != nil {
		return f, err
	}
	if f.CreatedAt, err = kernel.ParseTimestamp(created, "follow_ups.created_at"); err != nil {
		return f, err
	}
	f.UpdatedAt, err = kernel.ParseTimestamp(updated, "follow_ups.updated_at")
	return f, err
}

// RecordFollowUpCheck implements domain.FollowUpStore.
func (s *Store) RecordFollowUpCheck(ctx context.Context, id, scannedOffset int64, pathSize *int64, now time.Time) error {
	var size any
	if pathSize != nil {
		size = *pathSize
	}
	return s.changeFollowUp(ctx, id, `UPDATE follow_ups SET scanned_offset = ?, path_size = ?, updated_at = ? WHERE id = ? AND state = ?`,
		scannedOffset, size, kernel.FormatTimestamp(now), id, domain.FollowUpWaiting)
}

// ClaimFollowUp implements domain.FollowUpStore.
func (s *Store) ClaimFollowUp(ctx context.Context, id int64, reason string, now time.Time) error {
	if strings.TrimSpace(reason) == "" {
		return errors.New("claim follow-up requires a reason")
	}
	return s.changeFollowUp(ctx, id, `UPDATE follow_ups SET state = ?, reason = ?, updated_at = ? WHERE id = ? AND state = ?`,
		domain.FollowUpClaimed, reason, kernel.FormatTimestamp(now), id, domain.FollowUpWaiting)
}

// StartFollowUp implements domain.FollowUpStore.
func (s *Store) StartFollowUp(ctx context.Context, id int64, runID string, now time.Time) error {
	if runID == "" {
		return errors.New("start follow-up requires a run_id")
	}
	return s.changeFollowUp(ctx, id, `UPDATE follow_ups SET state = ?, run_id = ?, updated_at = ? WHERE id = ? AND state = ?`,
		domain.FollowUpFired, runID, kernel.FormatTimestamp(now), id, domain.FollowUpClaimed)
}

// ReleaseFollowUp implements domain.FollowUpStore.
func (s *Store) ReleaseFollowUp(ctx context.Context, id int64, now time.Time) error {
	return s.changeFollowUp(ctx, id, `UPDATE follow_ups SET state = ?, reason = '', updated_at = ? WHERE id = ? AND state = ?`,
		domain.FollowUpWaiting, kernel.FormatTimestamp(now), id, domain.FollowUpClaimed)
}

// RecoverFollowUpClaims implements domain.FollowUpStore.
func (s *Store) RecoverFollowUpClaims(ctx context.Context, now time.Time) error {
	return s.Transaction(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `UPDATE follow_ups SET state = ?, reason = '', updated_at = ? WHERE state = ? AND updated_at <= ?`,
			domain.FollowUpWaiting, kernel.FormatTimestamp(now), domain.FollowUpClaimed, kernel.FormatTimestamp(now.Add(-followUpClaimTimeout)))
		return err
	})
}

// CancelFollowUp implements domain.FollowUpStore.
func (s *Store) CancelFollowUp(ctx context.Context, sessionID string, id int64, now time.Time) error {
	err := s.Transaction(ctx, func(tx *sql.Tx) error {
		var state string
		err := tx.QueryRowContext(ctx, `SELECT state FROM follow_ups WHERE id = ? AND (? = '' OR session_id = ?)`, id, sessionID, sessionID).Scan(&state)
		if errors.Is(err, sql.ErrNoRows) {
			return fmt.Errorf("%w: #%d", domain.ErrFollowUpNotFound, id)
		}
		if err != nil {
			return err
		}
		if state != domain.FollowUpWaiting {
			return fmt.Errorf("%w: #%d is %s", domain.ErrFollowUpNotWaiting, id, state)
		}
		_, err = tx.ExecContext(ctx, `UPDATE follow_ups SET state = ?, updated_at = ? WHERE id = ?`, domain.FollowUpCancelled, kernel.FormatTimestamp(now), id)
		return err
	})
	if err != nil {
		return fmt.Errorf("cancel follow-up: %w", err)
	}
	return nil
}

// changeFollowUp runs a conditional update of follow-up id; when no row
// changes the follow-up is missing or no longer in the state it required.
func (s *Store) changeFollowUp(ctx context.Context, id int64, query string, args ...any) error {
	return s.Transaction(ctx, func(tx *sql.Tx) error {
		result, err := tx.ExecContext(ctx, query, args...)
		if err != nil {
			return err
		}
		n, err := result.RowsAffected()
		if err != nil {
			return err
		}
		if n == 1 {
			return nil
		}
		var state string
		err = tx.QueryRowContext(ctx, `SELECT state FROM follow_ups WHERE id = ?`, id).Scan(&state)
		if errors.Is(err, sql.ErrNoRows) {
			return fmt.Errorf("%w: #%d", domain.ErrFollowUpNotFound, id)
		}
		if err != nil {
			return err
		}
		return fmt.Errorf("%w: #%d is %s", domain.ErrFollowUpNotWaiting, id, state)
	})
}
