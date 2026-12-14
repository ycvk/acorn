package api

import (
	"context"
	"fmt"
	"time"

	"github.com/ycvk/acorn/core"
)

// EventService loads run events for client-facing detail and streaming. It
// is the read-side projection of persisted run state.
type EventService struct {
	store  core.SessionStore
	events RunEventProjection
}

// eventPollInterval is how often a followed run's stream checks for new events.
const eventPollInterval = 100 * time.Millisecond

// NewEventService constructs an EventService backed by the given store; events
// projects the events clients are shown.
func NewEventService(store core.SessionStore, events RunEventProjection) *EventService {
	return &EventService{
		store:  store,
		events: events,
	}
}

func (s *EventService) LoadRunEventsAfter(ctx context.Context, runID string, afterSeq int64) (*RunEventBatch, error) {
	if _, err := s.store.LoadRun(ctx, runID); err != nil {
		return nil, err
	}
	records, err := s.store.LoadEventsAfter(ctx, runID, afterSeq)
	if err != nil {
		return nil, fmt.Errorf("load run %s events: %w", runID, err)
	}
	events, err := projectLiveEvents(records, s.events)
	if err != nil {
		return nil, err
	}
	cursorSeq := afterSeq
	for _, record := range records {
		cursorSeq = max(cursorSeq, record.Sequence)
	}
	return &RunEventBatch{
		Events:    events,
		CursorSeq: cursorSeq,
	}, nil
}

func (s *EventService) LoadRunEventsForDetail(ctx context.Context, runID string) (*RunEventDetail, error) {
	if _, err := s.store.LoadRun(ctx, runID); err != nil {
		return nil, err
	}
	records, err := s.store.LoadEvents(ctx, runID)
	if err != nil {
		return nil, fmt.Errorf("load run %s events: %w", runID, err)
	}
	events, err := projectLiveEvents(records, s.events)
	if err != nil {
		return nil, err
	}
	return &RunEventDetail{
		Events: events,
	}, nil
}

// RunIsTerminal reports whether a run produces no further events. An
// interrupted run is waiting for the owner's decision and the server resumes
// it afterwards, so it is not terminal.
func (s *EventService) RunIsTerminal(ctx context.Context, runID string) (bool, error) {
	record, err := s.store.LoadRun(ctx, runID)
	if err != nil {
		return false, err
	}
	switch record.Status {
	case core.RunStatusRunning, core.RunStatusInterrupted:
		return false, nil
	case core.RunStatusSucceeded, core.RunStatusFailed:
		return true, nil
	default:
		return false, projectionError("unknown run status %q", record.Status)
	}
}

// Follow gives sink the events of a run after afterSeq as the run records
// them, and returns once the run has finished and sink has its last event.
// It returns ctx's error when ctx ends first.
func (s *EventService) Follow(ctx context.Context, runID string, afterSeq int64, sink func(RunEvent) error) error {
	ticker := time.NewTicker(eventPollInterval)
	defer ticker.Stop()
	for {
		// The status is read before the events: a run records its last
		// event before it finishes, so a run seen finished has nothing
		// left once a batch after that comes back empty.
		terminal, err := s.RunIsTerminal(ctx, runID)
		if err != nil {
			return err
		}
		batch, err := s.LoadRunEventsAfter(ctx, runID, afterSeq)
		if err != nil {
			return err
		}
		afterSeq = batch.CursorSeq
		for _, item := range batch.Events {
			if err := sink(item); err != nil {
				return err
			}
		}
		if terminal && len(batch.Events) == 0 {
			return nil
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-ticker.C:
		}
	}
}

// projectLiveEvents projects the records of the kinds clients are shown,
// leaving out the calls of the plan tool, whose plans they get instead.
func projectLiveEvents(records []core.EventRecord, projection RunEventProjection) ([]RunEvent, error) {
	events := make([]RunEvent, 0, len(records))
	for _, record := range records {
		if !projection.Live(record.Kind) || planToolCall(record) {
			continue
		}
		event, err := ProjectRunEvent(record, projection)
		if err != nil {
			return nil, fmt.Errorf("project persisted run event %d: %w", record.Sequence, err)
		}
		events = append(events, event)
	}
	return events, nil
}
