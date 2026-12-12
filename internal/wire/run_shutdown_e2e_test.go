package wire

import (
	"context"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/ycvk/acorn/acorntest"
	"github.com/ycvk/acorn/core"
	"github.com/ycvk/acorn/internal/oak/domain"
	oakstore "github.com/ycvk/acorn/internal/oak/store"
)

// TestCloseFailsTheScheduledRuns covers serve stopping while a run the wake
// scheduler started waits on the model: Close cancels the run and records it
// failed before the store closes.
func TestCloseFailsTheScheduledRuns(t *testing.T) {
	for _, tc := range []struct {
		name  string
		start func(context.Context, *Container) (string, error)
	}{
		{name: "routine", start: func(ctx context.Context, c *Container) (string, error) {
			starter := &wakeRunStarter{runs: c.runs, store: c.store}
			_, runID, err := starter.StartRoutineRun(ctx, "", "Night", "reflect", domain.ScheduledWake{Reason: "night reflection", Autonomous: true})
			return runID, err
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			provider := newModel(acorntest.Stream(doneContent, acorntest.StopFinish))
			release := provider.Hold(0)
			server := httptest.NewServer(provider)
			defer server.Close()
			defer release()
			cfg := writeTestConfig(t, server.URL, "", briefingOff)

			ctx := context.Background()
			c, err := NewContainer(ctx, cfg, Options{})
			if err != nil {
				t.Fatalf("container: %v", err)
			}
			runID, err := tc.start(ctx, c)
			if err != nil {
				_ = c.Close()
				t.Fatalf("start run: %v", err)
			}
			deadline := time.Now().Add(10 * time.Second)
			for provider.Request(0) == nil {
				if time.Now().After(deadline) {
					_ = c.Close()
					t.Fatal("the run never called the model")
				}
				time.Sleep(10 * time.Millisecond)
			}
			if err := c.Close(); err != nil {
				t.Fatalf("close: %v", err)
			}

			db, err := oakstore.Open(cfg.Runtime.StorageDir)
			if err != nil {
				t.Fatalf("open store: %v", err)
			}
			defer func() { _ = db.Close() }()
			record, err := db.LoadRun(ctx, runID)
			if err != nil {
				t.Fatalf("load run: %v", err)
			}
			if record.Status != core.RunStatusFailed || record.Error != core.ErrShuttingDown.Error() {
				t.Fatalf("run after close = %s %q, want failed %q", record.Status, record.Error, core.ErrShuttingDown)
			}
			events, err := db.LoadEvents(ctx, runID)
			if err != nil {
				t.Fatalf("load events: %v", err)
			}
			last := events[len(events)-1]
			payload, _ := last.Payload.(map[string]any)
			if last.Kind != "run.failed" || payload["error"] != core.ErrShuttingDown.Error() {
				t.Fatalf("last event = %s %v, want run.failed with the shutdown error; events: %s", last.Kind, last.Payload, acorntest.EventKinds(events))
			}
		})
	}
}
