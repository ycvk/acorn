package acorn

import (
	"context"
	"errors"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/ycvk/acorn/acorntest"
	"github.com/ycvk/acorn/internal/core"
)

// TestResumeRefusedWhileStoppingStaysInterrupted covers a decided run whose
// resume would start while the kernel stops: the run is not claimed, stays
// interrupted, and the next start resumes it.
func TestResumeRefusedWhileStoppingStaysInterrupted(t *testing.T) {
	model := acorntest.NewModel(
		acorntest.Call("call_1", "shell", map[string]any{"command": "true"}),
		acorntest.Answer("done"),
	)
	server := httptest.NewServer(model)
	defer server.Close()
	cfg := loadConfig(t, acorntest.WriteConfig(t, server.URL, ""))
	rules := core.ApprovalRules{Require: []string{"shell"}}
	ctx := context.Background()

	first := openKernel(t, cfg, rules)
	thread, err := first.Services().Threads.CreateThread(ctx, "approval", "")
	if err != nil {
		t.Fatalf("create thread: %v", err)
	}
	sent, err := first.Services().Runs.SendMessage(ctx, thread.ID, "run true", nil, core.NewActionID())
	if err != nil {
		t.Fatalf("send: %v", err)
	}
	runID := sent.Run.ID
	acorntest.WaitRun(t, first.Services().Runs, first.store, runID, "interrupted")
	actions, err := first.Services().PendingAction.List(ctx, 10)
	if err != nil || len(actions) != 1 || actions[0].Kind != "tool_approval" || actions[0].RunID != runID {
		t.Fatalf("pending actions = %+v, %v", actions, err)
	}
	closeKernel(t, first)

	k := openKernel(t, cfg, rules)
	if _, err := k.store.DecidePendingAction(ctx, actions[0].ActionID, core.PendingActionStatusApproved, `{"action":"accept"}`); err != nil {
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

	second := openKernel(t, cfg, rules)
	defer closeKernel(t, second)
	if err := second.ContinueRuns(ctx); err != nil {
		t.Fatalf("resume ready runs: %v", err)
	}
	acorntest.WaitRun(t, second.Services().Runs, second.store, runID, "completed")
	if events, err := second.store.LoadEvents(ctx, runID); err != nil || strings.Contains(acorntest.EventKinds(events), "run.failed") {
		t.Fatalf("events = %s, %v; want no run.failed", acorntest.EventKinds(events), err)
	}
}
