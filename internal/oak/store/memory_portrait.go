package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/ycvk/acorn/internal/core"
	"github.com/ycvk/acorn/internal/oak/domain"
	"github.com/ycvk/acorn/internal/redact"
	kernel "github.com/ycvk/acorn/internal/store"
)

// A fragment excluded after a line was written hides it; a line written later
// read its source without the fragment.
const portraitLineVisible = `NOT EXISTS(SELECT 1 FROM portrait_line_sources s JOIN memory_exclusions x ON x.source_id=s.source_id WHERE s.line_id=l.id AND (x.quote='' OR x.epoch>l.epoch))`

func (s *Store) Portrait(ctx context.Context) ([]domain.PortraitLine, error) {
	rows, err := s.read.QueryContext(ctx, `SELECT l.id,l.content,l.state,l.created_at,l.removed_at,
 (SELECT json_group_array(s.source_id) FROM (SELECT source_id FROM portrait_line_sources WHERE line_id=l.id ORDER BY rowid) s)
 FROM portrait_lines l WHERE `+portraitLineVisible+` ORDER BY l.state='removed',l.position,l.id`)
	if err != nil {
		return nil, err
	}
	var lines []domain.PortraitLine
	err = scanRows(rows, func(scan func(...any) error) error {
		var line domain.PortraitLine
		var created, removed, sources string
		if err := scan(&line.ID, &line.Content, &line.State, &created, &removed, &sources); err != nil {
			return err
		}
		var err error
		if line.CreatedAt, err = kernel.ParseTimestamp(created, "portrait_lines.created_at"); err != nil {
			return err
		}
		if line.RemovedAt, err = kernel.ParseOptionalTime(removed, "portrait_lines.removed_at"); err != nil {
			return err
		}
		if err := json.Unmarshal([]byte(sources), &line.SourceIDs); err != nil {
			return fmt.Errorf("portrait line %d sources: %w", line.ID, err)
		}
		lines = append(lines, line)
		return nil
	})
	return lines, err
}

func (s *Store) QueuePortrait(ctx context.Context, version string, now time.Time) error {
	return enqueueMemoryJob(ctx, s.db, domain.PortraitOperation, domain.PortraitObject, version, now)
}

func (s *Store) PortraitRefreshedAt(ctx context.Context) (time.Time, error) {
	var at string
	if err := s.read.QueryRowContext(ctx, `SELECT COALESCE(MAX(completed_at),'') FROM memory_jobs WHERE operation=? AND state='done'`, domain.PortraitOperation).Scan(&at); err != nil {
		return time.Time{}, err
	}
	return kernel.ParseOptionalTime(at, "memory_jobs.completed_at")
}

