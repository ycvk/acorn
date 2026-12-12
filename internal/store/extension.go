package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/ycvk/acorn/internal/core"
)

// Extension is what the layer above the kernel adds to its store. The store
// calls it inside the transaction that deletes a thread or excludes sources,
// and when it reads a source of a kind the kernel does not own.
type Extension struct {
	// PurgeThread deletes the rows a deleted thread and its runs left in the
	// extension's tables.
	PurgeThread func(ctx context.Context, tx *sql.Tx, threadID string, runIDs []string) error
	// SourcesExcluded removes what the extension derived from the excluded
	// sources and the records the exclusion names, and reports the records it
	// excluded.
	SourcesExcluded func(ctx context.Context, tx *sql.Tx, excluded Excluded) ([]string, error)
	// ReadSource reads the content of a source of a kind the extension owns;
	// ok is false for the other kinds.
	ReadSource SourceReader
}

// SourceReader reads the content of a source of a kind its owner registers.
type SourceReader func(ctx context.Context, q Querier, source core.MemorySource) (content string, ok bool, err error)

// SourceExclusion is an owner request to exclude whole sources, quoted
// fragments of sources and the derived records it names.
type SourceExclusion struct {
	RequestSourceID string
	Reason          string
	Now             time.Time
	SourceIDs       []string
	Fragments       []core.MemoryExcludedFragment
	RecordIDs       []string
}

// Excluded is an exclusion the store has written, as the extension sees it.
type Excluded struct {
	Epoch   int64
	Request SourceExclusion
}

// ExcludeSources excludes the requested sources and fragments, the request
// source itself and every source derived from an excluded one under a new
// epoch, drops the thread summaries that covered them and lets the extension
// remove what it derived. It reports the records and sources this request
// excluded.
func (s *Store) ExcludeSources(ctx context.Context, tx *sql.Tx, request SourceExclusion) (core.MemoryForgotten, error) {
	var forgotten core.MemoryForgotten
	if request.Now.IsZero() || request.Reason == "" || request.RequestSourceID == "" || (len(request.RecordIDs) == 0 && len(request.SourceIDs) == 0 && len(request.Fragments) == 0) {
		return forgotten, errors.New("forget requires owner source, reason, now and targets")
	}
	if len(request.RecordIDs) > 0 && s.ext.SourcesExcluded == nil {
		return forgotten, errors.New("exclusion names records and the store has no extension to exclude them")
	}
	owner, err := LoadSource(ctx, tx, request.RequestSourceID, SourceStored, s.ext.ReadSource)
	if err != nil {
		return forgotten, err
	}
	if owner.Speaker != "owner" {
		return forgotten, errors.New("forget requires an owner request")
	}
	epoch, err := Epoch(ctx, tx)
	if err != nil {
		return forgotten, err
	}
	epoch++
	if _, err := tx.ExecContext(ctx, `UPDATE memory_state SET epoch=?,request_run_id=? WHERE id=1`, epoch, owner.RunID); err != nil {
		return forgotten, err
	}
	var fragments []core.MemoryExcludedFragment
	for _, id := range request.SourceIDs {
		var known int
		if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM memory_sources WHERE id=?`, id).Scan(&known); err != nil {
			return forgotten, err
		}
		if known == 0 {
			return forgotten, fmt.Errorf("%w: source %s", core.ErrMemoryNotFound, id)
		}
		fragments = append(fragments, core.MemoryExcludedFragment{SourceID: id})
	}
	fragments = append(fragments, request.Fragments...)
	fragments = append(fragments, core.MemoryExcludedFragment{SourceID: request.RequestSourceID})
	for _, f := range fragments {
		if err := insertMemoryExclusion(ctx, tx, f, request, epoch); err != nil {
			return forgotten, err
		}
	}
	// Derived messages and summaries inherit their input source dependencies.
	// Sources derived so far read what this request excludes, so they go
	// whole, also when the request quotes them too. Sources derived after an
	// earlier fragment exclusion read their parent without it and stay.
	rows, err := tx.QueryContext(ctx, `WITH RECURSIVE affected(id) AS(SELECT source_id FROM memory_exclusions WHERE epoch=? UNION SELECT l.source_id FROM memory_source_links l JOIN affected a ON l.parent_id=a.id) SELECT DISTINCT l.source_id FROM memory_source_links l JOIN affected a ON l.parent_id=a.id`, epoch)
	if err != nil {
		return forgotten, err
	}
	affected, err := stringRows(rows)
	if err != nil {
		return forgotten, err
	}
	for _, id := range affected {
		if slices.ContainsFunc(fragments, func(f core.MemoryExcludedFragment) bool { return f.SourceID == id && f.Quote == "" }) {
			continue
		}
		if err := insertMemoryExclusion(ctx, tx, core.MemoryExcludedFragment{SourceID: id}, request, epoch); err != nil {
			return forgotten, err
		}
	}
	if s.ext.SourcesExcluded != nil {
		if forgotten.RecordIDs, err = s.ext.SourcesExcluded(ctx, tx, Excluded{Epoch: epoch, Request: request}); err != nil {
			return forgotten, err
		}
	}
	// Every summary covers at least one source, so a summary left without
	// sources is one that covered a source this request excludes.
	if _, err := tx.ExecContext(ctx, `DELETE FROM thread_summary_sources WHERE session_id IN(SELECT s.session_id FROM thread_summary_sources s JOIN memory_exclusions x ON x.source_id=s.source_id WHERE x.epoch=?)`, epoch); err != nil {
		return forgotten, err
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM thread_summaries WHERE NOT EXISTS(SELECT 1 FROM thread_summary_sources s WHERE s.session_id=thread_summaries.session_id)`); err != nil {
		return forgotten, err
	}
	rows, err = tx.QueryContext(ctx, `SELECT DISTINCT source_id FROM memory_exclusions WHERE epoch=? ORDER BY source_id`, epoch)
	if err != nil {
		return forgotten, err
	}
	forgotten.SourceIDs, err = stringRows(rows)
	return forgotten, err
}

