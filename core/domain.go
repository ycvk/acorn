package core

import (
	"context"
	"errors"
	"time"
)

// --- Sentinel errors ---

var (
	ErrRunNotActive      = errors.New("run not active")
	ErrRunNotInterrupted = errors.New("run not interrupted")
	ErrExecutionNotReady = errors.New("execution not ready")
	// ErrShuttingDown refuses a run that would start while Acorn stops, and is
	// the failure of a run that Acorn stopped.
	ErrShuttingDown = errors.New("acorn is shutting down")
	// ErrRunStopped is the failure of a run the owner stopped.
	ErrRunStopped = errors.New("the owner stopped this run")
	// ErrUnknownAgent refuses a thread opened with an agent the config does
	// not name.
	ErrUnknownAgent = errors.New("no agent with that name is configured")
	// ErrAgentMCPNotSupported is the failure of a turn that mounts HTTP MCP
	// servers on an agent that does not advertise HTTP MCP support.
	ErrAgentMCPNotSupported = errors.New("agent does not support HTTP MCP servers")
)

// AbandonedRunError is the failure of a run whose process stopped before the
// run ended.
const AbandonedRunError = "The app stopped before this run finished"

var (
	ErrRunNotFound              = errors.New("run not found")
	ErrToolCallNotFound         = errors.New("tool call not found")
	ErrSessionNotFound          = errors.New("session not found")
	ErrThreadBusy               = errors.New("thread has a running run")
	ErrPendingActionNotFound    = errors.New("pending action not found")
	ErrPendingActionExists      = errors.New("pending action already exists")
	ErrPendingActionDecided     = errors.New("pending action already decided")
	ErrUnsupportedStorageSchema = errors.New("unsupported storage schema")
	ErrOAuthTokenNotFound       = errors.New("oauth token not found")
	ErrArtifactNotFound         = errors.New("artifact not found")
)

type RunStatus string

const (
	RunStatusRunning     RunStatus = "running"
	RunStatusSucceeded   RunStatus = "succeeded"
	RunStatusInterrupted RunStatus = "interrupted"
	RunStatusFailed      RunStatus = "failed"
)

// --- Run / event / session records ---

type RunRecord struct {
	RunID      string    `json:"run_id"`
	SessionID  string    `json:"session_id,omitempty"`
	TurnIndex  int       `json:"turn_index,omitempty"`
	Status     RunStatus `json:"status"`
	Input      string    `json:"input"`
	Output     string    `json:"output,omitempty"`
	Error      string    `json:"error,omitempty"`
	CreatedAt  time.Time `json:"created_at"`
	FinishedAt time.Time `json:"finished_at"`
}

// StartedRun is one of a thread's own runs with the message it began from:
// Role is the owner's (MessageRoleUser) or one Acorn wrote to wake it
// (MessageRoleWake), and Input that message's text.
type StartedRun struct {
	RunID     string
	Status    RunStatus
	Error     string
	Role      string
	Input     string
	CreatedAt time.Time
}

type EventRecord struct {
	Sequence  int64     `json:"sequence"`
	RunID     string    `json:"run_id"`
	Kind      string    `json:"kind"`
	Payload   any       `json:"payload"`
	CreatedAt time.Time `json:"created_at"`
}

// EventModelUsage is the event of one model call's provider-reported usage.
const EventModelUsage = "model.usage"

type SessionRecord struct {
	SessionID string `json:"session_id"`
	Title     string `json:"title,omitempty"`
	// WorkDir is where the thread's commands run and its relative paths
	// resolve; empty for a thread without one of its own.
	WorkDir string `json:"work_dir,omitempty"`
	// Agent names the configured agent that runs the thread's turns; empty
	// means the kernel's own runtime.
	// AgentSession is the agent's session for the thread, empty until the
	// agent answers a turn in a session it opened.
	Agent        string `json:"agent,omitempty"`
	AgentSession string `json:"agent_session,omitempty"`
	// AgentHandover says another executor ran the thread before its agent
	// did, and the agent has yet to be told what was said.
	AgentHandover bool      `json:"agent_handover,omitempty"`
	CreatedAt     time.Time `json:"created_at"`
	UpdatedAt     time.Time `json:"updated_at"`
}

// --- Pending actions ---

type PendingActionKind string

const (
	PendingActionKindElicitation      PendingActionKind = "elicitation"
	PendingActionKindOperatorQuestion PendingActionKind = "operator_question"
	PendingActionKindToolApproval     PendingActionKind = "tool_approval"
)

type PendingActionStatus string

const (
	PendingActionStatusPending  PendingActionStatus = "pending"
	PendingActionStatusApproved PendingActionStatus = "approved"
	PendingActionStatusRejected PendingActionStatus = "rejected"
)

// PendingActionUnanswered is the decision a .decided event records for an
// action Acorn declined because its run stopped waiting before the owner
// decided.
const PendingActionUnanswered = "unanswered"

type PendingActionRecord struct {
	ActionID     string              `json:"action_id"`
	RunID        string              `json:"run_id"`
	InterruptID  string              `json:"interrupt_id,omitempty"`
	Kind         PendingActionKind   `json:"kind"`
	Subject      string              `json:"subject,omitempty"`
	PayloadJSON  string              `json:"payload_json"`
	Status       PendingActionStatus `json:"status"`
	Reason       string              `json:"reason,omitempty"`
	DecisionJSON string              `json:"decision_json,omitempty"`
	CreatedAt    time.Time           `json:"created_at"`
	ResolvedAt   *time.Time          `json:"resolved_at,omitempty"`
}

// --- Operator question ---

const (
	OperatorQuestionDecisionAnswer  = "answer"
	OperatorQuestionDecisionDecline = "decline"
)

type PendingActionOption struct {
	ID          string `json:"id"`
	Label       string `json:"label"`
	Description string `json:"description,omitempty"`
}

type OperatorQuestionPayload struct {
	Question      string                `json:"question"`
	Options       []PendingActionOption `json:"options,omitempty"`
	AllowFreeform bool                  `json:"allow_freeform,omitempty"`
}

type OperatorQuestionDecision struct {
	Action           string `json:"action"`
	SelectedOptionID string `json:"selected_option_id,omitempty"`
	Answer           string `json:"answer,omitempty"`
}

// --- ExecuteRequest ---

type ExecuteRequest struct {
	SourceIDs []string
	// Prepare runs once the run exists and before it is assembled; its error
	// fails the run.
	Prepare    func(ctx context.Context, runID string) error
	Autonomous bool
	// Standalone runs see their input alone, without the thread's history.
	Standalone bool
	RunID      string
	SessionID  string
	TurnIndex  int
	Input      string
	// FileIDs are the files the owner sent with the input.
	FileIDs        []string
	BoundMessageID int64
	// Created runs were created by the store with their messages bound, as
	// when owner messages start one.
	Created bool
	// Wake says what woke this run; empty means an owner message.
	Wake string
}
