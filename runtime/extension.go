package runtime

import (
	"context"
	"time"

	einomodel "github.com/cloudwego/eino/components/model"

	"github.com/ycvk/acorn/core"
)

// Extension is what the product adds to every run: the instruction, the
// context after the input of every model call, notes on the owner's
// messages, hooks, metering and tools of its own. Wire fills it; nil fields
// add nothing.
type Extension struct {
	// Instruction is the instruction a run starts from, before the skills'.
	Instruction func(ctx context.Context) (string, error)
	// Contexts each add a system message after the input of every model
	// call, in this order.
	Contexts []ContextSource
	// MessageNotes each give the notes the model reads with the owner's
	// messages of a thread; a message's notes come in this order, before the
	// files sent with it.
	MessageNotes []MessageNotes
	// BeforeRun runs before a run is assembled; its error fails the run.
	BeforeRun func(ctx context.Context) error
	// Meter wraps a model the runtime calls on a run's behalf for purpose,
	// such as compaction, so the call counts toward the run.
	Meter func(purpose string, model einomodel.AgenticModel) einomodel.AgenticModel
	// Scope marks the context of a run, so the calls made under it count
	// toward the run.
	Scope func(ctx context.Context, runID string, autonomous bool) context.Context
	// Tools builds the tools every run gets besides the runtime's own.
	Tools func() ([]core.ToolSpec, error)
	// SessionTools builds tools added only to runs of sessionID.
	SessionTools func(ctx context.Context, sessionID string) ([]core.ToolSpec, error)
	// SubRunTools names the tools of the registry and of Tools a sub-run
	// keeps besides the runtime's.
	SubRunTools []string
	// ForgetTool is the tool whose result confirms an exclusion the run made.
	ForgetTool string
	// OwnerDecides are the tools whose calls wait for the owner unless
	// approval.allow names them, with what decides each call.
	OwnerDecides map[string]OwnerDecision
}

// MessageNotes reads the notes on a thread's owner messages, by message id.
type MessageNotes func(ctx context.Context, sessionID string) (map[int64]string, error)

// OwnerDecision says why a call of a tool the owner decides on waits for
// them and what the call does, as the owner reads them on the approval; an
// empty reason runs the call.
type OwnerDecision func(ctx context.Context, args string) (reason, summary string, err error)

// ContextSource adds a system message after the input of every model call.
type ContextSource interface {
	// Open readies the source for a run and returns the tokens its text may
	// take in every model call. Sources open from the last: the ones closer
	// to the reply keep their tokens before the earlier ones size themselves
	// to what is left.
	Open(ctx context.Context, run ContextRun) (RunContext, int, error)
}

// ContextRun is the run a context source opens for.
type ContextRun struct {
	RunID     string
	SessionID string
	// Wake says what woke the run; empty for an owner message.
	Wake string
	// Input is the run's input message and FileNames the files sent with it.
	Input     string
	FileNames []string
	// InputTokens is what the input takes, its images included.
	InputTokens int
	// Available is the input budget left for the thread's history, this
	// source and the ones before it, once the instruction, the tools and the
	// sources after it have theirs.
	Available int
	// Location is the owner's time zone the run started with.
	Location *time.Location
}

// RunContext is a context source opened for one run.
type RunContext interface {
	// Render is the text for the next model call; epoch is the exclusion
	// epoch of what the run sees.
	Render(ctx context.Context, epoch int64) (ContextText, error)
}

// ContextText is what a context source adds to one model call. Sourced text
// is saved as a snapshot of its own, referencing the sources and records it
// was built from and the thread history the run read; the other texts are
// saved after the run's instruction, in a snapshot a presence.snapshot event
// names.
type ContextText struct {
	Text      string
	Sourced   bool
	SourceIDs []string
	RecordIDs []string
}

// meter is model as Meter wraps it for purpose.
func (e Extension) meter(purpose string, model einomodel.AgenticModel) einomodel.AgenticModel {
	if e.Meter == nil {
		return model
	}
	return e.Meter(purpose, model)
}

// scope is ctx as Scope marks it for the run.
func (e Extension) scope(ctx context.Context, runID string, autonomous bool) context.Context {
	if e.Scope == nil {
		return ctx
	}
	return e.Scope(ctx, runID, autonomous)
}
