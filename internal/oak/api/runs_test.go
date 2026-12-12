package api

import (
	"context"
	"sync"
	"testing"

	kernel "github.com/ycvk/acorn/internal/api"
	"github.com/ycvk/acorn/internal/core"
	"github.com/ycvk/acorn/internal/oak/store"
	"github.com/ycvk/acorn/internal/runtime"
)

// startedRuns records the runs the kernel's run service starts and leaves
// each running, without a model.
type startedRuns struct {
	db       *store.Store
	mu       sync.Mutex
	requests []core.ExecuteRequest
}

func (r *startedRuns) execute(ctx context.Context, req core.ExecuteRequest, sink core.StreamSink) (*runtime.Result, error) {
	r.mu.Lock()
	r.requests = append(r.requests, req)
	r.mu.Unlock()
	if err := r.db.CreateRun(ctx, core.RunCreateParams{RunID: req.RunID, SessionID: req.SessionID, TurnIndex: req.TurnIndex, Input: req.Input}); err != nil {
		return nil, err
	}
	if err := sink(core.StreamItem{RunID: req.RunID, Kind: core.StreamKindRunStarted}); err != nil {
		return nil, err
	}
	return &runtime.Result{RunID: req.RunID, Status: core.RunStatusRunning}, nil
}

func (r *startedRuns) last() core.ExecuteRequest {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.requests[len(r.requests)-1]
}

type noThreadMemory struct{}

func (noThreadMemory) ForgetThreadForOwner(context.Context, string, string) (core.MemoryForgotten, error) {
	return core.MemoryForgotten{}, nil
}

// testRuns are the kernel's thread and run services on a real store, whose
// runs start in started; the sessions are created in the store.
func testRuns(t *testing.T, sessions ...string) (*kernel.ThreadService, *kernel.RunService, *startedRuns) {
	t.Helper()
	db, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	for _, id := range sessions {
		if _, err := db.CreateSession(context.Background(), id, id); err != nil {
			t.Fatal(err)
		}
	}
	threads, err := kernel.NewThreadService(db, db, db, noThreadMemory{}, func(context.Context, core.MemoryExclusion, string) error { return nil }, 1<<20)
	if err != nil {
		t.Fatal(err)
	}
	started := &startedRuns{db: db}
	return threads, kernel.NewRunService(db, threads, started.execute, runtime.NewRunController()), started
}
