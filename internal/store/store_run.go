package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"strings"
	"time"

	"github.com/ycvk/acorn/internal/core"
)

// CreateRun creates a run record with status "running", executed by this
// store's process, and an empty finished_at (filled on completion). Binding of user messages is handled separately via
// BindLatestUserMessageRunID / BindUserMessageRunIDByID.
func (s *Store) CreateRun(ctx context.Context, params core.RunCreateParams) error {
	now := time.Now()
	err := s.Transaction(ctx, func(tx *sql.Tx) error {
		return insertRun(ctx, tx, s.process, params.RunID, params.SessionID, params.TurnIndex, params.Input, now)
	})
	if err != nil {
		return fmt.Errorf("create run: %w", err)
	}
	return nil
}

// insertRun stores a running run that process executes, created at created.
func insertRun(ctx context.Context, tx *sql.Tx, process, runID, sessionID string, turn int, input string, created time.Time) error {
	if _, err := tx.ExecContext(ctx, `INSERT INTO runs(run_id, session_id, turn_index, status, input_text, output_text, error_text, created_at, finished_at) VALUES(?, ?, ?, ?, ?, '', '', ?, '')`,
		runID, sessionID, turn, string(core.RunStatusRunning), input, FormatTimestamp(created)); err != nil {
		return err
	}
	_, err := tx.ExecContext(ctx, `INSERT INTO run_processes(run_id, process) VALUES(?, ?)`, runID, process)
	return err
}

func (s *Store) AppendEvent(ctx context.Context, runID, kind string, payload any) (core.EventRecord, error) {
	return appendEvent(ctx, s.db, runID, kind, payload)
}

func appendEvent(ctx context.Context, q Querier, runID, kind string, payload any) (core.EventRecord, error) {
	body, err := json.Marshal(payload)
	if err != nil {
		return core.EventRecord{}, fmt.Errorf("marshal event payload: %w", err)
	}
	now := time.Now().UTC()
	result, err := q.ExecContext(ctx,
		`INSERT INTO events(run_id, kind, payload_json, created_at) VALUES(?, ?, ?, ?)`,
		runID,
		kind,
		string(body),
		FormatTimestamp(now),
	)
	if err != nil {
		return core.EventRecord{}, fmt.Errorf("append event: %w", err)
	}
	seq, err := result.LastInsertId()
	if err != nil {
		return core.EventRecord{}, fmt.Errorf("read event sequence: %w", err)
	}
	return core.EventRecord{Sequence: seq, RunID: runID, Kind: kind, Payload: payload, CreatedAt: now}, nil
}

// FinishRun implements core.SessionStore. The terminal event commits with
// the status, so a client that sees the run finished finds its last event.
func (s *Store) FinishRun(ctx context.Context, end core.RunEnd) (core.EventRecord, *core.RunStart, error) {
	if strings.TrimSpace(end.Event) == "" {
		return core.EventRecord{}, nil, errors.New("finish run: Event is required")
	}
	payload := maps.Clone(end.Payload)
	if payload == nil {
		payload = map[string]any{}
	}
	var event core.EventRecord
	var next *core.RunStart
	err := s.Transaction(ctx, func(tx *sql.Tx) error {
		var sessionID string
		err := tx.QueryRowContext(ctx, `SELECT session_id FROM runs WHERE run_id = ?`, end.RunID).Scan(&sessionID)
		if errors.Is(err, sql.ErrNoRows) {
			return fmt.Errorf("%w: %s", core.ErrRunNotFound, end.RunID)
		}
		if err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx,
			`UPDATE runs SET status = ?, output_text = ?, error_text = ?, finished_at = ? WHERE run_id = ?`,
			string(end.Status),
			end.Output,
			end.Error,
			FormatTimestamp(time.Now()),
			end.RunID,
		); err != nil {
			return err
		}
		if err := stopRunProcess(ctx, tx, end.RunID); err != nil {
			return err
		}
		if end.Next != "" && sessionID != "" {
			active, err := ActiveRunOf(ctx, tx, sessionID)
			if err != nil {
				return err
			}
			if active == "" {
				if next, err = startQueuedRun(ctx, tx, s.process, sessionID, end.Next, nil); err != nil {
					return err
				}
			}
			if next != nil {
				payload["next_run_id"] = next.RunID
			}
		}
		event, err = appendEvent(ctx, tx, end.RunID, end.Event, payload)
		return err
	})
	if err != nil {
		return core.EventRecord{}, nil, fmt.Errorf("finish run: %w", err)
	}
	return event, next, nil
}

// stopRunProcess drops the process of a run that is no longer running.
func stopRunProcess(ctx context.Context, tx *sql.Tx, runID string) error {
	_, err := tx.ExecContext(ctx, `DELETE FROM run_processes WHERE run_id = ?`, runID)
	return err
}

