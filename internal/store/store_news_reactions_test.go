package store

import (
	"context"
	"testing"

	"github.com/ycvk/acorn/internal/core"
)

func TestRunWokenTellsWakeInputsFromTheOwners(t *testing.T) {
	s := openTestStore(t)
	ctx := context.Background()
	if _, err := s.CreateSession(ctx, "thread_1", "chat"); err != nil {
		t.Fatal(err)
	}
	for _, run := range []struct{ id, role string }{{"run_owner", "user"}, {"run_night", core.MessageRoleWake}} {
		if err := s.CreateRun(ctx, core.RunCreateParams{RunID: run.id, SessionID: "thread_1", Input: "x"}); err != nil {
			t.Fatal(err)
		}
		if _, err := s.AppendSessionMessage(ctx, "thread_1", 0, run.role, "x", run.id); err != nil {
			t.Fatal(err)
		}
	}
	for runID, want := range map[string]bool{"run_owner": false, "run_night": true, "run_missing": false} {
		if got, err := s.RunWoken(ctx, runID); err != nil || got != want {
			t.Errorf("%s woken = %t, %v", runID, got, err)
		}
	}
}
