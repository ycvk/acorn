package store

import (
	"context"
	"fmt"
	"time"
)

func (s *Store) SaveContextSnapshot(ctx context.Context, hash, content string) error {
	if _, err := s.db.ExecContext(ctx,
		`INSERT OR IGNORE INTO context_snapshots(hash, content, created_at) VALUES(?, ?, ?)`,
		hash, content, FormatTimestamp(time.Now().UTC())); err != nil {
		return fmt.Errorf("save context snapshot %s: %w", hash, err)
	}
	return nil
}
