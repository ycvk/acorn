package wire

import (
	"context"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/ycvk/acorn/acorntest"
	oakconfig "github.com/ycvk/acorn/internal/oak/config"
	"github.com/ycvk/acorn/local"
)

// sleepCall is a model reply calling shell with a command that keeps the run
// waiting in the tool.
func sleepCall(callID string) string {
	return acorntest.Call(callID, "shell", map[string]any{"command": "sleep 30", "wait_seconds": 600})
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

// A goal's run cut off as Acorn quit is started again by the wake schedule
// alone, once.
func TestACutGoalRunIsRestartedByTheScheduleOnly(t *testing.T) {
	ctx := context.Background()
	h := newPushHarness(time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC))
	provider := newModel()
	server := httptest.NewServer(provider)
	defer server.Close()
	cfg := writeTestConfig(t, server.URL, "", briefingOff)
	c := h.open(t, cfg)
	thread, err := c.threads.CreateThread(ctx, "周报", "")
	if err != nil {
		t.Fatal(err)
	}
	provider.Add(
		acorntest.Call("goal", "goal", map[string]any{"action": "start", "objective": "写完这周的周报", "max_runs": 3}),
		acorntest.Answer("好，我来写。"),
	)
	if _, err := startOwnerRun(ctx, c, thread.ID, "把这周的周报写完"); err != nil {
		t.Fatal(err)
	}
	owner := waitNewRun(t, c, thread.ID, "").RunID
	provider.Add(sleepCall("collect"))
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
	calls := len(provider.Requests())
	provider.Add(
		acorntest.Call("done", "goal", map[string]string{"action": "done", "result": "周报写好了"}),
		acorntest.Answer("周报写好了。"),
	)
	if err := c.wake.Tick(ctx); err != nil {
		t.Fatal(err)
	}
	waitNewRun(t, c, thread.ID, cut.RunID)
	if text := acorntest.Text(provider.Request(calls)); !strings.Contains(text, "[goal #1, run 2 of 3]") || !strings.Contains(text, "The last run stopped when Acorn restarted") {
		t.Fatalf("restarted goal run input:\n%s", text)
	}
	runs, err := c.store.LatestStartedRuns(ctx, thread.ID, 5)
	if err != nil || len(runs) != 3 {
		t.Fatalf("thread runs = %+v, %v; want the owner's, the cut goal run and its restart", runs, err)
	}
}
