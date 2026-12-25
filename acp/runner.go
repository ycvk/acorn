package acp

import (
	"cmp"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"os/exec"
	"slices"
	"strings"
	"sync"
	"syscall"
	"time"

	sdk "github.com/coder/acp-go-sdk"

	"github.com/ycvk/acorn/config"
	"github.com/ycvk/acorn/core"
	"github.com/ycvk/acorn/local"
)

const (
	// cancelGrace is how long a cancelled turn waits for the agent to end it
	// before the agent's processes are killed.
	cancelGrace = 5 * time.Second
	// exitGrace is how long an agent gets to exit once its input closes.
	exitGrace = 10 * time.Second
	// stderrTail is how much of an agent's standard error a failure quotes.
	stderrTail = 2000
)

// Runner runs a thread's turns through the agent the thread was opened
// with, one process per turn.
type Runner struct {
	agents []config.AgentConfig
	env    func() []string
	mcp    core.AgentMCPProvider
}

// NewRunner runs the configured agents with the environment env gives and
// mounts into each process the servers mcp gives; a nil mcp mounts none.
func NewRunner(agents []config.AgentConfig, env func() []string, mcp core.AgentMCPProvider) *Runner {
	return &Runner{agents: agents, env: env, mcp: mcp}
}

var _ core.AgentRunner = (*Runner)(nil)

// RunTurn starts the thread's agent in the thread's directory with the
// product's servers mounted, opens the thread's session or reattaches it,
// sends the input and reports what the agent does until the turn ends. The
// mount is released once the process exited. A turn ctx cancels asks the
// agent to stop and returns ctx's cause; an agent that does not stop in time
// is killed.
func (r *Runner) RunTurn(ctx context.Context, turn core.AgentTurn, hooks core.AgentTurnHooks) error {
	agent, ok := r.agent(turn.Agent)
	if !ok {
		return fmt.Errorf("%w: the thread runs on %q, which the config no longer names", core.ErrUnknownAgent, turn.Agent)
	}
	if turn.WorkDir == "" {
		return errors.New("an agent's thread needs a working directory")
	}
	if turn.Initiated {
		return fmt.Errorf("agent %s speaks ACP, whose agents start no turns on their own", agent.Name)
	}
	// The run's calls to the mounted servers end once it is stopped, before
	// the agent winds its turn down.
	runCtx, endRun := context.WithCancel(ctx)
	defer endRun()
	var mount core.AgentMount
	if r.mcp != nil {
		run := core.AgentRun{ID: turn.RunID, Done: runCtx.Done()}
		var err error
		mount, err = r.mcp.Mount(ctx, core.AgentProcess{AgentThread: turn.Thread(), Run: func(context.Context) (core.AgentRun, bool, error) {
			return run, true, nil
		}})
		if err != nil {
			return err
		}
		if mount.Release != nil {
			defer mount.Release()
		}
	}
	servers, err := mcpServers(mount.Servers)
	if err != nil {
		return err
	}
	proc, err := start(ctx, agent, turn.WorkDir, r.env())
	if err != nil {
		return err
	}
	client := newTurnClient(turn, hooks)
	conn := sdk.NewClientSideConnection(client, proc.stdin, proc.stdout)
	result := make(chan error, 1)
	go func() { result <- session(ctx, conn, client, agent.Name, turn, servers, hooks) }()
	var turnErr error
	select {
	case turnErr = <-result:
	case <-ctx.Done():
		if turnErr, err = stop(ctx, conn, client, proc, result); err != nil {
			return err
		}
	}
	exitErr := proc.close()
	if err := client.finish(); err != nil {
		return err
	}
	switch {
	case ctx.Err() != nil:
		return context.Cause(ctx)
	case turnErr != nil:
		return proc.explain(turnErr, exitErr)
	}
	return nil
}

// stop asks the agent to cancel the turn that ctx ended and waits for the
// turn to end, killing the agent when the request fails or the turn goes on
// past the grace. It returns how the turn ended, and err when the agent
// cannot be killed.
func stop(ctx context.Context, conn *sdk.ClientSideConnection, client *turnClient, proc *process, result <-chan error) (turnErr, err error) {
	client.cut(context.Cause(ctx))
	if id := client.sessionID(); id != "" {
		if err := conn.Cancel(context.WithoutCancel(ctx), sdk.CancelNotification{SessionId: id}); err != nil {
			if err := proc.kill(); err != nil {
				return nil, err
			}
		}
	}
	select {
	case turnErr := <-result:
		return turnErr, nil
	case <-time.After(cancelGrace):
	}
	if err := proc.kill(); err != nil {
		return nil, err
	}
	return <-result, nil
}

func (r *Runner) agent(name string) (config.AgentConfig, bool) {
	for _, agent := range r.agents {
		if agent.Name == name {
			return agent, true
		}
	}
	return config.AgentConfig{}, false
}