func insertMemoryExclusion(ctx context.Context, q Querier, f core.MemoryExcludedFragment, r SourceExclusion, epoch int64) error {
	_, err := q.ExecContext(ctx, `INSERT OR IGNORE INTO memory_exclusions(epoch,source_id,quote,request_source_id,reason,created_at) VALUES(?,?,?,?,?,?)`, epoch, f.SourceID, f.Quote, r.RequestSourceID, r.Reason, FormatTimestamp(r.Now))
	return err
}

// MemoryExclusions reports the current epoch, the excluded sources and
// fragments, and the runs that read a source before its exclusion with their
// sub-runs.
func (s *Store) MemoryExclusions(ctx context.Context) (core.MemoryExclusion, error) {
	var out core.MemoryExclusion
	err := s.read.QueryRowContext(ctx, `SELECT epoch,request_run_id FROM memory_state WHERE id=1`).Scan(&out.Epoch, &out.RequestRunID)
	if err != nil {
		return out, err
	}
	rows, err := s.read.QueryContext(ctx, `SELECT source_id,quote FROM memory_exclusions ORDER BY id`)
	if err != nil {
		return out, err
	}
	if err := scanRows(rows, func(scan func(...any) error) error {
		var f core.MemoryExcludedFragment
		if err := scan(&f.SourceID, &f.Quote); err != nil {
			return err
		}
		out.Fragments = append(out.Fragments, f)
		out.SourceIDs = append(out.SourceIDs, f.SourceID)
		if f.Quote != "" {
			out.Quotes = append(out.Quotes, f.Quote)
		}
		return nil
	}); err != nil {
		return out, err
	}
	// The affected runs read an excluded source before its exclusion; a run
	// that reads a partly excluded source later sees it without the fragment.
	// The sub-runs of an affected run work from what it read.
	rows, err = s.read.QueryContext(ctx, `WITH affected(run_id) AS(SELECT r.run_id FROM context_snapshot_refs r WHERE EXISTS(SELECT 1 FROM memory_exclusions x WHERE x.source_id=r.source_id AND x.epoch>r.epoch))
 SELECT run_id FROM affected UNION SELECT s.run_id FROM sub_runs s JOIN affected a ON a.run_id=s.parent_run_id`)
	if err != nil {
		return out, err
	}
	out.RunIDs, err = stringRows(rows)
	out.SourceIDs = UniqueStrings(out.SourceIDs)
	out.Quotes = UniqueStrings(out.Quotes)
	return out, err
}
