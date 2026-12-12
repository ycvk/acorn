package api

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/ycvk/acorn/internal/core"
)

// finishingRunStore finishes its run right after the first follow poll has
// read the events, the order the executor uses: it appends run.completed and
// then marks the run finished.
type finishingRunStore struct {
	core.SessionStore
	loads    int
	finished bool
}

func (s *finishingRunStore) LoadRun(_ context.Context, runID string) (*core.RunRecord, error) {
	status := core.RunStatusRunning
	if s.finished {
		status = core.RunStatusSucceeded
	}
	return &core.RunRecord{RunID: runID, Status: status}, nil
}

func (s *finishingRunStore) LoadEventsAfter(_ context.Context, runID string, afterSeq int64) ([]core.EventRecord, error) {
	at := time.Date(2026, 11, 2, 9, 0, 0, 0, time.UTC)
	events := []core.EventRecord{{Sequence: 1, RunID: runID, Kind: "run.started", Payload: map[string]any{"input": "hi"}, CreatedAt: at}}
	if s.finished {
		events = append(events, core.EventRecord{Sequence: 2, RunID: runID, Kind: "run.completed", Payload: map[string]any{"message": map[string]any{"content": "done"}}, CreatedAt: at})
	}
	s.loads++
	if s.loads == 2 {
		s.finished = true
	}
	var out []core.EventRecord
	for _, e := range events {
		if e.Sequence > afterSeq {
			out = append(out, e)
		}
	}
	return out, nil
}

func TestFollowSendsTheTerminalEventOfARunThatFinishesBetweenPolls(t *testing.T) {
	store := &finishingRunStore{}
	var kinds []string
	err := NewEventService(store, nil, RuntimeEvents{}).Follow(context.Background(), "run_1", 0, func(event RunEvent) error {
		kinds = append(kinds, event.Type)
		return nil
	})
	if err != nil {
		t.Fatalf("follow: %v", err)
	}
	if !slices.Equal(kinds, []string{"run.started", "run.completed"}) {
		t.Fatalf("followed events = %v, want run.started then run.completed", kinds)
	}
}
