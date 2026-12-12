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

const goalColumns = `id,session_id,source_run_id,objective,max_runs,runs,state,result,end_run_id,announced,created_at,updated_at`

// StartGoal implements domain.GoalStore.
func (s *Store) StartGoal(ctx context.Context, g domain.Goal) (domain.Goal, error) {
	switch {
	case strings.TrimSpace(g.SessionID) == "" || strings.TrimSpace(g.Objective) == "":
		return domain.Goal{}, errors.New("goal requires session_id and objective")
	case g.MaxRuns < 1 || g.CreatedAt.IsZero():
		return domain.Goal{}, errors.New("goal requires a positive max_runs and created_at")
	}
	g.Runs, g.State, g.Result, g.Announced, g.UpdatedAt = 0, domain.GoalActive, "", false, g.CreatedAt
	err := s.Transaction(ctx, func(tx *sql.Tx) error {
		var active int
		if err := kernel.RequireSession(ctx, tx, g.SessionID); err != nil {
			return err
		}
		if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM goals WHERE session_id = ? AND state = ?`, g.SessionID, domain.GoalActive).Scan(&active); err != nil {
			return err
		}
		if active > 0 {
			return domain.ErrGoalActive
		}
		result, err := tx.ExecContext(ctx, `INSERT INTO goals(session_id,source_run_id,objective,max_runs,state,created_at,updated_at) VALUES(?,?,?,?,?,?,?)`,
			g.SessionID, g.SourceRunID, g.Objective, g.MaxRuns, g.State, kernel.FormatTimestamp(g.CreatedAt), kernel.FormatTimestamp(g.UpdatedAt))
		if err != nil {
			return err
		}
		g.ID, err = result.LastInsertId()
		return err
	})
	if err != nil {
		return domain.Goal{}, fmt.Errorf("start goal: %w", err)
	}
	return g, nil
}

// ActiveGoal implements domain.GoalStore.
func (s *Store) ActiveGoal(ctx context.Context, sessionID string) (domain.Goal, error) {
	g, err := scanGoal(s.db.QueryRowContext(ctx, `SELECT `+goalColumns+` FROM goals WHERE session_id = ? AND state = ?`, sessionID, domain.GoalActive))
	if errors.Is(err, sql.ErrNoRows) {
		return domain.Goal{}, domain.ErrGoalNotFound
	}
	return g, err
}

// ActiveGoals implements domain.GoalStore.
func (s *Store) ActiveGoals(ctx context.Context) ([]domain.Goal, error) {
	return s.queryGoals(ctx, `SELECT `+goalColumns+` FROM goals WHERE state = ? ORDER BY id`, domain.GoalActive)
}

// UnannouncedGoals implements domain.GoalStore.
func (s *Store) UnannouncedGoals(ctx context.Context) ([]domain.Goal, error) {
	return s.queryGoals(ctx, `SELECT `+goalColumns+` FROM goals WHERE state IN (?, ?) AND announced = 0 ORDER BY id`, domain.GoalDone, domain.GoalBlocked)
}

// EndGoal implements domain.GoalStore.
func (s *Store) EndGoal(ctx context.Context, id int64, state, result, endRunID string, now time.Time) (domain.Goal, error) {
	if state != domain.GoalDone && state != domain.GoalBlocked && state != domain.GoalStopped {
		return domain.Goal{}, fmt.Errorf("goal can end done, blocked or stopped, got %q", state)
	}
	if strings.TrimSpace(result) == "" {
		return domain.Goal{}, errors.New("ending a goal requires a result")
	}
	var g domain.Goal
	err := s.Transaction(ctx, func(tx *sql.Tx) error {
		var current string
		err := tx.QueryRowContext(ctx, `SELECT state FROM goals WHERE id = ?`, id).Scan(&current)
		if errors.Is(err, sql.ErrNoRows) {
			return fmt.Errorf("%w: #%d", domain.ErrGoalNotFound, id)
		}
		if err != nil {
			return err
		}
		if current != domain.GoalActive {
			return fmt.Errorf("%w: #%d is %s", domain.ErrGoalEnded, id, current)
		}
		if _, err := tx.ExecContext(ctx, `UPDATE goals SET state = ?, result = ?, end_run_id = ?, announced = ?, updated_at = ? WHERE id = ?`,
			state, result, endRunID, state == domain.GoalStopped, kernel.FormatTimestamp(now), id); err != nil {
			return err
		}
		g, err = scanGoal(tx.QueryRowContext(ctx, `SELECT `+goalColumns+` FROM goals WHERE id = ?`, id))
		return err
	})
	if err != nil {
		return domain.Goal{}, fmt.Errorf("end goal #%d: %w", id, err)
	}
	return g, nil
}

// CountGoalRun implements domain.GoalStore.
func (s *Store) CountGoalRun(ctx context.Context, id int64, runs int, now time.Time) error {
	return s.Transaction(ctx, func(tx *sql.Tx) error {
		changed, err := tx.ExecContext(ctx, `UPDATE goals SET runs = runs + 1, updated_at = ? WHERE id = ? AND state = ? AND runs = ? AND runs < max_runs`, kernel.FormatTimestamp(now), id, domain.GoalActive, runs)
		return goalChanged(changed, err)
	})
}

// MarkGoalAnnounced implements domain.GoalStore.
func (s *Store) MarkGoalAnnounced(ctx context.Context, id int64, now time.Time) error {
	return s.Transaction(ctx, func(tx *sql.Tx) error {
		changed, err := tx.ExecContext(ctx, `UPDATE goals SET announced = 1, updated_at = ? WHERE id = ? AND state IN (?, ?) AND announced = 0`, kernel.FormatTimestamp(now), id, domain.GoalDone, domain.GoalBlocked)
		return goalChanged(changed, err)
	})
}

func goalChanged(result sql.Result, err error) error {
	if err != nil {
		return err
	}
	n, err := result.RowsAffected()
	if err != nil {
		return err
	}
	if n != 1 {
		return domain.ErrGoalChanged
	}
	return nil
}

func (s *Store) queryGoals(ctx context.Context, query string, args ...any) ([]domain.Goal, error) {
	rows, err := s.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("list goals: %w", err)
	}
	out := []domain.Goal{}
	err = scanRows(rows, func(scan func(...any) error) error {
		g, err := scanGoal(scannerFunc(scan))
		if err == nil {
			out = append(out, g)
		}
		return err
	})
	return out, err
}

func scanGoal(row interface{ Scan(...any) error }) (domain.Goal, error) {
	var g domain.Goal
	var created, updated string
	if err := row.Scan(&g.ID, &g.SessionID, &g.SourceRunID, &g.Objective, &g.MaxRuns, &g.Runs, &g.State, &g.Result, &g.EndRunID, &g.Announced, &created, &updated); err != nil {
		return g, err
	}
	var err error
	if g.CreatedAt, err = kernel.ParseTimestamp(created, "goals.created_at"); err != nil {
		return g, err
	}
	g.UpdatedAt, err = kernel.ParseTimestamp(updated, "goals.updated_at")
	return g, err
}
