package claudecode

import (
	"context"
	"errors"
	"os"
	"syscall"
	"testing"
	"time"

	"github.com/ycvk/acorn/acorntest"
	"github.com/ycvk/acorn/config"
	"github.com/ycvk/acorn/core"
)

func waitUntil(t *testing.T, what string, done func() bool) {
	t.Helper()
	deadline := time.Now().Add(15 * time.Second)
	for !done() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out: %s", what)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func gone(pid int) bool {
	return errors.Is(syscall.Kill(pid, 0), syscall.ESRCH)
}

// A process that waits idle too long is closed, and at the limit a new
// process replaces the one idle the longest; while every process is in a
// turn, a new turn waits for one to end.
func TestIdleProcessesCloseAndTheLimitHolds(t *testing.T) {
	quick := acorntest.NewClaude(t, acorntest.ClaudeScript{Turns: []acorntest.ClaudeTurn{{Steps: []acorntest.ClaudeStep{{Say: "Done."}}}}})
	holding := acorntest.NewClaude(t, acorntest.ClaudeScript{Turns: []acorntest.ClaudeTurn{{Steps: []acorntest.ClaudeStep{{Hold: true}}}}})
	driver := func(idle time.Duration) *Driver {
		d := New([]config.AgentConfig{
			{Name: "quick", Command: quick.Command, Protocol: config.AgentProtocolClaudeCode},
			{Name: "holding", Command: holding.Command, Protocol: config.AgentProtocolClaudeCode},
		}, os.Environ, nil, openerFunc(func(context.Context, string, string) (bool, error) { return false, nil }))
		d.idle, d.limit = idle, 1
		t.Cleanup(func() {
			if err := d.Close(); err != nil {
				t.Error(err)
			}
		})
		return d
	}
	ctx := context.Background()
	run := func(ctx context.Context, d *Driver, thread, agent string) error {
		return d.RunTurn(ctx, core.AgentTurn{RunID: "run-" + thread, SessionID: thread, Agent: agent, WorkDir: t.TempDir(), Input: "Go"}, (&heard{}).hooks())
	}

	d := driver(300 * time.Millisecond)
	if err := run(ctx, d, "idle", "quick"); err != nil {
		t.Fatal(err)
	}
	idlePID := quick.Logged(t, "start")[0].PID
	waitUntil(t, "the idle process to close", func() bool { return gone(idlePID) })
	d.mu.Lock()
	left := len(d.procs)
	d.mu.Unlock()
	if d.Busy() || left != 0 {
		t.Fatalf("the driver keeps %d processes", left)
	}

	d = driver(time.Hour)
	if err := run(ctx, d, "replaced", "quick"); err != nil {
		t.Fatal(err)
	}
	replacedPID := quick.Logged(t, "start")[1].PID
	holdCtx, stop := context.WithCancelCause(ctx)
	held := make(chan error, 1)
	go func() { held <- run(holdCtx, d, "held", "holding") }()
	waitUntil(t, "the held turn to start", func() bool { return len(holding.Logged(t, "message")) == 1 })
	waitUntil(t, "the idle process to be replaced at the limit", func() bool { return gone(replacedPID) })
	if !d.Busy() {
		t.Fatal("a driver with a turn going is not busy")
	}
	waiting := make(chan error, 1)
	go func() { waiting <- run(ctx, d, "waiting", "quick") }()
	time.Sleep(300 * time.Millisecond)
	if started := quick.Logged(t, "start"); len(started) != 2 {
		t.Fatalf("a turn started a process while every process was in a turn: %+v", started)
	}
	stop(core.ErrRunStopped)
	if err := <-held; !errors.Is(err, core.ErrRunStopped) {
		t.Fatalf("the stopped turn ended with %v", err)
	}
	if err := <-waiting; err != nil {
		t.Fatalf("the turn that waited ended with %v", err)
	}
	if started := quick.Logged(t, "start"); len(started) != 3 {
		t.Fatalf("Claude Code started %+v", started)
	}
}
