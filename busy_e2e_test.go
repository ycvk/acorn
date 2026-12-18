package acorn

import (
	"context"
	"errors"
	"testing"

	"github.com/ycvk/acorn/acorntest"
	"github.com/ycvk/acorn/core"
	"github.com/ycvk/acorn/runtime"
	"github.com/ycvk/acorn/store"
)

// A process is busy while a run it executes goes, waits for the owner, and
// until the run's AfterRun returns; then it is not.
func TestKernelIsBusyUntilItsRunsAndTheirAfterRunEnd(t *testing.T) {
	agent := acorntest.NewAgent(t, acorntest.AgentScript{Turns: []acorntest.AgentTurn{{Steps: []acorntest.AgentStep{
		{Tool: &acorntest.AgentTool{ID: "call_write", Kind: "edit", Title: "Write notes.txt", Write: "notes.txt", Output: "noted", Ask: true}},
		{Say: "Over."},
	}}}})
	cfg := serveModel(t, acorntest.NewModel(), agent.Config("fake"))
	db, err := store.Open(cfg.Runtime.StorageDir)
	if err != nil {
		t.Fatal(err)
	}
	k, err := Open(context.Background(), cfg, db, Options{})
	if err != nil {
		_ = db.Close()
		t.Fatal(err)
	}
	entered, release := make(chan string, 1), make(chan struct{})
	afterRun := func(_ context.Context, result *runtime.Result) {
		entered <- result.RunID
		<-release
	}
	if err := k.Start(Hooks{Sessions: db, Sources: db, Settings: testSettings{}, Summarize: summarize, Forgetter: storeForgetter{db}, AfterRun: afterRun}); err != nil {
		_ = errors.Join(k.Close(), db.Close())
		t.Fatal(err)
	}
	defer closeKernel(t, k)
	ctx := context.Background()
	busy := func(want bool) {
		t.Helper()
		if got, err := k.Busy(ctx); err != nil || got != want {
			t.Fatalf("busy = %v, %v; want %v", got, err, want)
		}
	}
	busy(false)
	thread, err := k.Services().Threads.CreateThread(ctx, "agent", t.TempDir(), "fake")
	if err != nil {
		t.Fatal(err)
	}
	run := sendOwner(t, k, thread.ID, "Take notes")
	busy(true)
	action := waitPendingAction(t, k, run.ID)
	busy(true)
	decide(t, k, action.ActionID, "accept")
	if ended := <-entered; ended != run.ID {
		t.Fatalf("AfterRun of %s", ended)
	}
	if finished, err := k.store.LoadRun(ctx, run.ID); err != nil || finished.Status != core.RunStatusSucceeded {
		t.Fatalf("the run in its AfterRun = %+v, %v", finished, err)
	}
	busy(true)
	close(release)
	waitFor(t, "the process to be done with its runs", func() bool {
		got, err := k.Busy(ctx)
		if err != nil {
			t.Fatal(err)
		}
		return !got
	})
}
