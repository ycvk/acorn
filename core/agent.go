package core

import (
	"context"
	"errors"
	"time"
)

// AgentMCPServer is an HTTP MCP server mounted into one agent turn.
type AgentMCPServer struct {
	Name    string
	URL     string
	Headers map[string]string
}

// AgentMCPProvider supplies the HTTP MCP servers for an agent turn and
// returns a release function called once the turn finishes.
type AgentMCPProvider interface {
	ServersForTurn(ctx context.Context, turn AgentTurn) (servers []AgentMCPServer, release func(), err error)
}

// AgentTurn is one turn of a thread an agent runs: the owner's input, sent
// to the agent's session for the thread in the thread's directory.
type AgentTurn struct {
	RunID     string
	SessionID string
	// Agent names the configured agent; AgentSession is its session for the
	// thread, empty before the thread's first turn opens one.
	Agent        string
	AgentSession string
	WorkDir      string
	Input        string
	// MCPServers are the HTTP MCP servers mounted into the session for this turn.
	MCPServers []AgentMCPServer
	// Settings are what the turn sets the session's model and permission
	// mode to before it sends the input.
	Settings AgentSettings
}

// AgentSettings are the model and the permission mode a turn asks the
// agent's session for, as values the agent reports; empty leaves the agent's
// own choice.
type AgentSettings struct {
	Model string
	Mode  string
}

// AgentSettingsProvider gives an agent turn its settings.
type AgentSettingsProvider interface {
	SettingsForTurn(ctx context.Context, turn AgentTurn) (AgentSettings, error)
}

// AgentOptions are what an agent's sessions offer for the model and the
// permission mode; nil is a choice the agent does not offer.
type AgentOptions struct {
	Model *AgentChoice
	Mode  *AgentChoice
}

// AgentChoice is one of an agent's choices: the value a new session has and
// the values it offers.
type AgentChoice struct {
	Current string
	Values  []AgentValue
}

// AgentValue is a value an agent offers, by the ID a setting names it with.
type AgentValue struct {
	ID          string
	Name        string
	Description string
}

// ErrAgentSetting fails a turn whose agent does not take a setting.
var ErrAgentSetting = errors.New("the agent does not take the setting")

// AgentPermission is a tool call an agent asks the owner to allow.
type AgentPermission struct {
	ToolCallID string
	// Kind is the kind of tool, which is the step's tool name; Title is the
	// agent's line for the call.
	Kind      string
	Title     string
	Arguments string
	// Diffs are the changes the call would make to files, as the agent
	// shows them.
	Diffs []AgentDiff
	// MCP is the MCP tool the call goes to when the agent attests that it
	// is a tool of a server the turn mounted, and nil otherwise.
	MCP *AgentMCPTool
}

// AgentMCPTool is a tool of an MCP server mounted into a turn: the server by
// the name the turn mounted it with, and the tool by its name there.
type AgentMCPTool struct {
	Server string
	Tool   string
}

// AgentPermissionPolicy decides calls an agent asks permission for before
// the owner is asked. AllowsPermission reports whether the call goes ahead
// without the owner; false leaves it to the owner.
type AgentPermissionPolicy interface {
	AllowsPermission(ctx context.Context, turn AgentTurn, permission AgentPermission) (bool, error)
}

// EventAgentPermissionAllowed is recorded on a run when the product's
// AgentPermissionPolicy allowed a call the agent asked about, which the
// owner was not asked about.
const EventAgentPermissionAllowed = "agent.permission_allowed"

// AgentDiff is a change an agent's call makes to a file: its text before,
// empty for a new file, and after.
type AgentDiff struct {
	Path string `json:"path"`
	Old  string `json:"old"`
	New  string `json:"new"`
}

// AgentAnswer is the owner's answer to a call an agent asks about.
type AgentAnswer int

const (
	// AgentUnanswered is the answer of a turn that ended before the owner's.
	AgentUnanswered AgentAnswer = iota
	AgentAllowed
	AgentRefused
)

// AgentTurnHooks are how a turn reports while it goes. Emit, Plan,
// SessionOpened and Prompting record; their errors end the turn. A turn
// that reattaches the thread's session calls Prompting just before it sends
// its input. A turn that opens a new session calls SessionOpened and then
// Prompting once the agent first answers the input, or ends the turn
// cleanly without a word: agents such as claude-agent-acp write a new
// session down only once its first turn runs, so a session the agent never
// answered in cannot be reattached.
// Ask waits for the owner's answer, or for ctx to end.
type AgentTurnHooks struct {
	Emit          func(StreamItem) error
	Plan          func(PlanUpdate) error
	SessionOpened func(agentSession string) error
	Prompting     func() error
	Ask           func(ctx context.Context, permission AgentPermission) (AgentAnswer, error)
}

// EventAgentPrompted is recorded on a run of an agent's thread when the
// thread's session holds the run's input, as AgentTurnHooks.Prompting says;
// a run without it never reached a session the thread can reattach.
const EventAgentPrompted = "agent.prompted"

// AgentRunner runs a thread's turn through the thread's agent and returns
// when the turn ends. A turn ctx cancels returns the cause ctx was cancelled
// with.
type AgentRunner interface {
	RunTurn(ctx context.Context, turn AgentTurn, hooks AgentTurnHooks) error
}

// PendingActionReader reads a pending action.
type PendingActionReader interface {
	LoadPendingAction(ctx context.Context, actionID string) (*PendingActionRecord, error)
}

// AwaitDecision reads the pending action every interval until the owner
// decides it and returns it decided, or returns nil once ctx ends first.
// Each read finishes even when ctx ends during it.
func AwaitDecision(ctx context.Context, actions PendingActionReader, actionID string, interval time.Duration) (*PendingActionRecord, error) {
	for {
		action, err := actions.LoadPendingAction(context.WithoutCancel(ctx), actionID)
		if err != nil {
			return nil, err
		}
		if action.Status != PendingActionStatusPending {
			return action, nil
		}
		select {
		case <-ctx.Done():
			return nil, nil
		case <-time.After(interval):
		}
	}
}
