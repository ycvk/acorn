package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"

	"github.com/ycvk/acorn/internal/core"
)

func (s *Store) SaveThreadSummary(ctx context.Context, summary core.ThreadSummary) error {
	if summary.SessionID == "" || summary.Content == "" || summary.ThroughMessageID <= 0 || len(summary.SourceIDs) == 0 || summary.UpdatedAt.IsZero() {
		return errors.New("thread summary requires session, content, through_message_id, sources and updated_at")
	}
	return s.Transaction(ctx, func(tx *sql.Tx) error {
		epoch, err := Epoch(ctx, tx)
		if err != nil {
			return err
		}
		if epoch != summary.Epoch {
			return core.ErrMemoryExcluded
		}
		for _, id := range summary.SourceIDs {
			if _, err := LoadSource(ctx, tx, id, SourceMemory, s.ext.ReadSource); err != nil {
				return err
			}
		}
		result, err := tx.ExecContext(ctx, `INSERT INTO thread_summaries(session_id,through_message_id,epoch,content,updated_at) VALUES(?,?,?,?,?) ON CONFLICT(session_id) DO UPDATE SET through_message_id=excluded.through_message_id,epoch=excluded.epoch,content=excluded.content,updated_at=excluded.updated_at WHERE thread_summaries.through_message_id<=excluded.through_message_id`, summary.SessionID, summary.ThroughMessageID, summary.Epoch, summary.Content, FormatTimestamp(summary.UpdatedAt))
		if err != nil {
			return err
		}
		n, err := result.RowsAffected()
		if err != nil {
			return err
		}
		if n != 1 {
			return core.ErrMemoryConflict
		}
		if _, err := tx.ExecContext(ctx, `DELETE FROM thread_summary_sources WHERE session_id=?`, summary.SessionID); err != nil {
			return err
		}
		for _, id := range UniqueStrings(summary.SourceIDs) {
			if _, err := tx.ExecContext(ctx, `INSERT INTO thread_summary_sources(session_id,source_id) VALUES(?,?)`, summary.SessionID, id); err != nil {
				return err
			}
		}
		return nil
	})
}

// LoadThreadSummary reads a summary that no exclusion reaches: a summary read
// its sources without the fragments excluded before it was written.
func (s *Store) LoadThreadSummary(ctx context.Context, sessionID string) (*core.ThreadSummary, error) {
	var out core.ThreadSummary
	var sourceJSON, updated string
	err := s.db.QueryRowContext(ctx, `SELECT t.session_id,t.through_message_id,t.epoch,t.content,
 (SELECT json_group_array(s.source_id) FROM (SELECT source_id FROM thread_summary_sources WHERE session_id=t.session_id ORDER BY rowid) s),t.updated_at
 FROM thread_summaries t WHERE t.session_id=? AND NOT EXISTS(SELECT 1 FROM thread_summary_sources s JOIN memory_exclusions x ON x.source_id=s.source_id WHERE s.session_id=t.session_id AND (x.quote='' OR x.epoch>t.epoch))`, sessionID).Scan(&out.SessionID, &out.ThroughMessageID, &out.Epoch, &out.Content, &sourceJSON, &updated)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if err := json.Unmarshal([]byte(sourceJSON), &out.SourceIDs); err != nil {
		return nil, err
	}
	if out.UpdatedAt, err = ParseTimestamp(updated, "thread_summaries.updated_at"); err != nil {
		return nil, err
	}
	return &out, nil
}
