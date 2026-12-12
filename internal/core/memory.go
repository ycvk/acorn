package core

import (
	"context"
	"errors"
	"time"
)

var (
	ErrMemoryConflict = errors.New("memory revision conflict")
	ErrMemoryExcluded = errors.New("memory source excluded")
	ErrMemoryNotFound = errors.New("memory not found")
)

// MemoryRequestSource is the kind of source that records a request the owner
// made in the app, outside any conversation. Its body is the request; it is
// evidence for the change it asked for and is never extracted on its own.
const MemoryRequestSource = "request"

// MemorySource identifies a version of a message, event, note or explicit thought.
// Content is resolved from its owning record; Body is persisted only for sources
// that have no other owner, such as an imported entry or an explicit thought.
type MemorySource struct {
	ID         string    `json:"id"`
	Kind       string    `json:"kind"`
	ObjectID   string    `json:"object_id"`
	Version    string    `json:"version"`
	Speaker    string    `json:"speaker"`
	SessionID  string    `json:"session_id,omitempty"`
	RunID      string    `json:"run_id,omitempty"`
	Content    string    `json:"content"`
	Body       string    `json:"-"`
	RecordedAt time.Time `json:"recorded_at"`
	OccurredAt time.Time `json:"occurred_at"`
	Excluded   bool      `json:"excluded"`
	ToolName   string    `json:"tool_name,omitempty"`
	Outcome    string    `json:"outcome,omitempty"`
}

type MemoryExclusion struct {
	RequestRunID string                   `json:"request_run_id,omitempty"`
	Epoch        int64                    `json:"version"`
	SourceIDs    []string                 `json:"source_ids"`
	RecordIDs    []string                 `json:"record_ids"`
	RunIDs       []string                 `json:"run_ids"`
	Quotes       []string                 `json:"-"`
	Fragments    []MemoryExcludedFragment `json:"-"`
}

// MemoryForgotten reports one forget: the records it excluded, the sources
// it excluded wholly or in part, and the exclusion state after it, which the
// visibility barrier uses to stop runs that read what was excluded.
type MemoryForgotten struct {
	RecordIDs []string
	SourceIDs []string
	Exclusion MemoryExclusion
}

type MemoryExcludedFragment struct {
	SourceID string
	Quote    string
}

type MemoryForgetResult struct {
	Version   int64    `json:"exclusion_version"`
	RecordIDs []string `json:"excluded_record_ids"`
	SourceIDs []string `json:"affected_source_ids"`
	Scope     string   `json:"scope"`
}

type ThreadSummary struct {
	SessionID        string    `json:"session_id"`
	ThroughMessageID int64     `json:"through_message_id"`
	Content          string    `json:"content"`
	SourceIDs        []string  `json:"source_ids"`
	Epoch            int64     `json:"epoch"`
	UpdatedAt        time.Time `json:"updated_at"`
}

// ToolCallRecord is a tool call a finished run made, with the memory source of
// its result.
type ToolCallRecord struct {
	SourceID  string `json:"source_id"`
	Name      string `json:"name"`
	Arguments string `json:"arguments"`
	// ObjectResult is whether the call succeeded with a JSON object.
	ObjectResult bool `json:"object_result"`
}

// SourceStore owns the sources of what was said and done in threads, the
// exclusions that forget them and the epoch those advance, and what is built
// on the sources alone: checkpoints, thread summaries and context snapshots.
type SourceStore interface {
	MemoryEpoch(context.Context) (int64, error)
	LinkRunInputSources(context.Context, string, []string) error
	SaveMemoryCheckpoint(context.Context, string, []byte, int64, time.Time) error
	MemoryMessages(context.Context, string, int64, int64, bool, int) ([]SessionMessageRecord, int64, error)
	RegisterMemorySource(context.Context, MemorySource) (MemorySource, error)
	// LoadMemorySource reads a source as memory sees it, with credentials
	// redacted; LoadThreadSource reads it as thread history, which keeps them.
	LoadMemorySource(context.Context, string) (MemorySource, error)
	LoadThreadSource(context.Context, string) (MemorySource, error)
	RunMemorySources(context.Context, string) ([]MemorySource, error)
	MemoryExclusions(context.Context) (MemoryExclusion, error)
	// ThreadMemorySourceIDs lists the sources of a thread's messages and tool
	// results.
	ThreadMemorySourceIDs(context.Context, string) ([]string, error)
	SaveContextSnapshot(context.Context, string, string) error
	SaveMemorySnapshotRefs(context.Context, string, string, []string, []string, int64) error
	// ThreadToolCalls lists, in result order, the successful calls of the named
	// tools in the finished runs of a session's turns through a message,
	// leaving out calls whose result source has an exclusion.
	ThreadToolCalls(ctx context.Context, session string, through int64, tools []string) ([]ToolCallRecord, error)
	SaveThreadSummary(context.Context, ThreadSummary) error
	LoadThreadSummary(context.Context, string) (*ThreadSummary, error)
}
