package store

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/ycvk/acorn/core"
)

func seedRunningRun(t *testing.T, s *Store, sessionID, runID string) {
	t.Helper()
	ctx := context.Background()
	if _, err := s.CreateSession(ctx, sessionID, sessionID); err != nil {
		t.Fatal(err)
	}
	if err := s.CreateRun(ctx, core.RunCreateParams{RunID: runID, SessionID: sessionID, TurnIndex: 1, Input: "hello"}); err != nil {
		t.Fatal(err)
	}
}

// crash stops s the way a killed process does: the database and locks are
// released, and its process lock file stays behind.
func crash(t *testing.T, s *Store) {
	t.Helper()
	if err := errors.Join(s.read.Close(), s.db.Close(), s.processLock.Close(), s.lock.Close()); err != nil {
		t.Fatal(err)
	}
}

// TestFailAbandonedRunsFailsRunsOfStoppedProcesses covers runs left running by
// a process that stopped mid-run: they keep their threads busy until the next
// start fails them, while a run of a process that still runs is left alone.
func TestFailAbandonedRunsFailsRunsOfStoppedProcesses(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	open := func() *Store {
		t.Helper()
		s, err := Open(dir)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = s.Close() })
		return s
	}

	closed := open()
	seedRunningRun(t, closed, "thread_closed", "run_closed")
	if err := closed.Close(); err != nil {
		t.Fatal(err)
	}
	crashed := open()
	seedRunningRun(t, crashed, "thread_crashed", "run_crashed")
	crashedLock := processLockPath(dir, crashed.process)
	crash(t, crashed)
	live := open()
	seedRunningRun(t, live, "thread_live", "run_live")
	if _, err := live.CreateSession(ctx, "thread_untracked", "untracked"); err != nil {
		t.Fatal(err)
	}
	if _, err := live.db.ExecContext(ctx, `INSERT INTO runs(run_id, session_id, turn_index, status, input_text, created_at) VALUES('run_untracked', 'thread_untracked', 1, 'running', 'hello', '2026-10-17T00:00:00Z')`); err != nil {
		t.Fatal(err)
	}

	current := open()
	if err := current.DeleteThread(ctx, "thread_crashed"); !errors.Is(err, core.ErrThreadBusy) {
		t.Fatalf("delete thread before recovery = %v, want ErrThreadBusy", err)
	}
	failed, err := current.FailAbandonedRuns(ctx, "acorn stopped")
	if err != nil {
		t.Fatalf("fail abandoned runs: %v", err)
	}
	slices.Sort(failed)
	if want := []string{"run_closed", "run_crashed", "run_untracked"}; !slices.Equal(failed, want) {
		t.Fatalf("failed runs = %v, want %v", failed, want)
	}
	for _, runID := range failed {
		run, err := current.LoadRun(ctx, runID)
		if err != nil {
			t.Fatal(err)
		}
		if run.Status != core.RunStatusFailed || run.Error != "acorn stopped" || run.FinishedAt.IsZero() {
			t.Fatalf("run %s = %s %q finished %v, want failed with the reason", runID, run.Status, run.Error, run.FinishedAt)
		}
		events, err := current.LoadEvents(ctx, runID)
		if err != nil {
			t.Fatal(err)
		}
		payload, _ := events[len(events)-1].Payload.(map[string]any)
		if events[len(events)-1].Kind != "run.failed" || payload["error"] != "acorn stopped" {
			t.Fatalf("run %s last event = %+v, want run.failed", runID, events[len(events)-1])
		}
	}
	if _, err := os.Stat(crashedLock); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("crashed process lock = %v, want removed", err)
	}
	if err := current.DeleteThread(ctx, "thread_crashed"); err != nil {
		t.Fatalf("delete thread after recovery: %v", err)
	}
	run, err := current.LoadRun(ctx, "run_live")
	if err != nil {
		t.Fatal(err)
	}
	if run.Status != core.RunStatusRunning {
		t.Fatalf("live process's run = %s, want running", run.Status)
	}
	if again, err := current.FailAbandonedRuns(ctx, "acorn stopped"); err != nil || len(again) != 0 {
		t.Fatalf("second recovery = %v, %v; want nothing", again, err)
	}

	if err := live.Close(); err != nil {
		t.Fatal(err)
	}
	if failed, err := current.FailAbandonedRuns(ctx, "acorn stopped"); err != nil || !slices.Equal(failed, []string{"run_live"}) {
		t.Fatalf("recovery after the live process stopped = %v, %v; want run_live", failed, err)
	}
}

