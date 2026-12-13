package acorn

import (
	"context"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/ycvk/acorn/acorntest"
	"github.com/ycvk/acorn/core"
)

func TestApprovalSurvivesRestart(t *testing.T) {
	for _, tc := range []struct {
		decision     string
		wantToolText string
		wantExecuted bool
	}{
		{decision: "accept", wantExecuted: true},
		{decision: "decline", wantToolText: "The owner declined this shell call"},
	} {
		t.Run(tc.decision, func(t *testing.T) {
			model := acorntest.NewModel(shellTrue("call_1"), acorntest.Answer("done"))
			cfg := serveModel(t, model, "")
			runID, actionID := startApprovalRun(t, cfg)

			second := openKernel(t, cfg, approveShell)
			defer closeKernel(t, second)
			decide(t, second, actionID, tc.decision)
			waitRun(t, second, runID, "completed")

			resumed := model.Request(1)
			if resumed == nil {
				t.Fatal("the resumed run never called the model")
			}
			content, ok := acorntest.ToolResult(resumed, "call_1")
			if !ok {
				t.Fatalf("resumed request has no tool message for call_1: %v", resumed["messages"])
			}
			if tc.wantToolText != "" && !strings.Contains(content, tc.wantToolText) {
				t.Fatalf("tool message = %q, want %q", content, tc.wantToolText)
			}
			if tc.wantExecuted && strings.Contains(content, "declined") {
				t.Fatalf("accepted call was not executed: %q", content)
			}
			record, err := second.store.LoadRun(context.Background(), runID)
			if err != nil {
				t.Fatalf("load run: %v", err)
			}
			if record.Output != "done" {
				t.Fatalf("run output = %q, want done", record.Output)
			}
			waitNoCheckpoint(t, second, runID)
		})
	}
}

// TestDecidedRunResumesFromSweepAndShowsRunning covers a decision that was
// saved but whose resume never started (the process exited right after the
// decision): the sweep resumes it, and while it runs the run is visible as
// running.
func TestDecidedRunResumesFromSweepAndShowsRunning(t *testing.T) {
	model := acorntest.NewModel(shellTrue("call_1"), acorntest.Answer("done"))
	release := model.Hold(1)
	// Release the held reply before the server closes, also when an
	// assertion below fails, so Close does not wait on the handler forever.
	defer release()
	cfg := serveModel(t, model, "")
	runID, actionID := startApprovalRun(t, cfg)

	ctx := context.Background()
	second := openKernel(t, cfg, approveShell)
	defer closeKernel(t, second)
	if _, err := second.store.DecidePendingAction(ctx, actionID, core.PendingActionStatusApproved, `{"action":"accept"}`); err != nil {
		t.Fatalf("decide without resume: %v", err)
	}
	waitRun(t, second, runID, "interrupted")
	if err := second.ContinueRuns(ctx); err != nil {
		t.Fatalf("resume ready runs: %v", err)
	}
	// A resume that fails ends the run without calling the model; waiting
	// for the run first says how it ended.
	waitRun(t, second, runID, "running")
	waitRequests(t, model, 2)
	run, err := second.Services().Runs.GetRun(ctx, runID)
	if err != nil {
		t.Fatalf("get run: %v", err)
	}
	if run.Status != "running" {
		t.Fatalf("status during resume = %s, want running", run.Status)
	}
	inbox, err := second.Services().Inbox.Load(ctx)
	if err != nil {
		t.Fatalf("inbox: %v", err)
	}
	if len(inbox.ActiveRuns) != 1 || inbox.ActiveRuns[0].RunID != runID {
		t.Fatalf("inbox active runs = %+v, want the resumed run", inbox.ActiveRuns)
	}
	release()
	waitRun(t, second, runID, "completed")
}

// TestBrokenAssistantStreamFailsRunThroughNormalPath covers a provider stream
// that breaks mid-response: the run must end failed with one run.failed event
// and leave no checkpoint behind.
func TestBrokenAssistantStreamFailsRunThroughNormalPath(t *testing.T) {
	partial := `{"id":"c3","object":"chat.completion.chunk","created":3,"model":"fake","choices":[{"index":0,"delta":{"role":"assistant","content":"half an ans"},"finish_reason":null}]}`
	cfg := serveModel(t, acorntest.NewModel("data: "+partial+"\n\ndata: {not json\n\n"), "")
	ctx := context.Background()
	k := openKernel(t, cfg, core.ApprovalRules{})
	defer closeKernel(t, k)
	run := sendOwner(t, k, newThread(t, k, "broken stream", ""), "say something")
	deadline := time.Now().Add(10 * time.Second)
	for {
		current, err := k.Services().Runs.GetRun(ctx, run.ID)
		if err != nil {
			t.Fatalf("get run: %v", err)
		}
		if current.Status == "failed" {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("run status = %s, want failed", current.Status)
		}
		time.Sleep(20 * time.Millisecond)
	}
	events, err := k.store.LoadEvents(ctx, run.ID)
	if err != nil {
		t.Fatalf("load events: %v", err)
	}
	failed := 0
	for _, e := range events {
		if e.Kind == "run.failed" {
			failed++
		}
	}
	if failed != 1 {
		t.Fatalf("run.failed events = %d, want 1; events: %s", failed, acorntest.EventKinds(events))
	}
	waitNoCheckpoint(t, k, run.ID)
	record, err := k.store.LoadRun(ctx, run.ID)
	if err != nil {
		t.Fatalf("load run: %v", err)
	}
	if record.Output != "half an ans" {
		t.Fatalf("run output = %q, want the streamed partial output kept by the normal failure path", record.Output)
	}
}

// A shell command that pushes waits for the owner even with no rule naming
// shell, says why, and pushes once the owner accepts.
func TestAPushWaitsForTheOwner(t *testing.T) {
	repo := acorntest.NewGitRepo(t)
	remote := filepath.Join(t.TempDir(), "remote.git")
	acorntest.Git(t, repo, "init", "-q", "--bare", remote)
	acorntest.Git(t, repo, "remote", "add", "origin", remote)
	model := acorntest.NewModel(
		acorntest.Call("push", "shell", map[string]any{"command": "git push -q origin main"}),
		acorntest.Answer("推上去了。"),
	)
	cfg := serveModel(t, model, "")
	ctx := context.Background()
	k := openKernel(t, cfg, core.ApprovalRules{})
	defer closeKernel(t, k)
	run := sendOwner(t, k, newThread(t, k, "push", repo), "把 main 推上去")
	waitRun(t, k, run.ID, "interrupted")
	actions, err := k.Services().PendingAction.List(ctx, 10)
	if err != nil || len(actions) != 1 || actions[0].Kind != "tool_approval" {
		t.Fatalf("pending actions = %+v, %v", actions, err)
	}
	if detail, err := k.Services().PendingAction.Get(ctx, actions[0].ActionID); err != nil || !strings.Contains(detail.Reason, "推送代码") {
		t.Fatalf("pending action = %+v, %v; want the push reason", detail, err)
	}
	if out := acorntest.Git(t, remote, "branch", "--list", "main"); out != "" {
		t.Fatalf("remote main before approval = %q", out)
	}
	decide(t, k, actions[0].ActionID, "accept")
	waitRun(t, k, run.ID, "completed")
	if got, want := acorntest.Git(t, remote, "rev-parse", "main"), acorntest.Git(t, repo, "rev-parse", "main"); got != want {
		t.Fatalf("remote main = %s, want %s", got, want)
	}
}
