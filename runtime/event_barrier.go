package runtime

import (
	"context"
	"sync"

	"github.com/cloudwego/eino/adk"
	"github.com/cloudwego/eino/schema"
)

// eventMark is the output of an event that only marks a place in the events
// of a run. It is never stored as an event of the run.
type eventMark int

// eventBarrier holds a model call until the events its run sent before it are
// stored. The agent and the executor that stores its events run side by side,
// so without it a call could read the run's sources before the tool result it
// answers became one.
type eventBarrier struct {
	mu      sync.Mutex
	last    eventMark
	waiting map[eventMark]chan struct{}
}

func newEventBarrier() *eventBarrier {
	return &eventBarrier{waiting: map[eventMark]chan struct{}{}}
}

// wait marks the present place in the run's events and returns once the
// executor reached it. The executor cancels ctx when it stops before that.
func (b *eventBarrier) wait(ctx context.Context) error {
	reached := make(chan struct{})
	b.mu.Lock()
	b.last++
	mark := b.last
	b.waiting[mark] = reached
	b.mu.Unlock()
	event := &adk.TypedAgentEvent[*schema.AgenticMessage]{Output: &adk.TypedAgentOutput[*schema.AgenticMessage]{CustomizedOutput: mark}}
	if err := adk.TypedSendEvent(ctx, event); err != nil {
		return err
	}
	select {
	case <-reached:
		return nil
	case <-ctx.Done():
		return context.Cause(ctx)
	}
}

// pass reports whether event is a mark, and lets the model call that waits
// for it go on.
func (b *eventBarrier) pass(event *adk.TypedAgentEvent[*schema.AgenticMessage]) bool {
	if event.Output == nil {
		return false
	}
	mark, ok := event.Output.CustomizedOutput.(eventMark)
	if !ok {
		return false
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	close(b.waiting[mark])
	delete(b.waiting, mark)
	return true
}
