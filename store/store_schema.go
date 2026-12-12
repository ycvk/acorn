package store

import (
	"database/sql"
	"errors"
	"fmt"
	"strings"
)

// configure puts the database file in WAL mode.
func (s *Store) configure() error {
	mode, err := s.journalMode()
	if err != nil {
		return err
	}
	if strings.EqualFold(mode, "wal") {
		return nil
	}
	row := s.db.QueryRow(`PRAGMA journal_mode = WAL;`)
	var applied string
	if err := row.Scan(&applied); err != nil {
		return fmt.Errorf("configure sqlite pragma %q: %w", `PRAGMA journal_mode = WAL;`, err)
	}
	if !strings.EqualFold(strings.TrimSpace(applied), "wal") {
		return fmt.Errorf("configure sqlite pragma %q: applied mode %q", `PRAGMA journal_mode = WAL;`, applied)
	}
	return nil
}

func (s *Store) journalMode() (string, error) {
	row := s.db.QueryRow(`PRAGMA journal_mode;`)
	var mode string
	if err := row.Scan(&mode); err != nil {
		return "", fmt.Errorf("query sqlite pragma %q: %w", `PRAGMA journal_mode;`, err)
	}
	return strings.TrimSpace(mode), nil
}

// RollbackOnErr rolls back a transaction if the surrounding function returned
// an error, swallowing the benign ErrTxDone that fires after a successful Commit.
func RollbackOnErr(tx *sql.Tx, err *error, label string) {
	rollbackErr := tx.Rollback()
	if rollbackErr != nil && !errors.Is(rollbackErr, sql.ErrTxDone) {
		*err = errors.Join(*err, fmt.Errorf("%s rollback: %w", label, rollbackErr))
	}
}