func (s *Store) UpdateRunOutput(ctx context.Context, runID, output string) error {
	_, err := s.db.ExecContext(ctx,
		`UPDATE runs SET output_text = ? WHERE run_id = ?`,
		output,
		runID,
	)
	if err != nil {
		return fmt.Errorf("update run output: %w", err)
	}
	return nil
}

func (s *Store) MarkInterrupted(ctx context.Context, runID, output string) error {
	err := s.Transaction(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx,
			`UPDATE runs SET status = ?, output_text = ?, finished_at = ? WHERE run_id = ?`,
			string(core.RunStatusInterrupted),
			output,
			FormatTimestamp(time.Now()),
			runID,
		); err != nil {
			return err
		}
		return stopRunProcess(ctx, tx, runID)
	})
	if err != nil {
		return fmt.Errorf("mark interrupted: %w", err)
	}
	return nil
}

// ResumeInterruptedRun moves an interrupted run back to running, executed by
// this store's process. The conditional update is the claim that lets exactly
// one resumer continue it.
func (s *Store) ResumeInterruptedRun(ctx context.Context, runID string) error {
	return s.Transaction(ctx, func(tx *sql.Tx) error {
		result, err := tx.ExecContext(ctx,
			`UPDATE runs SET status = ?, finished_at = '' WHERE run_id = ? AND status = ?`,
			string(core.RunStatusRunning),
			runID,
			string(core.RunStatusInterrupted),
		)
		if err != nil {
			return fmt.Errorf("resume interrupted run: %w", err)
		}
		affected, err := result.RowsAffected()
		if err != nil {
			return fmt.Errorf("resume interrupted run rows affected: %w", err)
		}
		if affected != 1 {
			return fmt.Errorf("%w: %s", core.ErrRunNotInterrupted, runID)
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO run_processes(run_id, process) VALUES(?, ?) ON CONFLICT(run_id) DO UPDATE SET process = excluded.process`, runID, s.process); err != nil {
			return fmt.Errorf("resume interrupted run: %w", err)
		}
		return nil
	})
}

// ListInterruptedRuns returns every interrupted run, oldest first.
func (s *Store) ListInterruptedRuns(ctx context.Context) ([]core.RunRecord, error) {
	rows, err := s.db.QueryContext(ctx,
		`SELECT run_id, session_id, turn_index, status, input_text, output_text, error_text, created_at, finished_at
		 FROM runs
		 WHERE status = ?
		 ORDER BY created_at ASC`,
		string(core.RunStatusInterrupted),
	)
	if err != nil {
		return nil, fmt.Errorf("list interrupted runs: %w", err)
	}
	return scanRunRows(rows, "list interrupted runs")
}

func (s *Store) LoadRun(ctx context.Context, runID string) (*core.RunRecord, error) {
	row := s.db.QueryRowContext(ctx, `SELECT run_id, session_id, turn_index, status, input_text, output_text, error_text, created_at, finished_at FROM runs WHERE run_id = ?`, runID)
	rec, err := scanRunRecord(row)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, fmt.Errorf("%w: %s", core.ErrRunNotFound, runID)
		}
		return nil, fmt.Errorf("load run: %w", err)
	}
	return rec, nil
}

// RunWoken implements core.SessionStore.
func (s *Store) RunWoken(ctx context.Context, runID string) (bool, error) {
	var woken bool
	if err := s.db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM session_messages WHERE run_id = ? AND role = ?)`, runID, core.MessageRoleWake).Scan(&woken); err != nil {
		return false, fmt.Errorf("run woken: %w", err)
	}
	return woken, nil
}

// ListActiveRuns and ListRecentTerminalRuns list the runs of threads, without
// their sub-runs.
func (s *Store) ListActiveRuns(ctx context.Context, limit int) ([]core.RunRecord, error) {
	rows, err := s.db.QueryContext(ctx,
		`SELECT r.run_id, r.session_id, r.turn_index, r.status, r.input_text, r.output_text, r.error_text, r.created_at, r.finished_at
		 FROM runs r JOIN sessions s ON s.session_id = r.session_id
		 WHERE r.status = ? AND `+notSubRun("r")+`
		 ORDER BY r.created_at DESC
		 LIMIT ?`,
		string(core.RunStatusRunning),
		normalizeRunListLimit(limit),
	)
	if err != nil {
		return nil, fmt.Errorf("list active runs: %w", err)
	}
	return scanRunRows(rows, "list active runs")
}

func (s *Store) ListRecentTerminalRuns(ctx context.Context, limit int) ([]core.RunRecord, error) {
	rows, err := s.db.QueryContext(ctx,
		`SELECT r.run_id, r.session_id, r.turn_index, r.status, r.input_text, r.output_text, r.error_text, r.created_at, r.finished_at
		 FROM runs r JOIN sessions s ON s.session_id = r.session_id
		 WHERE r.status IN (?, ?, ?) AND `+notSubRun("r")+`
		 ORDER BY r.finished_at DESC
		 LIMIT ?`,
		string(core.RunStatusSucceeded),
		string(core.RunStatusInterrupted),
		string(core.RunStatusFailed),
		normalizeRunListLimit(limit),
	)
	if err != nil {
		return nil, fmt.Errorf("list recent terminal runs: %w", err)
	}
	return scanRunRows(rows, "list recent terminal runs")
}

func normalizeRunListLimit(limit int) int {
	if limit <= 0 {
		return 20
	}
	return limit
}

func scanRunRows(rows *sql.Rows, source string) ([]core.RunRecord, error) {
	defer rows.Close()
	items := make([]core.RunRecord, 0)
	for rows.Next() {
		record, err := scanRunRecord(rows)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", source, err)
		}
		items = append(items, *record)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("%s: %w", source, err)
	}
	return items, nil
}

func (s *Store) LoadEvents(ctx context.Context, runID string) ([]core.EventRecord, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT sequence, kind, payload_json, created_at FROM events WHERE run_id = ? ORDER BY sequence ASC`, runID)
	if err != nil {
		return nil, fmt.Errorf("query events: %w", err)
	}
	return scanEventRows(rows, runID)
}

func (s *Store) LoadEventsAfter(ctx context.Context, runID string, afterSeq int64) ([]core.EventRecord, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT sequence, kind, payload_json, created_at FROM events WHERE run_id = ? AND sequence > ? ORDER BY sequence ASC`, runID, afterSeq)
	if err != nil {
		return nil, fmt.Errorf("query events after: %w", err)
	}
	return scanEventRows(rows, runID)
}

