package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"github.com/ycvk/acorn/internal/oak/domain"
)

var _ domain.OwnerStore = (*Store)(nil)

// addOwner (14 to 15) adds the table that holds what Acorn calls the owner.
func addOwner(ctx context.Context, tx *sql.Tx) error {
	_, err := tx.ExecContext(ctx, ownerTable)
	return err
}

// SetOwnerName saves what Acorn calls the owner; an empty name leaves the
// owner unnamed.
func (s *Store) SetOwnerName(ctx context.Context, name string, at time.Time) (domain.OwnerName, error) {
	if at.IsZero() {
		return domain.OwnerName{}, errors.New("set owner name: at is required")
	}
	_, err := s.db.ExecContext(ctx, `INSERT INTO owner (id, name, updated_at) VALUES (1, ?, ?)
		ON CONFLICT(id) DO UPDATE SET name = excluded.name, updated_at = excluded.updated_at`, name, formatTimestamp(at))
	if err != nil {
		return domain.OwnerName{}, fmt.Errorf("set owner name: %w", err)
	}
	return domain.OwnerName{Name: name, UpdatedAt: at}, nil
}

// OwnerName reads what Acorn calls the owner; the zero value when no name was
// ever saved.
func (s *Store) OwnerName(ctx context.Context) (domain.OwnerName, error) {
	var (
		owner domain.OwnerName
		at    string
	)
	err := s.db.QueryRowContext(ctx, `SELECT name, updated_at FROM owner WHERE id = 1`).Scan(&owner.Name, &at)
	if errors.Is(err, sql.ErrNoRows) {
		return domain.OwnerName{}, nil
	}
	if err != nil {
		return domain.OwnerName{}, fmt.Errorf("read owner name: %w", err)
	}
	if owner.UpdatedAt, err = parseTimestamp(at, "owner.updated_at"); err != nil {
		return domain.OwnerName{}, err
	}
	return owner, nil
}
