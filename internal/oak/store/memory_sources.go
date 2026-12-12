package store

import (
	"context"

	"github.com/ycvk/acorn/internal/core"
	"github.com/ycvk/acorn/internal/oak/domain"
	kernel "github.com/ycvk/acorn/internal/store"
)

// Unfinished jobs are few; the unary plus keeps the planner on the state index.
const memoryPendingSourcesWhere = `+j.operation='extract' AND j.state IN ('pending','running','failed') AND NOT EXISTS(SELECT 1 FROM memory_exclusions x WHERE x.source_id=s.id AND x.quote='')`

func (s *Store) PendingMemorySources(ctx context.Context, query domain.MemoryQuery) ([]core.MemorySource, int, error) {
	where := memoryPendingSourcesWhere
	args := []any{}
	if query.SessionID != "" {
		where += " AND s.session_id=?"
		args = append(args, query.SessionID)
	}
	if !query.From.IsZero() {
		where += " AND s.recorded_at>=?"
		args = append(args, kernel.FormatTimestamp(query.From))
	}
	if !query.To.IsZero() {
		where += " AND s.recorded_at<?"
		args = append(args, kernel.FormatTimestamp(query.To))
	}
	var count int
	if err := s.read.QueryRowContext(ctx, `SELECT COUNT(*) FROM memory_jobs j JOIN memory_sources s ON s.id=j.object_id WHERE `+where, args...).Scan(&count); err != nil {
		return nil, 0, err
	}
	rows, err := s.read.QueryContext(ctx, `SELECT s.id FROM memory_jobs j JOIN memory_sources s ON s.id=j.object_id WHERE `+where+` ORDER BY s.recorded_at DESC LIMIT 100`, args...)
	if err != nil {
		return nil, 0, err
	}
	ids, err := stringRows(rows)
	if err != nil {
		return nil, 0, err
	}
	sources, err := kernel.ResolveSources(ctx, s.read, ids, kernel.SourceMemory, readSource)
	if err != nil {
		return nil, 0, err
	}
	return sources, count, nil
}

// readSource reads the knowledge note revisions and watch items memory cites.
func readSource(ctx context.Context, q kernel.Querier, source core.MemorySource) (string, bool, error) {
	var content string
	switch source.Kind {
	case "knowledge":
		err := q.QueryRowContext(ctx, `SELECT body FROM knowledge_revisions WHERE path=? AND revision=?`, source.ObjectID, source.Version).Scan(&content)
		return content, true, err
	case "watch":
		err := q.QueryRowContext(ctx, `SELECT title||char(10)||url||char(10)||summary FROM watch_items WHERE id=?`, source.ObjectID).Scan(&content)
		return content, true, err
	}
	return "", false, nil
}
