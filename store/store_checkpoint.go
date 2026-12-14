package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
)

func (s *Store) LoadCheckpoint(ctx context.Context, checkpointID string) ([]byte, bool, error) {
	var data []byte
	err := s.db.QueryRowContext(ctx, `SELECT data FROM agent_checkpoints WHERE checkpoint_id = ?`, checkpointID).Scan(&data)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, fmt.Errorf("load checkpoint %s: %w", checkpointID, err)
	}
	return data, true, nil
}

func (s *Store) DeleteCheckpoint(ctx context.Context, checkpointID string) error {
	if _, err := s.db.ExecContext(ctx, `DELETE FROM agent_checkpoints WHERE checkpoint_id = ?`, checkpointID); err != nil {
		return fmt.Errorf("delete checkpoint %s: %w", checkpointID, err)
	}
	return nil
}
