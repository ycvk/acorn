package wire

import (
	"context"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/ycvk/acorn/acorntest"
	"github.com/ycvk/acorn/internal/oak/settings"
)

// The push announces the action and the conversation it waits in.
func TestInterruptedRunPushesItsPendingAction(t *testing.T) {
	largeCall := strings.Replace(recallCallStream, "probe", strings.Repeat("probe ", 1200), 1)
	provider := newModel(acorntest.Stream(largeCall, acorntest.ToolCallsFinish))
	server := httptest.NewServer(provider)
	defer server.Close()
	harness := newPushHarness(time.Date(2026, 10, 11, 14, 0, 0, 0, time.UTC))
	cfg := writeTestConfig(t, server.URL, "", ownerSettings{settings.KeyApprovalRequire: `["recall"]`}, briefingOff)
	c := harness.open(t, cfg)
	defer func() { _ = c.Close() }()

	ctx := context.Background()
	thread, err := c.threads.CreateThread(ctx, "approval", "")
	if err != nil {
		t.Fatalf("create thread: %v", err)
	}
	run, err := startOwnerRun(ctx, c, thread.ID, "find probe")
	if err != nil {
		t.Fatalf("create run: %v", err)
	}
	waitRunStatus(t, c, run.ID, "interrupted")
	actions, err := c.pendingAction.List(ctx, 10)
	if err != nil || len(actions) != 1 {
		t.Fatalf("pending actions = %+v, %v", actions, err)
	}

	deadline := time.Now().Add(5 * time.Second)
	for len(harness.pusher.sent()) == 0 && time.Now().Before(deadline) {
		time.Sleep(20 * time.Millisecond)
	}
	sent := harness.pusher.sent()
	if len(sent) != 1 {
		t.Fatalf("pushes = %+v, want 1", sent)
	}
	if got := sent[0]; got.ActionID != actions[0].ActionID || got.ThreadID != thread.ID || got.RunID != run.ID {
		t.Fatalf("push = %+v, want action %s thread %s run %s", got, actions[0].ActionID, thread.ID, run.ID)
	}
}

// The owner asked for something just now and the run stops for their
// approval inside quiet hours: the push goes out at once.
func TestApprovalTheOwnerWaitsForPushesInsideQuietHours(t *testing.T) {
	provider := newModel(acorntest.Stream(recallCallStream, acorntest.ToolCallsFinish))
	server := httptest.NewServer(provider)
	defer server.Close()
	harness := newPushHarness(time.Date(2026, 10, 5, 23, 30, 0, 0, time.UTC))
	cfg := writeTestConfig(t, server.URL, "", ownerSettings{settings.KeyApprovalRequire: `["recall"]`}, briefingOff)
	c := harness.open(t, cfg)
	defer func() { _ = c.Close() }()

	ctx := context.Background()
	thread, err := c.threads.CreateThread(ctx, "approval at night", "")
	if err != nil {
		t.Fatalf("create thread: %v", err)
	}
	run, err := startOwnerRun(ctx, c, thread.ID, "find probe")
	if err != nil {
		t.Fatalf("create run: %v", err)
	}
	waitRunStatus(t, c, run.ID, "interrupted")
	deadline := time.Now().Add(5 * time.Second)
	for len(harness.pusher.sent()) == 0 && time.Now().Before(deadline) {
		time.Sleep(20 * time.Millisecond)
	}
	sent := harness.pusher.sent()
	if len(sent) != 1 {
		t.Fatalf("pushes inside quiet hours = %+v, want the approval", sent)
	}
	if got := sent[0]; got.ActionID == "" || got.RunID != run.ID {
		t.Fatalf("push = %+v, want the pending action of run %s", got, run.ID)
	}
}