func scanEventRows(rows *sql.Rows, runID string) ([]core.EventRecord, error) {
	defer rows.Close()
	items := make([]core.EventRecord, 0)
	for rows.Next() {
		var (
			seq     int64
			kind    string
			payload string
			created string
			body    any
		)
		if err := rows.Scan(&seq, &kind, &payload, &created); err != nil {
			return nil, fmt.Errorf("scan event: %w", err)
		}
		if err := json.Unmarshal([]byte(payload), &body); err != nil {
			return nil, fmt.Errorf("unmarshal event payload run_id=%s sequence=%d kind=%s: %w", runID, seq, kind, err)
		}
		parsed, err := ParseTimestamp(created, "event.created_at")
		if err != nil {
			return nil, err
		}
		items = append(items, core.EventRecord{Sequence: seq, RunID: runID, Kind: kind, Payload: body, CreatedAt: parsed})
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("query events: %w", err)
	}
	return items, nil
}

// stepEventKinds are the kinds of event that tell what a run did step by
// step: its tool calls, its plan, what it asked the owner and what they
// decided, and its failure.
var stepEventKinds = []string{
	"tool.call.started", "tool.call.succeeded", "tool.call.failed", core.EventPlanUpdated,
	"tool_approval.pending", "tool_approval.decided",
	"operator_question.pending", "operator_question.decided",
	"elicitation.pending", "elicitation.decided",
	"run.failed",
}

// LoadStepEvents returns the events of the given runs that tell what each
// did step by step (stepEventKinds), keyed by run id, each in sequence order.
func (s *Store) LoadStepEvents(ctx context.Context, runIDs []string) (map[string][]core.EventRecord, error) {
	placeholders, args := InClause(runIDs)
	result := map[string][]core.EventRecord{}
	if len(args) == 0 {
		return result, nil
	}
	kinds, kindArgs := InClause(stepEventKinds)
	rows, err := s.db.QueryContext(ctx, `SELECT run_id, sequence, kind, payload_json, created_at FROM events
		WHERE run_id IN (`+placeholders+`) AND kind IN (`+kinds+`)
		ORDER BY run_id, sequence`, append(args, kindArgs...)...)
	if err != nil {
		return nil, fmt.Errorf("load step events: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var (
			record           core.EventRecord
			payload, created string
		)
		if err := rows.Scan(&record.RunID, &record.Sequence, &record.Kind, &payload, &created); err != nil {
			return nil, fmt.Errorf("scan step event: %w", err)
		}
		if err := json.Unmarshal([]byte(payload), &record.Payload); err != nil {
			return nil, fmt.Errorf("unmarshal event payload run_id=%s sequence=%d kind=%s: %w", record.RunID, record.Sequence, record.Kind, err)
		}
		if record.CreatedAt, err = ParseTimestamp(created, "event.created_at"); err != nil {
			return nil, err
		}
		result[record.RunID] = append(result[record.RunID], record)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("load step events: %w", err)
	}
	return result, nil
}