// TestResumedRunBelongsToTheResumingProcess covers a run interrupted in one
// process and resumed in another: while the resuming process runs, the run is
// its own.
func TestResumedRunBelongsToTheResumingProcess(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	first, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	seedRunningRun(t, first, "thread_1", "run_1")
	if err := first.MarkInterrupted(ctx, "run_1", ""); err != nil {
		t.Fatal(err)
	}
	if err := first.Close(); err != nil {
		t.Fatal(err)
	}
	resuming, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = resuming.Close() })
	if err := resuming.ResumeInterruptedRun(ctx, "run_1"); err != nil {
		t.Fatal(err)
	}

	current, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = current.Close() })
	if failed, err := current.FailAbandonedRuns(ctx, "acorn stopped"); err != nil || len(failed) != 0 {
		t.Fatalf("recovery while the resuming process runs = %v, %v; want nothing", failed, err)
	}
	if err := resuming.Close(); err != nil {
		t.Fatal(err)
	}
	if failed, err := current.FailAbandonedRuns(ctx, "acorn stopped"); err != nil || !slices.Equal(failed, []string{"run_1"}) {
		t.Fatalf("recovery after the resuming process stopped = %v, %v; want run_1", failed, err)
	}
}

// TestCloseRemovesProcessLock covers a store that closes normally: its process
// lock file goes with it.
func TestCloseRemovesProcessLock(t *testing.T) {
	dir := t.TempDir()
	s, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	path := processLockPath(dir, s.process)
	if filepath.Dir(path) != filepath.Join(dir, processesDir) {
		t.Fatalf("process lock %s is outside %s", path, processesDir)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("process lock after close = %v, want removed", err)
	}
}

// A run that its process left running no longer waits for the owner: what
// it asked them is declined with the run.
func TestFailAbandonedRunsDeclinesWhatTheRunsWaitedFor(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	crashed, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	seedRunningRun(t, crashed, "thread_crashed", "run_crashed")
	if _, err := crashed.CreatePendingAction(ctx, core.PendingActionInput{ActionID: "act_waiting", RunID: "run_crashed", Kind: core.PendingActionKindToolApproval, Subject: "Approve edit", PayloadJSON: `{"tool_name":"edit"}`}); err != nil {
		t.Fatal(err)
	}
	crash(t, crashed)
	current, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = current.Close() })
	if _, err := current.FailAbandonedRuns(ctx, "acorn stopped"); err != nil {
		t.Fatal(err)
	}
	action, err := current.LoadPendingAction(ctx, "act_waiting")
	if err != nil {
		t.Fatal(err)
	}
	if action.Status != core.PendingActionStatusRejected || !strings.Contains(action.DecisionJSON, "acorn stopped") {
		t.Fatalf("the abandoned run's approval = %s %s", action.Status, action.DecisionJSON)
	}
	events, err := current.LoadEvents(ctx, "run_crashed")
	if err != nil {
		t.Fatal(err)
	}
	if !slices.ContainsFunc(events, func(e core.EventRecord) bool { return e.Kind == "action.decided" }) {
		t.Fatalf("no action.decided among %d events", len(events))
	}
	steps, err := current.LoadStepEvents(ctx, []string{"run_crashed"})
	if err != nil {
		t.Fatal(err)
	}
	if !slices.ContainsFunc(steps["run_crashed"], func(e core.EventRecord) bool {
		payload, _ := e.Payload.(map[string]any)
		return e.Kind == "tool_approval.decided" && payload["action_id"] == "act_waiting" && payload["decision"] == core.PendingActionUnanswered
	}) {
		t.Fatalf("the thread's history does not show the decline: %+v", steps["run_crashed"])
	}
}

// A process has runs in it while a run it executes is running; another
// process's runs and finished runs are not its.
func TestRunsInProcessAreTheRunningRunsItExecutes(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	open := func() *Store {
		t.Helper()
		s, err := Open(dir)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = s.Close() })
		return s
	}
	mine, other := open(), open()
	busy := func(want bool) {
		t.Helper()
		if got, err := mine.RunsInProcess(ctx); err != nil || got != want {
			t.Fatalf("runs in process = %v, %v; want %v", got, err, want)
		}
	}
	busy(false)
	seedRunningRun(t, other, "thread_other", "run_other")
	busy(false)
	seedRunningRun(t, mine, "thread_mine", "run_mine")
	busy(true)
	if _, _, err := mine.FinishRun(ctx, core.RunEnd{RunID: "run_mine", Status: core.RunStatusSucceeded, Event: "run.completed"}); err != nil {
		t.Fatal(err)
	}
	busy(false)
}

// TestProcessStoppedTellsLiveProcessesApart: a process counts as stopped once
// its store closed or it crashed, and not while it has the store open.
func TestProcessStoppedTellsLiveProcessesApart(t *testing.T) {
	dir := t.TempDir()
	open := func() *Store {
		t.Helper()
		s, err := Open(dir)
		if err != nil {
			t.Fatal(err)
		}
		return s
	}
	self, live, closed, crashed := open(), open(), open(), open()
	t.Cleanup(func() { _ = errors.Join(self.Close(), live.Close()) })
	if err := closed.Close(); err != nil {
		t.Fatal(err)
	}
	crash(t, crashed)
	for name, tt := range map[string]struct {
		process string
		stopped bool
	}{
		"itself": {self.Process(), false}, "live": {live.Process(), false},
		"closed": {closed.Process(), true}, "crashed": {crashed.Process(), true},
	} {
		if stopped, err := self.ProcessStopped(tt.process); err != nil || stopped != tt.stopped {
			t.Errorf("%s: stopped = %t, %v, want %t", name, stopped, err, tt.stopped)
		}
	}
}
