package store

import (
	"context"
	"errors"
	"testing"

	"github.com/ycvk/acorn/internal/core"
)

func countRows(t *testing.T, s *Store, query string, args ...any) int {
	t.Helper()
	var n int
	if err := s.db.QueryRow(query, args...).Scan(&n); err != nil {
		t.Fatalf("%s: %v", query, err)
	}
	return n
}

func TestDeleteThreadRefusesARunningRun(t *testing.T) {
	s := openTestStore(t)
	ctx := context.Background()
	if _, err := s.CreateSession(ctx, "session_busy", ""); err != nil {
		t.Fatal(err)
	}
	if err := s.CreateRun(ctx, core.RunCreateParams{RunID: "run_busy", SessionID: "session_busy", TurnIndex: 1, Input: "working"}); err != nil {
		t.Fatal(err)
	}
	if err := s.DeleteThread(ctx, "session_busy"); !errors.Is(err, core.ErrThreadBusy) {
		t.Fatalf("err = %v", err)
	}
	if got := countRows(t, s, `SELECT COUNT(*) FROM runs WHERE run_id = 'run_busy'`); got != 1 {
		t.Fatalf("busy thread lost its run")
	}
}
