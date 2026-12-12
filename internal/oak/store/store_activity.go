package store

import (
	"context"
	"fmt"
	"time"

	"github.com/ycvk/acorn/internal/oak/domain"
	kernel "github.com/ycvk/acorn/internal/store"
)

func (s *Store) CountWakesSince(ctx context.Context, since time.Time) (int, error) {
	var n int
	if err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM events WHERE kind = ? AND created_at >= ?`,
		domain.EventWakeFired, kernel.FormatTimestamp(since)).Scan(&n); err != nil {
		return 0, fmt.Errorf("count wakes: %w", err)
	}
	return n, nil
}