// mcpServers validates and converts the mounted HTTP MCP servers into ACP
// protocol entries with non-nil slices so JSON serialization never emits null.
func mcpServers(configured []core.AgentMCPServer) ([]sdk.McpServer, error) {
	servers := make([]sdk.McpServer, 0, len(configured))
	seen := make(map[string]struct{}, len(configured))
	for _, srv := range configured {
		name := strings.TrimSpace(srv.Name)
		if name == "" {
			return nil, errors.New("agent MCP server name is required")
		}
		if _, dup := seen[name]; dup {
			return nil, fmt.Errorf("duplicate agent MCP server %q", name)
		}
		seen[name] = struct{}{}
		url := strings.TrimSpace(srv.URL)
		if url == "" {
			return nil, fmt.Errorf("agent MCP server %q url is required", name)
		}
		headers := make([]sdk.HttpHeader, 0, len(srv.Headers))
		for _, k := range slices.Sorted(maps.Keys(srv.Headers)) {
			if strings.TrimSpace(k) == "" {
				return nil, fmt.Errorf("agent MCP server %q header name is required", name)
			}
			headers = append(headers, sdk.HttpHeader{Name: k, Value: srv.Headers[k]})
		}
		servers = append(servers, sdk.McpServer{Http: &sdk.McpServerHttpInline{
			Type:    "http",
			Name:    name,
			Url:     url,
			Headers: headers,
		}})
	}
	return servers, nil
}

// session speaks one turn's protocol: initialize, open or reattach the
// session, set its model and permission mode, prompt. When ctx ends during
// the prompt it asks the agent to cancel and waits for the prompt to end.
func session(ctx context.Context, conn *sdk.ClientSideConnection, client *turnClient, name string, turn core.AgentTurn, servers []sdk.McpServer, hooks core.AgentTurnHooks) error {
	info, err := initialize(ctx, conn, name)
	if err != nil {
		return err
	}
	if len(servers) > 0 && !info.AgentCapabilities.McpCapabilities.Http {
		return fmt.Errorf("%w: agent %s", core.ErrAgentMCPNotSupported, name)
	}
	id := sdk.SessionId(turn.AgentSession)
	isNew := id == ""
	var offer choices
	switch {
	case isNew:
		created, err := conn.NewSession(ctx, sdk.NewSessionRequest{Cwd: turn.WorkDir, McpServers: servers})
		if err != nil {
			return explainRequest(name, "session/new", err)
		}
		id = created.SessionId
		offer = offered(created.ConfigOptions, created.Modes)
	case info.AgentCapabilities.SessionCapabilities.Resume != nil:
		resumed, err := conn.ResumeSession(ctx, sdk.ResumeSessionRequest{SessionId: id, Cwd: turn.WorkDir, McpServers: servers})
		if err != nil {
			return explainRequest(name, "session/resume", err)
		}
		offer = offered(resumed.ConfigOptions, resumed.Modes)
	case info.AgentCapabilities.LoadSession:
		client.replay(true)
		loaded, err := conn.LoadSession(ctx, sdk.LoadSessionRequest{SessionId: id, Cwd: turn.WorkDir, McpServers: servers})
		client.replay(false)
		if err != nil {
			return explainRequest(name, "session/load", err)
		}
		offer = offered(loaded.ConfigOptions, loaded.Modes)
	default:
		return fmt.Errorf("agent %s can neither resume nor load the thread's session", name)
	}
	if err := settle(ctx, conn, name, id, turn.Settings, offer); err != nil {
		return err
	}
	if ctx.Err() != nil {
		return context.Cause(ctx)
	}

	client.opened(id, isNew)
	if !isNew {
		if err := hooks.Prompting(); err != nil {
			return err
		}
	}
	// The prompt goes on when ctx ends: RunTurn asks the agent to cancel, and
	// the agent ends the prompt as cancelled.
	prompt := []sdk.ContentBlock{sdk.TextBlock(turn.Input)}
	if info.AgentCapabilities.PromptCapabilities.Image {
		for _, image := range turn.Images {
			prompt = append(prompt, sdk.ImageBlock(base64.StdEncoding.EncodeToString(image.Data), image.MIME))
		}
	}
	resp, err := conn.Prompt(context.WithoutCancel(ctx), sdk.PromptRequest{SessionId: id, Prompt: prompt})
	if err != nil {
		return explainRequest(name, "session/prompt", err)
	}
	switch resp.StopReason {
	case sdk.StopReasonEndTurn:
		if err := client.confirmNew(); err != nil {
			return err
		}
		return nil
	case sdk.StopReasonCancelled:
		if cause := context.Cause(ctx); cause != nil {
			return cause
		}
		return fmt.Errorf("agent %s cancelled the turn", name)
	default:
		return fmt.Errorf("agent %s stopped the turn: %s", name, resp.StopReason)
	}
}

// initialize opens the connection and checks the agent speaks the kernel's
// version of the protocol.
func initialize(ctx context.Context, conn *sdk.ClientSideConnection, name string) (sdk.InitializeResponse, error) {
	info, err := conn.Initialize(ctx, sdk.InitializeRequest{ProtocolVersion: sdk.ProtocolVersionNumber})
	if err != nil {
		return sdk.InitializeResponse{}, explainRequest(name, "initialize", err)
	}
	if info.ProtocolVersion != sdk.ProtocolVersionNumber {
		return sdk.InitializeResponse{}, fmt.Errorf("agent %s speaks ACP version %d; the kernel speaks %d", name, info.ProtocolVersion, sdk.ProtocolVersionNumber)
	}
	return info, nil
}

