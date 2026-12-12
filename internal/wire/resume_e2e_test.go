package wire

import (
	"context"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/ycvk/acorn/internal/api"
	"github.com/ycvk/acorn/internal/core"
	"github.com/ycvk/acorn/internal/local"
	oakconfig "github.com/ycvk/acorn/internal/oak/config"
)

// sleepCall is a model reply calling shell with a command that keeps the run
// waiting in the tool.
func sleepCall(callID string) string {
	return toolCallChunk(callID, "shell", map[string]any{"command": "sleep 30", "wait_seconds": 600})
}

// waitInShell waits for threadID's run to wait in a shell command.
func waitInShell(t *testing.T, c *Container, threadID string) {
	t.Helper()
	deadline := time.Now().Add(15 * time.Second)
	for {
		jobs, err := c.kernel.Local().Jobs(context.Background(), threadID)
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
// closes the container, which cuts the run off.
func cutWhileInShell(t *testing.T, c *Container, threadID string) {
	t.Helper()
	waitInShell(t, c, threadID)
	if err := c.Close(); err != nil {
		t.Fatalf("close: %v", err)
	}
}

// reopen opens a container on cfg and continues the runs the last one cut
// off.
func reopen(t *testing.T, cfg *oakconfig.Config) *Container {
	t.Helper()
	c, err := NewContainer(context.Background(), cfg, Options{})
	if err != nil {
		t.Fatalf("container: %v", err)
	}
	if err := c.runs.ResumeCutRuns(context.Background()); err != nil {
		_ = c.Close()
		t.Fatalf("resume cut runs: %v", err)
	}
	return c
}

// A run cut off while it waits in a command is continued by a new run once
// Acorn opens again. The new run is told what happened and finds the command
// stopped in the job records.
func TestARunCutOffAsAcornQuitIsContinued(t *testing.T) {
	ctx := context.Background()
	provider := &fakeOpenAI{replies: []string{sleepCall("sleep")}}
	server := httptest.NewServer(provider)
	defer server.Close()
	cfg := writeTestConfig(t, server.URL, "", briefingOff)
	first, err := NewContainer(ctx, cfg, Options{})
	if err != nil {
		t.Fatal(err)
	}
	thread, err := first.threads.CreateThread(ctx, "整理", "")
	if err != nil {
		t.Fatal(err)
	}
	cut, err := startOwnerRun(ctx, first, thread.ID, "把下载目录整理一下")
	if err != nil {
		t.Fatal(err)
	}
	cutWhileInShell(t, first, thread.ID)

	provider.add(
		toolCallChunk("jobs", "job", map[string]any{"action": "list"}),
		textReply("上次停在 sleep 上，已经接着做完了。"),
	)
	second := reopen(t, cfg)
	defer second.Close()
	resumed := waitNewRun(t, second, thread.ID, cut.ID)
	record, err := second.store.LoadRun(ctx, cut.ID)
	if err != nil || record.Status != core.RunStatusFailed || record.Error != core.ErrShuttingDown.Error() {
		t.Fatalf("cut run = %+v, %v", record, err)
	}
	if text := requestText(provider.request(1)); !strings.Contains(text, api.ResumeInput) || !strings.Contains(text, "把下载目录整理一下") {
		t.Fatalf("the continuing run's input:\n%s", text)
	}
	var listed struct {
		Jobs []struct {
			Command string `json:"command"`
			State   string `json:"state"`
			Note    string `json:"note"`
		} `json:"jobs"`
	}
	decodeJSON(t, toolResult(t, provider.request(2), "jobs"), &listed)
	if len(listed.Jobs) != 1 || listed.Jobs[0].Command != "sleep 30" || listed.Jobs[0].State != local.JobStopped || listed.Jobs[0].Note != "stopped when Acorn quit" {
		t.Fatalf("jobs the continuing run read = %+v", listed.Jobs)
	}
	runs, err := second.store.LatestStartedRuns(ctx, thread.ID, 5)
	if err != nil || len(runs) != 2 || runs[0].RunID != resumed.RunID || runs[0].Role != core.MessageRoleWake {
		t.Fatalf("thread runs = %+v, %v", runs, err)
	}
}

// Runs continue cut-off work twice in a row at most; then the thread waits
// for the owner. The sweep that resumes decided runs starts none of them.
func TestCutOffWorkIsContinuedTwiceAtMost(t *testing.T) {
	ctx := context.Background()
	provider := &fakeOpenAI{replies: []string{sleepCall("owner"), sleepCall("first"), sleepCall("second")}}
	server := httptest.NewServer(provider)
	defer server.Close()
	cfg := writeTestConfig(t, server.URL, "", briefingOff)
	c, err := NewContainer(ctx, cfg, Options{})
	if err != nil {
		t.Fatal(err)
	}
	thread, err := c.threads.CreateThread(ctx, "备份", "")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := startOwnerRun(ctx, c, thread.ID, "把照片备份到移动硬盘"); err != nil {
		t.Fatal(err)
	}
	cutWhileInShell(t, c, thread.ID)
	for range 2 {
		c = reopen(t, cfg)
		cutWhileInShell(t, c, thread.ID)
	}
	if provider.requestCount() != 3 {
		t.Fatalf("model requests = %d, want one per run", provider.requestCount())
	}

	c = reopen(t, cfg)
	defer c.Close()
	if err := c.ContinueRuns(ctx); err != nil {
		t.Fatal(err)
	}
	runs, err := c.store.LatestStartedRuns(ctx, thread.ID, 5)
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
	if provider.requestCount() != 3 {
		t.Fatalf("model requests = %d after the third start, want no run", provider.requestCount())
	}
}

// A run waiting for the owner's approval is no cut-off run: Acorn opening
// again starts nothing in its thread, and the owner's approval resumes it.
func TestARunWaitingForApprovalIsNotContinued(t *testing.T) {
	provider := &fakeOpenAI{replies: []string{
		sseChunks(recallCallStream, toolCallsFinish),
		sseChunks(doneContent, stopFinish),
	}}
	server := httptest.NewServer(provider)
	defer server.Close()
	cfg := writeApprovalTestConfig(t, server.URL)
	runID, actionID := startApprovalRun(t, cfg)

	ctx := context.Background()
	c := reopen(t, cfg)
	defer c.Close()
	record, err := c.store.LoadRun(ctx, runID)
	if err != nil {
		t.Fatal(err)
	}
	if latest, err := c.store.LoadLatestRunForSession(ctx, record.SessionID); err != nil || latest.RunID != runID {
		t.Fatalf("latest run = %+v, %v; want the run waiting for approval", latest, err)
	}
	decide(t, c, actionID, "accept")
	waitRunStatus(t, c, runID, "completed")
	if runs, err := c.store.LatestStartedRuns(ctx, record.SessionID, 5); err != nil || len(runs) != 1 {
		t.Fatalf("thread runs = %+v, %v", runs, err)
	}
}

// A goal's run cut off as Acorn quit is started again by the wake schedule
// alone, once.
func TestACutGoalRunIsRestartedByTheScheduleOnly(t *testing.T) {
	ctx := context.Background()
	h := newPushHarness(time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC))
	provider := &fakeOpenAI{}
	server := httptest.NewServer(provider)
	defer server.Close()
	cfg := writeTestConfig(t, server.URL, "", briefingOff)
	c := h.open(t, cfg)
	thread, err := c.threads.CreateThread(ctx, "周报", "")
	if err != nil {
		t.Fatal(err)
	}
	provider.add(
		toolCallChunk("goal", "goal", map[string]any{"action": "start", "objective": "写完这周的周报", "max_runs": 3}),
		textReply("好，我来写。"),
	)
	if _, err := startOwnerRun(ctx, c, thread.ID, "把这周的周报写完"); err != nil {
		t.Fatal(err)
	}
	owner := waitNewRun(t, c, thread.ID, "").RunID
	provider.add(sleepCall("collect"))
	if err := c.wake.Tick(ctx); err != nil {
		t.Fatal(err)
	}
	cut, err := c.store.LoadLatestRunForSession(ctx, thread.ID)
	if err != nil || cut.RunID == owner {
		t.Fatalf("goal run = %+v, %v", cut, err)
	}
	cutWhileInShell(t, c, thread.ID)

	c = h.open(t, cfg)
	defer c.Close()
	if err := c.runs.ResumeCutRuns(ctx); err != nil {
		t.Fatal(err)
	}
	if latest, err := c.store.LoadLatestRunForSession(ctx, thread.ID); err != nil || latest.RunID != cut.RunID {
		t.Fatalf("latest run after resuming = %+v, %v; want the cut goal run", latest, err)
	}
	calls := provider.requestCount()
	provider.add(
		toolCallChunk("done", "goal", map[string]string{"action": "done", "result": "周报写好了"}),
		textReply("周报写好了。"),
	)
	if err := c.wake.Tick(ctx); err != nil {
		t.Fatal(err)
	}
	waitNewRun(t, c, thread.ID, cut.RunID)
	if text := requestText(provider.request(calls)); !strings.Contains(text, "[goal #1, run 2 of 3]") || !strings.Contains(text, "The last run stopped when Acorn restarted") {
		t.Fatalf("restarted goal run input:\n%s", text)
	}
	runs, err := c.store.LatestStartedRuns(ctx, thread.ID, 5)
	if err != nil || len(runs) != 3 {
		t.Fatalf("thread runs = %+v, %v; want the owner's, the cut goal run and its restart", runs, err)
	}
}
