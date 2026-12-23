package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/ycvk/acorn/core"
)

func (s *Store) CreateSession(ctx context.Context, sessionID, title string) (*core.SessionRecord, error) {
	return s.CreateSessionInDir(ctx, sessionID, title, "", "")
}

// CreateSessionInDir creates a thread whose commands run in workDir and
// whose turns agent runs; both stay the thread's for good.
func (s *Store) CreateSessionInDir(ctx context.Context, sessionID, title, workDir, agent string) (*core.SessionRecord, error) {
	now := time.Now().UTC()
	_, err := s.db.ExecContext(
		ctx,
		`INSERT INTO sessions(session_id, title, created_at, updated_at, work_dir, agent) VALUES(?, ?, ?, ?, ?, ?)`,
		sessionID,
		title,
		FormatTimestamp(now),
		FormatTimestamp(now),
		workDir,
		agent,
	)
	if err != nil {
		return nil, fmt.Errorf("create session: %w", err)
	}
	return &core.SessionRecord{SessionID: sessionID, Title: title, WorkDir: workDir, Agent: agent, CreatedAt: now, UpdatedAt: now}, nil
}

// SetSessionAgentSession records the session the thread's agent opened for
// it, which holds what the agent was told of the thread.
func (s *Store) SetSessionAgentSession(ctx context.Context, sessionID, agentSession string) error {
	result, err := s.db.ExecContext(ctx, `UPDATE sessions SET agent_session = ?, agent_handover = 0 WHERE session_id = ? AND agent != ''`, agentSession, sessionID)
	if err != nil {
		return fmt.Errorf("set agent session: %w", err)
	}
	changed, err := result.RowsAffected()
	if err != nil {
		return err
	}
	if changed == 0 {
		return fmt.Errorf("%w: no thread %s run by an agent", core.ErrSessionNotFound, sessionID)
	}
	return nil
}

// SetSessionAgent changes the thread's executor and clears its recorded
// agent_session so the next turn opens a fresh session. An agent that takes
// over from another executor is to be told what was said; passing the same
// agent resets the session, which starts over. It refuses a thread with a
// running or interrupted run.
func (s *Store) SetSessionAgent(ctx context.Context, sessionID, agent string) error {
	return s.Transaction(ctx, func(tx *sql.Tx) error {
		if err := RequireSession(ctx, tx, sessionID); err != nil {
			return err
		}
		var active int
		if err := tx.QueryRowContext(ctx,
			`SELECT COUNT(*) FROM runs WHERE session_id = ? AND status IN (?, ?)`,
			sessionID, string(core.RunStatusRunning), string(core.RunStatusInterrupted),
		).Scan(&active); err != nil {
			return err
		}
		if active > 0 {
			return fmt.Errorf("%w: %s", core.ErrThreadBusy, sessionID)
		}
		_, err := tx.ExecContext(ctx,
			`UPDATE sessions SET agent_handover = agent != ? AND ? != '', agent = ?, agent_session = '', updated_at = ? WHERE session_id = ?`,
			agent, agent, agent, FormatTimestamp(time.Now().UTC()), sessionID,
		)
		return err
	})
}

