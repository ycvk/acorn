package acorn

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/ycvk/acorn/acorntest"
	"github.com/ycvk/acorn/api"
	"github.com/ycvk/acorn/config"
	"github.com/ycvk/acorn/core"
	"github.com/ycvk/acorn/local"
)

// sleepCall is a model reply calling shell with a command that keeps the run
// waiting in the tool.
func sleepCall(callID string) string {
	return acorntest.Call(callID, "shell", map[string]any{"command": "sleep 30", "wait_seconds": 600})
}

// waitInShell waits for threadID's run to wait in a shell command.
func waitInShell(t *testing.T, k *Kernel, threadID string) {
	t.Helper()
	deadline := time.Now().Add(15 * time.Second)
	for {
		jobs, err := k.Local().Jobs(context.Background(), threadID)
		if err != nil {
			t.Fatal(err)
		}
		if len(jobs) > 0 && jobs[0].State == local.JobRunning {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("no command running in thread %s; jobs %+v", threadID, jobs)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// cutWhileInShell waits for threadID's run to wait in a shell command, then
// closes the kernel, which cuts the run off.
func cutWhileInShell(t *testing.T, k *Kernel, threadID string) {
	t.Helper()
	waitInShell(t, k, threadID)
	closeKernel(t, k)
}

// reopen opens a kernel on cfg and continues the runs the last one cut off.
func reopen(t *testing.T, cfg *config.Config, rules core.ApprovalRules) *Kernel {
	t.Helper()
	k := openKernel(t, cfg, rules)
	if err := k.Services().Runs.ResumeCutRuns(context.Background()); err != nil {
		closeKernel(t, k)
		t.Fatalf("resume cut runs: %v", err)
	}
	return k
}

// waitNewRun waits for a run in threadID other than previousRunID to finish
// and returns it.
func waitNewRun(t *testing.T, k *Kernel, threadID, previousRunID string) *core.RunRecord {
	t.Helper()
	deadline := time.Now().Add(15 * time.Second)
	for {
		run, err := k.store.LoadLatestRunForSession(context.Background(), threadID)
		if err != nil {
			t.Fatalf("latest run: %v", err)
		}
		if run != nil && run.RunID != previousRunID && (run.Status == core.RunStatusSucceeded || run.Status == core.RunStatusFailed) {
			if run.Status == core.RunStatusFailed {
				events, err := k.store.LoadEvents(context.Background(), run.RunID)
				t.Fatalf("run failed: %s (%v)", acorntest.EventKinds(events), err)
			}
			return run
		}
		if time.Now().After(deadline) {
			t.Fatalf("no new finished run in thread %s (latest %+v)", threadID, run)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// toolResult finds the tool message answering callID in a model request.
func toolResult(t *testing.T, request map[string]any, callID string) string {
	t.Helper()
	result, ok := acorntest.ToolResult(request, callID)
	if !ok {
		t.Fatalf("no tool result for %s in request", callID)
	}
	return result
}

func decodeJSON(t *testing.T, text string, into any) {
	t.Helper()
	if err := json.Unmarshal([]byte(text), into); err != nil {
		t.Fatalf("decode %s: %v", text, err)
	}
}

// A run cut off while it waits in a command is continued by a new run once
// the kernel opens again. The new run is told what happened and finds the
// command stopped in the job records.
func TestARunCutOffAsAcornQuitIsContinued(t *testing.T) {
	ctx := context.Background()
	model := acorntest.NewModel(sleepCall("sleep"))
	cfg := serveModel(t, model, "")
	first := openKernel(t, cfg, core.ApprovalRules{})
	thread := newThread(t, first, "整理", "")
	cut := sendOwner(t, first, thread, "把下载目录整理一下")
	cutWhileInShell(t, first, thread)

	model.Add(
		acorntest.Call("jobs", "job", map[string]any{"action": "list"}),
		acorntest.Answer("上次停在 sleep 上，已经接着做完了。"),
	)
	second := reopen(t, cfg, core.ApprovalRules{})
	defer closeKernel(t, second)
	resumed := waitNewRun(t, second, thread, cut.ID)
	record, err := second.store.LoadRun(ctx, cut.ID)
	if err != nil || record.Status != core.RunStatusFailed || record.Error != core.ErrShuttingDown.Error() {
		t.Fatalf("cut run = %+v, %v", record, err)
	}
	if text := acorntest.Text(model.Request(1)); !strings.Contains(text, api.ResumeInput) || !strings.Contains(text, "把下载目录整理一下") {
		t.Fatalf("the continuing run's input:\n%s", text)
	}
	var listed struct {
		Jobs []struct {
			Command string `json:"command"`
			State   string `json:"state"`
			Note    string `json:"note"`
		} `json:"jobs"`
	}
	decodeJSON(t, toolResult(t, model.Request(2), "jobs"), &listed)
	if len(listed.Jobs) != 1 || listed.Jobs[0].Command != "sleep 30" || listed.Jobs[0].State != local.JobStopped || listed.Jobs[0].Note != "stopped when the app quit" {
		t.Fatalf("jobs the continuing run read = %+v", listed.Jobs)
	}
	runs, err := second.store.LatestStartedRuns(ctx, thread, 5)
	if err != nil || len(runs) != 2 || runs[0].RunID != resumed.RunID || runs[0].Role != core.MessageRoleWake {
		t.Fatalf("thread runs = %+v, %v", runs, err)
	}
}

// Runs continue cut-off work twice in a row at most; then the thread waits
// for the owner. The sweep that resumes decided runs starts none of them.
func TestCutOffWorkIsContinuedTwiceAtMost(t *testing.T) {
	ctx := context.Background()
	model := acorntest.NewModel(sleepCall("owner"), sleepCall("first"), sleepCall("second"))
	cfg := serveModel(t, model, "")
	k := openKernel(t, cfg, core.ApprovalRules{})
	thread := newThread(t, k, "备份", "")
	sendOwner(t, k, thread, "把照片备份到移动硬盘")
	cutWhileInShell(t, k, thread)
	for range 2 {
		k = reopen(t, cfg, core.ApprovalRules{})
		cutWhileInShell(t, k, thread)
	}
	if n := len(model.Requests()); n != 3 {
		t.Fatalf("model requests = %d, want one per run", n)
	}

	k = reopen(t, cfg, core.ApprovalRules{})
	defer closeKernel(t, k)
	if err := k.ContinueRuns(ctx); err != nil {
		t.Fatal(err)
	}
	runs, err := k.store.LatestStartedRuns(ctx, thread, 5)
	if err != nil || len(runs) != 3 {
		t.Fatalf("thread runs = %+v, %v; want the owner's and two continuing it", runs, err)
	}
	for i, run := range runs {
		if run.Status != core.RunStatusFailed || run.Error != core.ErrShuttingDown.Error() {
			t.Fatalf("run %d = %+v, want cut off", i, run)
		}
		if want := i < 2; (run.Role == core.MessageRoleWake && strings.HasPrefix(run.Input, "[resume]")) != want {
			t.Fatalf("run %d = %+v", i, run)
		}
	}
	time.Sleep(100 * time.Millisecond)
	if n := len(model.Requests()); n != 3 {
		t.Fatalf("model requests = %d after the third start, want no run", n)
	}
}

// A run waiting for the owner's approval is no cut-off run: the kernel
// opening again starts nothing in its thread, and the owner's approval
// resumes it.
func TestARunWaitingForApprovalIsNotContinued(t *testing.T) {
	cfg := serveModel(t, acorntest.NewModel(shellTrue("call_1"), acorntest.Answer("done")), "")
	runID, actionID := startApprovalRun(t, cfg)

	ctx := context.Background()
	k := reopen(t, cfg, approveShell)
	defer closeKernel(t, k)
	record, err := k.store.LoadRun(ctx, runID)
	if err != nil {
		t.Fatal(err)
	}
	if latest, err := k.store.LoadLatestRunForSession(ctx, record.SessionID); err != nil || latest.RunID != runID {
		t.Fatalf("latest run = %+v, %v; want the run waiting for approval", latest, err)
	}
	decide(t, k, actionID, "accept")
	waitRun(t, k, runID, "completed")
	if runs, err := k.store.LatestStartedRuns(ctx, record.SessionID, 5); err != nil || len(runs) != 1 {
		t.Fatalf("thread runs = %+v, %v", runs, err)
	}
}
