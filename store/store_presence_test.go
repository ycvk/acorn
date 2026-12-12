package store

import (
	"context"
	"testing"

	_ "modernc.org/sqlite"
)

func TestContextSnapshotIsIdempotent(t *testing.T) {
	s := openTestStore(t)
	ctx := context.Background()
	for range 2 {
		if err := s.SaveContextSnapshot(ctx, "h1", "<presence/>"); err != nil {
			t.Fatalf("save: %v", err)
		}
	}
	var n int
	if err := s.db.QueryRow(`SELECT COUNT(*) FROM context_snapshots`).Scan(&n); err != nil || n != 1 {
		t.Fatalf("snapshots = %d err=%v", n, err)
	}
}
