package core

import (
	"context"
	"errors"
	"time"
)

// AgentMCPServer is an HTTP MCP server mounted into an agent's process.
type AgentMCPServer struct {
	Name    string
	URL     string
	Headers map[string]string
}

// AgentThread is the thread an agent's process works for: the thread, the
// configured agent that runs it and the directory it runs in.
type AgentThread struct {
	SessionID string
	Agent     string
	WorkDir   string
}

// AgentRun is a run an agent's process works for and a channel closed once
// the run's turn ends or the run is stopped.
type AgentRun struct {
	ID   string
	Done <-chan struct{}
}

// AgentProcess is an agent's process for a thread, as the product that
// mounts its tools in it sees it.
type AgentProcess struct {
	AgentThread
	// Run is the run the process works for now. While the kernel opens a run
	// for a turn the agent started on its own it waits; ok is false between
	// turns.
	Run func(ctx context.Context) (run AgentRun, ok bool, err error)
}

// AgentMount is what the product mounted into an agent's process: the key
// it was mounted under, the servers, and Release, run once the process
// exited; Release is nil when nothing was mounted.
type AgentMount struct {
	Key     string
	Servers []AgentMCPServer
	Release func()
}

// AgentMCPProvider mounts the product's HTTP MCP servers into agents'
// processes. MountKey names what a thread's agent gets mounted now; a
// process that lives on across turns and was mounted under another key is
// replaced before the next turn. Mount mounts the servers of a new process.
type AgentMCPProvider interface {
	MountKey(ctx context.Context, thread AgentThread) (string, error)
	Mount(ctx context.Context, proc AgentProcess) (AgentMount, error)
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
	// Input is the owner's text, with the files sent with it named after it
	// by path, and Images the images among those, for an agent that takes
	// images.
	Input  string
	Images []AgentImage
	// FilesDir is where the files the owner sends in the thread are copied,
	// for the agent to read; it may not exist yet.
	FilesDir string
	// Settings are what the turn sets the session's model, effort and
	// permission mode to before it sends the input.
	Settings AgentSettings
	// Initiated is a turn the agent started on its own, for which the kernel
	// opened the run: the runner joins it and sends no input.
	Initiated bool
}

// AgentImage is an image the owner sent, as an agent is shown it.
type AgentImage struct {
	MIME string
	Data []byte
}

// AgentMessage is an owner message that waits while the agent works, by the
// id it is queued under, with its text and images as AgentTurn has them.
type AgentMessage struct {
	QueuedID int64
	Text     string
	Images   []AgentImage
}

// Thread is the thread the turn runs in.
func (t AgentTurn) Thread() AgentThread {
	return AgentThread{SessionID: t.SessionID, Agent: t.Agent, WorkDir: t.WorkDir}
}

// AgentTurnOpener opens runs for turns agents start on their own, as Claude
// Code does once a background task ends.
type AgentTurnOpener interface {
	// OpenAgentTurn opens a run for a turn the thread's agent started on
	// its own, with input as the run's input, unless a run of the thread is
	// going; it reports whether it opened one. The run reaches the agent's
	// runner as an Initiated turn.
	OpenAgentTurn(ctx context.Context, sessionID, input string) (bool, error)
}

// WakeAgentTurn is what wakes a run the kernel opens for a turn the agent
// started on its own.
const WakeAgentTurn = "the agent started a turn on its own"

// AgentSettings are the model, how hard it thinks and the permission mode a
// turn asks the agent's session for, as values the agent reports; empty
// leaves the agent's own choice.
type AgentSettings struct {
	Model  string
	Effort string
	Mode   string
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
	// Resolved is the model a model's ID stands for now, empty when the agent
	// does not tell.
	Resolved string
	// Effort is how hard a model can think, from the least to the most, and
	// what a new session with it has; nil for a model whose agent reports
	// none, and for the values of other choices.
	Effort *AgentChoice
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
	// Diffs are the changes the call would make to files.
	Diffs []AgentDiff
	// Plan is the plan the agent asks the owner to approve as it leaves its
	// plan mode, empty for other calls.
	Plan string
	// MCP is the MCP tool the call goes to when the runner proved that it is
	// a tool of a server mounted into the agent's process, and nil otherwise.
	MCP *AgentMCPTool
}

