package acorn

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/ycvk/acorn/acorntest"
	"github.com/ycvk/acorn/core"
	"github.com/ycvk/acorn/store"
)

// TestCloseFailsActiveRuns covers the kernel stopping while a run waits on
// the model: Close cancels the run and records it failed before the store
// closes.
func TestCloseFailsActiveRuns(t *testing.T) {
	model := acorntest.NewModel(acorntest.Answer("done"))
	release := model.Hold(0)
	defer release()
	cfg := serveModel(t, model, "")
	ctx := context.Background()
	k := openKernel(t, cfg, core.ApprovalRules{})
	run := sendOwner(t, k, newThread(t, k, "owner", ""), "say something")
	waitRequests(t, model, 1)
	closeKernel(t, k)

	db, err := store.Open(cfg.Runtime.StorageDir)
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	defer func() { _ = db.Close() }()
	record, err := db.LoadRun(ctx, run.ID)
	if err != nil {
		t.Fatalf("load run: %v", err)
	}
	if record.Status != core.RunStatusFailed || record.Error != core.ErrShuttingDown.Error() {
		t.Fatalf("run after close = %s %q, want failed %q", record.Status, record.Error, core.ErrShuttingDown)
	}
	events, err := db.LoadEvents(ctx, run.ID)
	if err != nil {
		t.Fatalf("load events: %v", err)
	}
	last := events[len(events)-1]
	payload, _ := last.Payload.(map[string]any)
	if last.Kind != "run.failed" || payload["error"] != core.ErrShuttingDown.Error() {
		t.Fatalf("last event = %s %v, want run.failed with the shutdown error; events: %s", last.Kind, last.Payload, acorntest.EventKinds(events))
	}
}

// TestStartFailsRunsLeftRunning covers a process that stopped mid-run without
// recording the run's end: the next Open fails the run, so its thread can be
// deleted again.
func TestStartFailsRunsLeftRunning(t *testing.T) {
	cfg := loadConfig(t, acorntest.WriteConfig(t, "http://127.0.0.1:1", ""))
	ctx := context.Background()
	db, err := store.Open(cfg.Runtime.StorageDir)
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	if _, err := db.CreateSession(ctx, "thread_left", "left running"); err != nil {
		t.Fatalf("create session: %v", err)
	}
	if err := db.CreateRun(ctx, core.RunCreateParams{RunID: "run_left", SessionID: "thread_left", TurnIndex: 1, Input: "hello"}); err != nil {
		t.Fatalf("create run: %v", err)
	}
	if err := db.Close(); err != nil {
		t.Fatalf("close store: %v", err)
	}

	k := openKernel(t, cfg, core.ApprovalRules{})
	defer closeKernel(t, k)
	run, err := k.Services().Runs.GetRun(ctx, "run_left")
	if err != nil {
		t.Fatalf("get run: %v", err)
	}
	if run.Status != "failed" {
		t.Fatalf("run status after start = %s, want failed", run.Status)
	}
	record, err := k.store.LoadRun(ctx, "run_left")
	if err != nil {
		t.Fatalf("load run: %v", err)
	}
	if record.Error != core.AbandonedRunError {
		t.Fatalf("run error = %q, want %q", record.Error, core.AbandonedRunError)
	}
	if err := k.Services().Threads.DeleteThread(ctx, "thread_left"); err != nil {
		t.Fatalf("delete thread: %v", err)
	}
}

// TestResumeRefusedWhileStoppingStaysInterrupted covers a decided run whose
// resume would start while the kernel stops: the run is not claimed, stays
// interrupted, and the next start resumes it.
func TestResumeRefusedWhileStoppingStaysInterrupted(t *testing.T) {
	cfg := serveModel(t, acorntest.NewModel(shellTrue("call_1"), acorntest.Answer("done")), "")
	runID, actionID := startApprovalRun(t, cfg)

	ctx := context.Background()
	k := openKernel(t, cfg, approveShell)
	if _, err := k.store.DecidePendingAction(ctx, actionID, core.PendingActionStatusApproved, `{"action":"accept"}`); err != nil {
		t.Fatalf("decide: %v", err)
	}
	if err := k.runController.Stop(ctx); err != nil {
		t.Fatalf("stop runs: %v", err)
	}
	if _, err := k.runResume.Resume(ctx, runID); !errors.Is(err, core.ErrShuttingDown) {
		t.Fatalf("resume while stopping = %v, want ErrShuttingDown", err)
	}
	record, err := k.store.LoadRun(ctx, runID)
	if err != nil {
		t.Fatalf("load run: %v", err)
	}
	if record.Status != core.RunStatusInterrupted {
		t.Fatalf("run status = %s, want interrupted", record.Status)
	}
	closeKernel(t, k)

	second := openKernel(t, cfg, approveShell)
	defer closeKernel(t, second)
	if err := second.ContinueRuns(ctx); err != nil {
		t.Fatalf("resume ready runs: %v", err)
	}
	waitRun(t, second, runID, "completed")
	if events, err := second.store.LoadEvents(ctx, runID); err != nil || strings.Contains(acorntest.EventKinds(events), "run.failed") {
		t.Fatalf("events = %s, %v; want no run.failed", acorntest.EventKinds(events), err)
	}
}