// RequireSession fails with core.ErrSessionNotFound unless the session exists.
func RequireSession(ctx context.Context, tx *sql.Tx, sessionID string) error {
	var exists int
	if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM sessions WHERE session_id = ?`, sessionID).Scan(&exists); err != nil {
		return err
	}
	if exists == 0 {
		return fmt.Errorf("%w: %s", core.ErrSessionNotFound, sessionID)
	}
	return nil
}

func (s *Store) LoadSession(ctx context.Context, sessionID string) (*core.SessionRecord, error) {
	row := s.db.QueryRowContext(ctx, `SELECT session_id, title, work_dir, agent, agent_session, agent_handover, created_at, updated_at FROM sessions WHERE session_id = ?`, sessionID)
	var (
		rec     core.SessionRecord
		created string
		updated string
	)
	if err := row.Scan(&rec.SessionID, &rec.Title, &rec.WorkDir, &rec.Agent, &rec.AgentSession, &rec.AgentHandover, &created, &updated); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, fmt.Errorf("%w: %s", core.ErrSessionNotFound, sessionID)
		}
		return nil, fmt.Errorf("load session: %w", err)
	}
	createdAt, err := ParseTimestamp(created, "session.created_at")
	if err != nil {
		return nil, err
	}
	updatedAt, err := ParseTimestamp(updated, "session.updated_at")
	if err != nil {
		return nil, err
	}
	rec.CreatedAt = createdAt
	rec.UpdatedAt = updatedAt
	return &rec, nil
}

// ListSessions lists the newest conversations.
func (s *Store) ListSessions(ctx context.Context, limit int) ([]core.SessionRecord, error) {
	if limit <= 0 {
		limit = 100
	}
	rows, err := s.db.QueryContext(
		ctx,
		`SELECT session_id, title, work_dir, agent, agent_session, agent_handover, created_at, updated_at
         FROM sessions
         ORDER BY updated_at DESC, created_at DESC
         LIMIT ?`,
		limit,
	)
	if err != nil {
		return nil, fmt.Errorf("list sessions: %w", err)
	}
	defer rows.Close()

	items := make([]core.SessionRecord, 0)
	for rows.Next() {
		var (
			rec     core.SessionRecord
			created string
			updated string
		)
		if err := rows.Scan(&rec.SessionID, &rec.Title, &rec.WorkDir, &rec.Agent, &rec.AgentSession, &rec.AgentHandover, &created, &updated); err != nil {
			return nil, fmt.Errorf("scan session: %w", err)
		}
		createdAt, err := ParseTimestamp(created, "session.created_at")
		if err != nil {
			return nil, err
		}
		updatedAt, err := ParseTimestamp(updated, "session.updated_at")
		if err != nil {
			return nil, err
		}
		rec.CreatedAt = createdAt
		rec.UpdatedAt = updatedAt
		items = append(items, rec)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return items, nil
}

func (s *Store) UpdateSessionTitleIfEmpty(ctx context.Context, sessionID, title string) error {
	title = strings.TrimSpace(title)
	if title == "" {
		return nil
	}
	result, err := s.db.ExecContext(ctx,
		`UPDATE sessions SET title = ?, updated_at = ? WHERE session_id = ? AND trim(title) = ''`,
		title,
		FormatTimestamp(time.Now()),
		sessionID,
	)
	if err != nil {
		return fmt.Errorf("update session title: %w", err)
	}
	if _, err := result.RowsAffected(); err != nil {
		return fmt.Errorf("update session title: %w", err)
	}
	return nil
}

func (s *Store) UpdateSessionTitle(ctx context.Context, sessionID, title string) error {
	result, err := s.db.ExecContext(ctx,
		`UPDATE sessions SET title = ?, updated_at = ? WHERE session_id = ?`,
		strings.TrimSpace(title),
		FormatTimestamp(time.Now()),
		sessionID,
	)
	if err != nil {
		return fmt.Errorf("update session title: %w", err)
	}
	affected, err := result.RowsAffected()
	if err != nil {
		return fmt.Errorf("update session title rows affected: %w", err)
	}
	if affected == 0 {
		return fmt.Errorf("%w: %s", core.ErrSessionNotFound, sessionID)
	}
	return nil
}

func (s *Store) CreateFreshSessionTurn(ctx context.Context, sessionID, title, input string) (_ int, err error) {
	now := time.Now().UTC()
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return 0, fmt.Errorf("begin create fresh session turn: %w", err)
	}
	defer RollbackOnErr(tx, &err, "create fresh session turn")

	if _, err := tx.ExecContext(
		ctx,
		`INSERT INTO sessions(session_id, title, created_at, updated_at) VALUES(?, ?, ?, ?)`,
		sessionID,
		title,
		FormatTimestamp(now),
		FormatTimestamp(now),
	); err != nil {
		return 0, fmt.Errorf("create fresh session turn: create session: %w", err)
	}

	const turnIndex = 1
	if err := insertSessionMessage(ctx, tx, &core.SessionMessageRecord{SessionID: sessionID, TurnIndex: turnIndex, Role: "user", Content: input, CreatedAt: now}, now); err != nil {
		return 0, fmt.Errorf("create fresh session turn: append session message: %w", err)
	}

	if err := tx.Commit(); err != nil {
		return 0, fmt.Errorf("commit create fresh session turn: %w", err)
	}
	return turnIndex, nil
}
