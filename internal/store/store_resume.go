package store

import (
	"context"
	"encoding/json"
	"fmt"

	"github.com/ycvk/acorn/internal/core"
)

// ThreadsEndedBy implements core.SessionStore.
func (s *Store) ThreadsEndedBy(ctx context.Context, reasons []string) ([]string, error) {
	encoded, err := json.Marshal(reasons)
	if err != nil {
		return nil, err
	}
	rows, err := s.db.QueryContext(ctx, `SELECT r.session_id FROM runs r
 WHERE r.session_id <> '' AND r.status = ? AND r.error_text IN (SELECT value FROM json_each(?)) AND `+notSubRun("r")+`
 AND NOT EXISTS (SELECT 1 FROM runs n WHERE n.session_id = r.session_id AND `+notSubRun("n")+`
  AND (n.created_at > r.created_at OR (n.created_at = r.created_at AND n.run_id > r.run_id)))
 ORDER BY r.session_id`, string(core.RunStatusFailed), string(encoded))
	if err != nil {
		return nil, fmt.Errorf("threads ended by %v: %w", reasons, err)
	}
	return stringRows(rows)
}

// LatestStartedRuns implements core.SessionStore.
func (s *Store) LatestStartedRuns(ctx context.Context, sessionID string, n int) ([]core.StartedRun, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT r.run_id, r.status, r.error_text, r.created_at,
  COALESCE((SELECT m.role FROM session_messages m WHERE m.run_id = r.run_id AND m.role IN (?, ?) ORDER BY m.id LIMIT 1), ''),
  COALESCE((SELECT m.content FROM session_messages m WHERE m.run_id = r.run_id AND m.role IN (?, ?) ORDER BY m.id LIMIT 1), '')
 FROM runs r WHERE r.session_id = ? AND `+notSubRun("r")+`
 ORDER BY r.created_at DESC, r.run_id DESC LIMIT ?`,
		core.MessageRoleUser, core.MessageRoleWake, core.MessageRoleUser, core.MessageRoleWake, sessionID, n)
	if err != nil {
		return nil, fmt.Errorf("latest runs of %s: %w", sessionID, err)
	}
	defer rows.Close()
	var out []core.StartedRun
	for rows.Next() {
		var (
			run     core.StartedRun
			status  string
			created string
		)
		if err := rows.Scan(&run.RunID, &status, &run.Error, &created, &run.Role, &run.Input); err != nil {
			return nil, err
		}
		run.Status = core.RunStatus(status)
		if run.CreatedAt, err = ParseTimestamp(created, "runs.created_at"); err != nil {
			return nil, err
		}
		out = append(out, run)
	}
	return out, rows.Err()
}
