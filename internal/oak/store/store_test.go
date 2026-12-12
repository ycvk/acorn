package store

import (
	"context"
	"database/sql"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/ycvk/acorn/internal/core"
)

func openTestStore(t *testing.T) *Store {
	t.Helper()
	store, err := Open(t.TempDir())
	if err != nil {
		t.Fatalf("open test store: %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })
	return store
}

func countRows(t *testing.T, s *Store, query string, args ...any) int {
	t.Helper()
	var n int
	if err := s.db.QueryRow(query, args...).Scan(&n); err != nil {
		t.Fatalf("%s: %v", query, err)
	}
	return n
}

func openRaw(t *testing.T, dir string) *sql.DB {
	t.Helper()
	db, err := sql.Open("sqlite", filepath.Join(dir, "acorn.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	return db
}

// readLayout reads a layout the kernel store recorded.
func readLayout(t *testing.T, version int) string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("..", "..", "store", "testdata", "schema", fmt.Sprintf("v%d.sql", version)))
	if err != nil {
		t.Fatalf("recorded layout v%d: %v", version, err)
	}
	return string(data)
}

func startSubRun(t *testing.T, s *Store, start core.SubRunStart) core.SubRun {
	t.Helper()
	if start.Limit == 0 {
		start.Limit = 3
	}
	if start.CreatedAt.IsZero() {
		start.CreatedAt = time.Date(2026, 11, 3, 8, 0, 0, 0, time.UTC)
	}
	if start.Input == "" {
		start.Input = "[brief]\nObjective: " + start.Brief.Objective
	}
	sub, err := s.StartSubRun(context.Background(), start)
	if err != nil {
		t.Fatalf("start sub-run %+v: %v", start, err)
	}
	return sub
}
