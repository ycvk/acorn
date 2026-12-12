package store

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/ycvk/acorn/internal/core"
	"github.com/ycvk/acorn/internal/oak/domain"
)

// The model usage of a sub-run counts toward the autonomous budget when the
// run that delegated it woke itself.
func TestSubRunsOfWokenRunsAreAutonomous(t *testing.T) {
	ctx := context.Background()
	s := openTestStore(t)
	if _, err := s.CreateSession(ctx, "chat", "夜思"); err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"woken", "owner"} {
		if err := s.CreateRun(ctx, core.RunCreateParams{RunID: id, SessionID: "chat", Input: id}); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := s.AppendEvent(ctx, "woken", domain.EventWakeFired, map[string]any{"routine": "night"}); err != nil {
		t.Fatal(err)
	}
	startSubRun(t, s, core.SubRunStart{RunID: "sub_woken", ParentRunID: "woken", Brief: core.SubRunBrief{Objective: "查"}})
	startSubRun(t, s, core.SubRunStart{RunID: "sub_owner", ParentRunID: "owner", Brief: core.SubRunBrief{Objective: "查"}})
	for run, tokens := range map[string]int{"woken": 100, "sub_woken": 20, "owner": 1000, "sub_owner": 3} {
		if _, err := s.AppendEvent(ctx, run, core.EventModelUsage, map[string]any{"reported": true, "total_tokens": tokens}); err != nil {
			t.Fatal(err)
		}
	}
	report, err := s.UsageReport(ctx, time.Now().Add(-time.Hour))
	if err != nil || report.AutonomousTokens != 120 || report.TotalTokens != 1123 {
		t.Fatalf("usage = %+v, %v", report, err)
	}
	if err := s.ReserveMemoryUsage(ctx, domain.MemoryUsage{ID: "m1", Operation: "recall", Budget: "autonomous", InputTokens: 30, CreatedAt: time.Now()}, 140, time.Now().Add(-time.Hour)); !errors.Is(err, domain.ErrMemoryBudget) {
		t.Fatalf("reserve past the budget that counts sub-runs = %v", err)
	}
}
