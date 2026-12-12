package store

import (
	"context"
	"database/sql"
	"errors"
	"time"

	kernel "github.com/ycvk/acorn/internal/store"
)

// RecoverCommitmentClaims releases claims whose run never reached the binding
// step. A late starter then fails its state check before it can invoke a model.
func (s *Store) RecoverCommitmentClaims(ctx context.Context, now time.Time) error {
	if now.IsZero() {
		return errors.New("recover commitment claims requires now")
	}
	return s.Transaction(ctx, func(tx *sql.Tx) error {
		cutoff := kernel.FormatTimestamp(now.Add(-5 * time.Minute))
		if _, err := tx.ExecContext(ctx, `UPDATE commitments SET state='scheduled',wake_at=?,updated_at=? WHERE state='due' AND id IN(SELECT commitment_id FROM commitment_occurrences WHERE state='claimed' AND updated_at<=?)`, kernel.FormatTimestamp(now), kernel.FormatTimestamp(now), cutoff); err != nil {
			return err
		}
		_, err := tx.ExecContext(ctx, `UPDATE commitment_occurrences SET state='start_failed',updated_at=? WHERE state='claimed' AND updated_at<=?`, kernel.FormatTimestamp(now), cutoff)
		return err
	})
}