// CommitPortrait checks the lease and that every source is still there to
// cite, writes the lines in their order and finishes the refresh. A refresh
// queued after this one, as by the owner withdrawing a memory while this one
// ran, means it read what has since changed: it finishes without writing,
// and the later refresh writes the portrait.
func (s *Store) CommitPortrait(ctx context.Context, m domain.PortraitMutation) error {
	if m.Now.IsZero() {
		return errors.New("portrait mutation requires now")
	}
	if m.Lease.Operation != domain.PortraitOperation {
		return fmt.Errorf("portrait mutation lease is a %q job", m.Lease.Operation)
	}
	return s.Transaction(ctx, func(tx *sql.Tx) error {
		if err := validateMemoryLease(ctx, tx, m.Lease, m.Now); err != nil {
			return err
		}
		var later int
		if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM memory_jobs WHERE operation=? AND state='pending' AND id>?`, domain.PortraitOperation, m.Lease.ID).Scan(&later); err != nil {
			return err
		}
		if later > 0 {
			return finishMemoryJob(ctx, tx, m.Lease, "", m.Now)
		}
		if _, err := tx.ExecContext(ctx, `DELETE FROM portrait_line_sources WHERE line_id IN(SELECT id FROM portrait_lines WHERE state='shown')`); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `DELETE FROM portrait_lines WHERE state='shown'`); err != nil {
			return err
		}
		for i, line := range m.Lines {
			content := strings.TrimSpace(line.Content)
			if content == "" {
				return fmt.Errorf("portrait line %d is empty", i+1)
			}
			if spans := redact.Find(content); len(spans) > 0 {
				return fmt.Errorf("%w: %s in portrait line %d", domain.ErrMemoryCredential, spans[0].Kind, i+1)
			}
			if len(line.SourceIDs) == 0 {
				return fmt.Errorf("portrait line %d cites no source", i+1)
			}
			res, err := tx.ExecContext(ctx, `INSERT INTO portrait_lines(position,content,state,epoch,created_at) VALUES(?,?,'shown',?,?)`, i, content, m.Lease.Epoch, kernel.FormatTimestamp(m.Now))
			if err != nil {
				return err
			}
			id, err := res.LastInsertId()
			if err != nil {
				return err
			}
			for _, source := range line.SourceIDs {
				if _, err := kernel.LoadSource(ctx, tx, source, kernel.SourceMemory, readSource); err != nil {
					return fmt.Errorf("portrait line %d: %w", i+1, err)
				}
				if _, err := tx.ExecContext(ctx, `INSERT OR IGNORE INTO portrait_line_sources(line_id,source_id) VALUES(?,?)`, id, source); err != nil {
					return err
				}
			}
		}
		return finishMemoryJob(ctx, tx, m.Lease, "", m.Now)
	})
}

// RemovePortraitLine keeps the line as removed, so a refresh does not write
// it again.
func (s *Store) RemovePortraitLine(ctx context.Context, id int64, now time.Time) error {
	res, err := s.db.ExecContext(ctx, `UPDATE portrait_lines AS l SET state='removed',removed_at=? WHERE l.id=? AND l.state='shown' AND `+portraitLineVisible, kernel.FormatTimestamp(now), id)
	if err != nil {
		return err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return err
	}
	if n == 0 {
		return fmt.Errorf("%w: %d", domain.ErrPortraitLineNotFound, id)
	}
	return nil
}

func (s *Store) OwnerMemorySources(ctx context.Context, since time.Time, limit int) ([]core.MemorySource, error) {
	if limit <= 0 {
		return nil, fmt.Errorf("owner memory sources limit %d must be positive", limit)
	}
	rows, err := s.read.QueryContext(ctx, `SELECT m.id FROM memory_sources m WHERE m.speaker='owner' AND m.kind<>? AND m.recorded_at>=?
 AND NOT EXISTS(SELECT 1 FROM memory_exclusions x WHERE x.source_id=m.id AND x.quote='') ORDER BY m.recorded_at DESC,m.id LIMIT ?`, core.MemoryRequestSource, kernel.FormatTimestamp(since), limit)
	if err != nil {
		return nil, err
	}
	ids, err := stringRows(rows)
	if err != nil {
		return nil, err
	}
	return kernel.ResolveSources(ctx, s.read, ids, kernel.SourceMemory, readSource)
}

// withdrawPortraitLines deletes the shown lines that cite a source of the
// withdrawn memory r and queues a refresh without them, or, with no such
// line, one that overtakes a refresh running now. Lines the owner removed
// stay removed.
func withdrawPortraitLines(ctx context.Context, tx *sql.Tx, r domain.MemoryRecord, now time.Time) error {
	sources, err := json.Marshal(r.SourceIDs)
	if err != nil {
		return err
	}
	rows, err := tx.QueryContext(ctx, `SELECT DISTINCT l.id FROM portrait_lines l JOIN portrait_line_sources s ON s.line_id=l.id
 WHERE l.state='shown' AND s.source_id IN(SELECT value FROM json_each(?))`, string(sources))
	if err != nil {
		return err
	}
	var lines []int64
	if err := scanRows(rows, func(scan func(...any) error) error {
		var id int64
		if err := scan(&id); err != nil {
			return err
		}
		lines = append(lines, id)
		return nil
	}); err != nil {
		return err
	}
	version := fmt.Sprintf("withdraw:%s:%d", r.ID, r.Revision)
	if len(lines) == 0 {
		// A refresh running now may have read the memory; the one queued
		// here overtakes it.
		var running int
		if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM memory_jobs WHERE operation=? AND state='running'`, domain.PortraitOperation).Scan(&running); err != nil || running == 0 {
			return err
		}
		return enqueueMemoryJob(ctx, tx, domain.PortraitOperation, domain.PortraitObject, version, now)
	}
	ids, err := json.Marshal(lines)
	if err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM portrait_line_sources WHERE line_id IN(SELECT value FROM json_each(?))`, string(ids)); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM portrait_lines WHERE id IN(SELECT value FROM json_each(?))`, string(ids)); err != nil {
		return err
	}
	return enqueueMemoryJob(ctx, tx, domain.PortraitOperation, domain.PortraitObject, version, now)
}

// forgetPortrait deletes the lines, removed ones included, that cite a source
// excluded at epoch, and queues a refresh without them when a shown line goes.
func forgetPortrait(ctx context.Context, tx *sql.Tx, epoch int64, now time.Time) error {
	cited := `SELECT s.line_id FROM portrait_line_sources s JOIN memory_exclusions x ON x.source_id=s.source_id WHERE x.epoch=?`
	var shown int
	if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM portrait_lines WHERE state='shown' AND id IN(`+cited+`)`, epoch).Scan(&shown); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM portrait_line_sources WHERE line_id IN(`+cited+`)`, epoch); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM portrait_lines WHERE NOT EXISTS(SELECT 1 FROM portrait_line_sources s WHERE s.line_id=portrait_lines.id)`); err != nil {
		return err
	}
	if shown == 0 {
		return nil
	}
	return enqueueMemoryJob(ctx, tx, domain.PortraitOperation, domain.PortraitObject, fmt.Sprintf("forget:%d", epoch), now)
}
