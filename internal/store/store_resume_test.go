package store

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/ycvk/acorn/internal/core"
)

// A thread is listed by how its newest own run ended; sub-runs are left out,
// and each run comes with the message it began from.
func TestThreadsAreReadByTheirNewestOwnRun(t *testing.T) {
	ctx := context.Background()
	s := openTestStore(t)
	quit := core.ErrShuttingDown.Error()
	start := func(thread, runID, role, input string) {
		t.Helper()
		if err := s.CreateRun(ctx, core.RunCreateParams{RunID: runID, SessionID: thread, TurnIndex: 1, Input: input}); err != nil {
			t.Fatal(err)
		}
		if _, err := s.AppendSessionMessage(ctx, thread, 1, role, input, runID); err != nil {
			t.Fatal(err)
		}
	}
	fail := func(runID, errText string) {
		t.Helper()
		if _, _, err := s.FinishRun(ctx, core.RunEnd{RunID: runID, Status: core.RunStatusFailed, Error: errText, Event: "run.failed"}); err != nil {
			t.Fatal(err)
		}
	}
	for _, thread := range []string{"cut", "done", "broken"} {
		if _, err := s.CreateSession(ctx, thread, thread); err != nil {
			t.Fatal(err)
		}
	}
	start("cut", "cut_1", core.MessageRoleUser, "整理下载目录")
	fail("cut_1", quit)
	start("cut", "cut_2", core.MessageRoleWake, "[resume] 接着做")
	sub := startSubRun(t, s, core.SubRunStart{RunID: "cut_sub", ParentRunID: "cut_2", Brief: core.SubRunBrief{Objective: "查一下"}, CreatedAt: time.Now().Add(time.Hour)})
	fail(sub.RunID, "the run that delegated it ended")
	fail("cut_2", core.AbandonedRunError)
	start("done", "done_1", core.MessageRoleUser, "写周报")
	fail("done_1", quit)
	start("done", "done_2", core.MessageRoleUser, "再写一遍")
	endRun(t, s, "done_2", core.RunStatusSucceeded)
	start("broken", "broken_1", core.MessageRoleUser, "订票")
	fail("broken_1", "model timed out")

	threads, err := s.ThreadsEndedBy(ctx, []string{quit, core.AbandonedRunError})
	if err != nil || !slices.Equal(threads, []string{"cut"}) {
		t.Fatalf("threads = %v, %v", threads, err)
	}
	runs, err := s.LatestStartedRuns(ctx, "cut", 5)
	if err != nil || len(runs) != 2 {
		t.Fatalf("runs = %+v, %v", runs, err)
	}
	if got := runs[0]; got.RunID != "cut_2" || got.Status != core.RunStatusFailed || got.Error != core.AbandonedRunError || got.Role != core.MessageRoleWake || got.Input != "[resume] 接着做" {
		t.Fatalf("newest run = %+v", got)
	}
	if got := runs[1]; got.RunID != "cut_1" || got.Error != quit || got.Role != core.MessageRoleUser || got.Input != "整理下载目录" {
		t.Fatalf("older run = %+v", got)
	}
	if runs, err := s.LatestStartedRuns(ctx, "cut", 1); err != nil || len(runs) != 1 || runs[0].RunID != "cut_2" {
		t.Fatalf("newest run only = %+v, %v", runs, err)
	}
}
