package acorntest

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/ycvk/acorn/internal/api"
	"github.com/ycvk/acorn/internal/core"
)

// WaitRun waits up to 15 seconds for a run to reach want. A run that fails
// on the way fails the test with its events.
func WaitRun(t testing.TB, runs *api.RunService, events core.SessionStore, runID, want string) {
	t.Helper()
	deadline := time.Now().Add(15 * time.Second)
	for {
		run, err := runs.GetRun(context.Background(), runID)
		if err != nil {
			t.Fatalf("get run: %v", err)
		}
		if run.Status == want {
			return
		}
		if run.Status == "failed" || time.Now().After(deadline) {
			recorded, err := events.LoadEvents(context.Background(), runID)
			t.Fatalf("run %s status = %s, want %s; events: %s (%v)", runID, run.Status, want, EventKinds(recorded), err)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// EventKinds lists the kinds of events, with the payloads of failures and
// successful tool calls.
func EventKinds(events []core.EventRecord) string {
	parts := make([]string, 0, len(events))
	for _, e := range events {
		parts = append(parts, e.Kind)
		if e.Kind == "run.failed" || e.Kind == "tool.call.succeeded" {
			parts = append(parts, fmt.Sprintf("%v", e.Payload))
		}
	}
	return strings.Join(parts, ", ")
}