// AgentMCPTool is a tool of an MCP server mounted into an agent's process:
// the server by the name it was mounted with, and the tool by its name there.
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

// AgentQuestion is a question an agent asks the owner, with the options it
// offers; the owner may answer in words of their own.
type AgentQuestion struct {
	ToolCallID string
	// Header is the question's short title.
	Header   string
	Question string
	Options  []AgentQuestionOption
	// MultiSelect lets the owner pick several options, which they name in
	// their answer.
	MultiSelect bool
}

// AgentQuestionOption is an option an agent offers for a question.
type AgentQuestionOption struct {
	Label       string
	Description string
}

// AgentUsage is what an agent reports with one of its replies: the token
// counts of the reply, and the cost and the tokens by model of the whole
// session up to it, across the processes that resumed it.
type AgentUsage struct {
	Usage      map[string]any `json:"usage"`
	ModelUsage map[string]any `json:"model_usage,omitempty"`
	CostUSD    float64        `json:"cost_usd"`
}

// AgentContext is how full an agent's session is: the tokens its latest
// model call read, of the Window the model has, 0 while the agent has not
// said how many. Model names the model for an agent that does.
type AgentContext struct {
	Used   int64  `json:"used"`
	Window int64  `json:"window,omitempty"`
	Model  string `json:"model,omitempty"`
}

// ThreadAgentUsage is what a thread's agent reported last: its session's
// context, nil before the agent said, and what the thread cost.
type ThreadAgentUsage struct {
	Context *AgentContext
	CostUSD float64
}

// AgentLimits are the owner's rate limits with the agent's provider as the
// agent last reported them.
type AgentLimits struct {
	Status  string             `json:"status"`
	Windows []AgentLimitWindow `json:"windows"`
}

// AgentLimitWindow is one rate limit window: its name, such as five_hour,
// how much of it is used from 0 to 1, when it resets and its status.
type AgentLimitWindow struct {
	Name        string    `json:"name"`
	Utilization float64   `json:"utilization"`
	ResetsAt    time.Time `json:"resets_at"`
	Status      string    `json:"status"`
}

// AgentProcessStart is an agent process a runner started for a thread: its
// process ID, whether it resumed the thread's session and the agent's
// version.
type AgentProcessStart struct {
	PID     int    `json:"pid"`
	Resumed bool   `json:"resumed"`
	Version string `json:"version"`
}

// Events a run of an agent's thread records for the product, which clients
// are not shown: an agent process it started, how full the agent's session
// is as it changes, what the agent's replies used, and the owner's rate
// limits as they changed.
const (
	EventAgentProcessStarted = "agent.process_started"
	EventAgentContext        = "agent.context"
	EventAgentUsage          = "agent.usage"
	EventAgentRateLimits     = "agent.rate_limits"
)

// AgentTurnHooks are how a turn reports while it goes. Emit, Plan,
// SessionOpened, Prompting, Context, Usage, Limits and ProcessStarted record; their
// errors end the turn. A turn that reattaches the thread's session calls
// Prompting just before it sends its input. A turn that opens a new session
// calls SessionOpened and then Prompting once the agent first answers the
// input, or ends the turn cleanly without a word: agents write a new session
// down only once its first turn runs, so a session the agent never answered
// in cannot be reattached.
// Ask waits for the owner's answer to a call, and Question for their answer
// to a question, which answered is false for when they decline it; both
// wait until ctx ends at most.
// Queued lists what the owner wrote in the thread since the turn began and
// after the queued message with the id after, for an agent that reads
// messages while it works, and Take moves a message into the run once the
// agent has read it; replied says the agent had finished
// its reply by then, which the run keeps beside the next. A message no turn
// takes waits for the thread's next run.
type AgentTurnHooks struct {
	Emit           func(StreamItem) error
	Plan           func(PlanUpdate) error
	SessionOpened  func(agentSession string) error
	Prompting      func() error
	Ask            func(ctx context.Context, permission AgentPermission) (AgentAnswer, error)
	Question       func(ctx context.Context, question AgentQuestion) (answer string, answered bool, err error)
	Context        func(AgentContext) error
	Usage          func(AgentUsage) error
	Limits         func(AgentLimits) error
	ProcessStarted func(AgentProcessStart) error
	Queued         func(after int64) ([]AgentMessage, error)
	Take           func(queuedID int64, replied bool) error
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
