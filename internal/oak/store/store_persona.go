package store

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"

	"github.com/ycvk/acorn/internal/oak/domain"
	kernel "github.com/ycvk/acorn/internal/store"
)

// WritePersona stores a new persona revision on top of the current one.
func (s *Store) WritePersona(ctx context.Context, w domain.PersonaWrite) (domain.PersonaRevision, error) {
	if strings.TrimSpace(w.Content) == "" || w.At.IsZero() {
		return domain.PersonaRevision{}, errors.New("write persona: content and at are required")
	}
	switch w.Author {
	case domain.PersonaAuthorOwner, domain.PersonaAuthorRelease:
	default:
		return domain.PersonaRevision{}, fmt.Errorf("write persona: unknown author %q", w.Author)
	}
	sum := sha256.Sum256([]byte(w.Content))
	revision := domain.PersonaRevision{Content: w.Content, SHA256: hex.EncodeToString(sum[:]), Author: w.Author, DeviceID: w.DeviceID, At: w.At}
	err := s.Transaction(ctx, func(tx *sql.Tx) error {
		var current int64
		if err := tx.QueryRowContext(ctx, `SELECT COALESCE(MAX(revision), 0) FROM persona_revisions`).Scan(&current); err != nil {
			return err
		}
		if current != w.BaseRevision {
			return fmt.Errorf("%w: the persona is at revision %d, not %d", domain.ErrPersonaConflict, current, w.BaseRevision)
		}
		revision.Revision = current + 1
		_, err := tx.ExecContext(ctx, `INSERT INTO persona_revisions (revision, content, content_sha256, author, device_id, at) VALUES (?, ?, ?, ?, ?, ?)`,
			revision.Revision, revision.Content, revision.SHA256, string(revision.Author), revision.DeviceID, kernel.FormatTimestamp(revision.At))
		return err
	})
	if err != nil {
		return domain.PersonaRevision{}, fmt.Errorf("write persona: %w", err)
	}
	return revision, nil
}

func (s *Store) Persona(ctx context.Context) (domain.PersonaRevision, error) {
	revisions, err := queryPersonaRevisions(ctx, s.db, `content`, ` ORDER BY revision DESC LIMIT 1`)
	if err != nil {
		return domain.PersonaRevision{}, fmt.Errorf("read persona: %w", err)
	}
	if len(revisions) == 0 {
		return domain.PersonaRevision{}, fmt.Errorf("%w: no persona has been saved", domain.ErrPersonaNotFound)
	}
	return revisions[0], nil
}

func (s *Store) PersonaRevisions(ctx context.Context) ([]domain.PersonaRevision, error) {
	revisions, err := queryPersonaRevisions(ctx, s.db, `''`, ` ORDER BY revision DESC`)
	if err != nil {
		return nil, fmt.Errorf("list persona revisions: %w", err)
	}
	return revisions, nil
}

func (s *Store) PersonaRevision(ctx context.Context, revision int64) (domain.PersonaRevision, error) {
	revisions, err := queryPersonaRevisions(ctx, s.db, `content`, ` WHERE revision = ?`, revision)
	if err != nil {
		return domain.PersonaRevision{}, fmt.Errorf("read persona revision %d: %w", revision, err)
	}
	if len(revisions) == 0 {
		return domain.PersonaRevision{}, fmt.Errorf("%w: revision %d", domain.ErrPersonaNotFound, revision)
	}
	return revisions[0], nil
}

// queryPersonaRevisions reads revisions with content as the selected content
// expression; tail filters and orders them.
func queryPersonaRevisions(ctx context.Context, q kernel.Querier, content, tail string, args ...any) ([]domain.PersonaRevision, error) {
	rows, err := q.QueryContext(ctx, `SELECT revision, `+content+`, content_sha256, author, device_id, at FROM persona_revisions`+tail, args...)
	if err != nil {
		return nil, err
	}
	revisions := []domain.PersonaRevision{}
	err = scanRows(rows, func(scan func(...any) error) error {
		var (
			revision   domain.PersonaRevision
			author, at string
		)
		if err := scan(&revision.Revision, &revision.Content, &revision.SHA256, &author, &revision.DeviceID, &at); err != nil {
			return err
		}
		revision.Author = domain.PersonaAuthor(author)
		var err error
		if revision.At, err = kernel.ParseTimestamp(at, "persona_revisions.at"); err != nil {
			return err
		}
		revisions = append(revisions, revision)
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("scan persona revisions: %w", err)
	}
	return revisions, nil
}