// explainRequest names the request an agent failed and why, in the words of
// the agent's error, and says what to do when the agent needs its owner to
// sign in.
func explainRequest(name, method string, err error) error {
	var reqErr *sdk.RequestError
	if !errors.As(err, &reqErr) {
		return fmt.Errorf("agent %s failed %s: %w", name, method, err)
	}
	if reqErr.Code == sdk.NewAuthRequired(nil).Code {
		return fmt.Errorf("agent %s needs a login: run its command line in a terminal and sign in, then send the message again", name)
	}
	reason := requestReason(reqErr)
	// A reason over several lines, as a program's standard error that an
	// adapter hands on, ends with what went wrong; the whole of it follows
	// below.
	if lines := strings.Split(reason, "\n"); len(lines) > 1 {
		return fmt.Errorf("agent %s failed %s: %s\n\n%s", name, method, strings.TrimSpace(lines[len(lines)-1]), reason)
	}
	return fmt.Errorf("agent %s failed %s: %s", name, method, reason)
}

// requestReason is what an agent's error says happened: its data when that
// is text, the details, message or error text its data carries, as some
// adapters put the reason in details, else its message with any other data
// after it.
func requestReason(e *sdk.RequestError) string {
	var text string
	if json.Unmarshal(e.Data, &text) == nil && strings.TrimSpace(text) != "" {
		return strings.TrimSpace(text)
	}
	var data struct {
		Details string `json:"details"`
		Message string `json:"message"`
		Error   string `json:"error"`
	}
	if json.Unmarshal(e.Data, &data) == nil {
		if reason := cmp.Or(strings.TrimSpace(data.Details), strings.TrimSpace(data.Message), strings.TrimSpace(data.Error)); reason != "" {
			return reason
		}
	}
	if len(e.Data) == 0 || string(e.Data) == "null" {
		return e.Message
	}
	return e.Message + ": " + string(e.Data)
}

// process is one turn's agent process, in a process group of its own so
// that killing it ends what it started.
type process struct {
	cmd    *exec.Cmd
	stdin  io.WriteCloser
	stdout io.ReadCloser
	stderr *tailBuffer
	exited chan error
}

// start starts the agent; ctx ending does not end it, as the turn asks the
// agent to stop first.
func start(ctx context.Context, agent config.AgentConfig, dir string, env []string) (*process, error) {
	cmd := exec.CommandContext(context.WithoutCancel(ctx), agent.Command[0], agent.Command[1:]...)
	cmd.Dir = dir
	cmd.Env = env
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	stderr := &tailBuffer{limit: stderrTail}
	cmd.Stderr = stderr
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return nil, err
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return nil, err
	}
	if err := local.StartYielding(cmd); err != nil {
		return nil, fmt.Errorf("start agent %s: %w", agent.Name, err)
	}
	p := &process{cmd: cmd, stdin: stdin, stdout: stdout, stderr: stderr, exited: make(chan error, 1)}
	go func() { p.exited <- cmd.Wait() }()
	return p, nil
}

// kill ends the agent's process group; a group already gone is ended.
func (p *process) kill() error {
	if err := syscall.Kill(-p.cmd.Process.Pid, syscall.SIGKILL); err != nil && !errors.Is(err, syscall.ESRCH) {
		return fmt.Errorf("kill the agent's processes: %w", err)
	}
	return nil
}

// close closes the agent's input and waits for it to exit, killing it when
// it does not; it returns how the process ended.
func (p *process) close() error {
	if err := p.stdin.Close(); err != nil {
		return err
	}
	select {
	case err := <-p.exited:
		return err
	case <-time.After(exitGrace):
		if err := p.kill(); err != nil {
			return err
		}
		return <-p.exited
	}
}

// explain adds to a failed turn how the agent's process ended and the last
// of what it wrote to standard error, after a blank line, so the failure's
// first line is why the turn failed.
func (p *process) explain(turnErr, exitErr error) error {
	var notes []string
	if exitErr != nil {
		notes = append(notes, "the agent exited: "+exitErr.Error())
	}
	if tail := strings.TrimSpace(p.stderr.String()); tail != "" {
		notes = append(notes, "its last output:\n"+tail)
	}
	if len(notes) == 0 {
		return turnErr
	}
	return fmt.Errorf("%w\n\n%s", turnErr, strings.Join(notes, "\n"))
}

// tailBuffer keeps the last limit bytes written to it.
type tailBuffer struct {
	mu    sync.Mutex
	limit int
	buf   []byte
}

func (b *tailBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.buf = append(b.buf, p...)
	if extra := len(b.buf) - b.limit; extra > 0 {
		b.buf = b.buf[extra:]
	}
	return len(p), nil
}

func (b *tailBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return string(b.buf)
}
