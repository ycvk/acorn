package acorntest

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	sdk "github.com/coder/acp-go-sdk"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// AgentScript is what the scripted ACP agent does. Each session plays the
// turns in order, one per prompt, across the agent's processes.
type AgentScript struct {
	Turns []AgentTurn `json:"turns"`
	// NoResume and NoLoad leave session/resume and session/load undeclared.
	NoResume bool `json:"no_resume,omitempty"`
	NoLoad   bool `json:"no_load,omitempty"`
	// NoMCPHTTP leaves mcpCapabilities.http false.
	NoMCPHTTP bool `json:"no_mcp_http,omitempty"`
	// Images declares that prompts may show images.
	Images bool `json:"images,omitempty"`
	// NeedsLogin answers every session request that the agent needs a login.
	NeedsLogin bool `json:"needs_login,omitempty"`
	// FailOpen answers every request that opens or reattaches a session
	// with an internal error carrying it as its data's details, the way
	// claude-agent-acp reports a Claude Code that exits.
	FailOpen string `json:"fail_open,omitempty"`
	// Stderr are lines the agent writes to standard error as it starts.
	Stderr []string `json:"stderr,omitempty"`
	// StallOpens is how many of the requests that open or reattach a
	// session, the first across the agent's processes, never answer, the
	// way an agent that is slow to start does: each is logged as stall with
	// its method and hangs until the agent's input closes.
	StallOpens int `json:"stall_opens,omitempty"`
	// StallSettle is how many of the requests that set a session's model or
	// mode, the first across the agent's processes, never answer: each is
	// logged as stall with its method and hangs until the agent's input
	// closes.
	StallSettle int `json:"stall_settle,omitempty"`
	// StallPrompts is how many of the first session/prompt requests across
	// the agent's processes hold before producing any turn output until
	// cancelled.
	StallPrompts int `json:"stall_prompts,omitempty"`
	// PersistOnActivity leaves a new session in memory until its first turn
	// produces activity or finishes, the way claude-agent-acp does: a later
	// process asked to resume or load an unwritten session answers with
	// -32002 Resource not found.
	PersistOnActivity bool `json:"persist_on_activity,omitempty"`
	// Env names variables the agent logs, when it starts, whether it has.
	Env []string `json:"env,omitempty"`
	// Models and Modes are the values of the model and the permission mode
	// the agent offers, as config options of category model and mode beside
	// an effort option; the first is current when a process opens a session.
	// GroupModels reports the models in a group each.
	Models      []string `json:"models,omitempty"`
	Modes       []string `json:"modes,omitempty"`
	GroupModels bool     `json:"group_models,omitempty"`
	// Efforts are the values of the effort option while the session has a
	// model, by the model; a model it leaves out has low and high.
	Efforts map[string][]string `json:"efforts,omitempty"`
	// ModesOnly reports Modes as the session's modes and no config options.
	ModesOnly bool `json:"modes_only,omitempty"`
	// SessionOptions declares and answers session/options.
	SessionOptions bool `json:"session_options,omitempty"`
	// Coerce sets a value asked for to another one instead.
	Coerce map[string]string `json:"coerce,omitempty"`
}

// AgentTurn is one prompt's turn: its steps, then its stop reason, empty
// for end_turn.
type AgentTurn struct {
	Steps      []AgentStep `json:"steps"`
	StopReason string      `json:"stop_reason,omitempty"`
}

// AgentStep is one thing the agent does in a turn; set one field.
type AgentStep struct {
	// Say and Think stream text in two chunks.
	Say   string           `json:"say,omitempty"`
	Think string           `json:"think,omitempty"`
	Plan  []AgentPlanEntry `json:"plan,omitempty"`
	Tool  *AgentTool       `json:"tool,omitempty"`
	// MCP connects to an HTTP MCP server mounted into the session (or saved
	// by an earlier turn) with the real Streamable HTTP client.
	MCP *AgentMCPCall `json:"mcp,omitempty"`
	// WaitCancel holds the turn until the client cancels it; the turn then
	// stops as cancelled.
	WaitCancel bool `json:"wait_cancel,omitempty"`
	// Exit ends the agent's process in the middle of the turn.
	Exit bool `json:"exit,omitempty"`
}

// AgentPlanEntry is a step of the agent's plan; Status is pending,
// in_progress or completed.
type AgentPlanEntry struct {
	Content string `json:"content"`
	Status  string `json:"status"`
}

// AgentTool is a tool call the agent reports and carries out itself.
type AgentTool struct {
	ID    string         `json:"id"`
	Kind  string         `json:"kind"`
	Title string         `json:"title"`
	Input map[string]any `json:"input,omitempty"`
	// Output is what the call returns, as text content and raw output.
	Output string `json:"output,omitempty"`
	Fail   bool   `json:"fail,omitempty"`
	// Ask asks the client's permission first; a refusal fails the call
	// without carrying it out, and a cancelled answer, or a cancel of the
	// turn while it asks, stops the turn. AskInModes asks the same way when
	// the session's permission mode is one of them.
	Ask        bool     `json:"ask,omitempty"`
	AskInModes []string `json:"ask_in_modes,omitempty"`
	// Write is a file the call writes in the working directory, with Output
	// as its content.
	Write string `json:"write,omitempty"`
	// Exec runs a command in the session working directory when set.
	Exec []string `json:"exec,omitempty"`
	// Late reports the call first with only its name, then its kind and
	// title in an update, the way Grok does.
	Late bool `json:"late,omitempty"`
	// HoldUntilCancel keeps the call in progress until the turn is
	// cancelled; the call then fails with what Claude Code reports for a call
	// cut short, and the turn stops as cancelled.
	HoldUntilCancel bool `json:"hold_until_cancel,omitempty"`
}

// claudeCodeRefusal is what Claude Code reports for a call cut short as its
// turn is cancelled.
const claudeCodeRefusal = "The user doesn't want to proceed with this tool use. The tool use was rejected (eg. if it was a file edit, the new_string was NOT written to the file). STOP what you are doing and wait for the user to tell you how to proceed."

// AgentMCPCall exercises a mounted HTTP MCP server from inside the scripted
// agent process: Server, the only one mounted when empty.
type AgentMCPCall struct {
	Server     string         `json:"server,omitempty"`
	SaveAs     string         `json:"save_as,omitempty"`
	ReplayFrom string         `json:"replay_from,omitempty"`
	ListTools  bool           `json:"list_tools,omitempty"`
	Tool       string         `json:"tool,omitempty"`
	Args       map[string]any `json:"args,omitempty"`
	// ExtractFromPrompt populates arg keys by taking the next whitespace-delimited
	// token after the named prefix in the current prompt.
	ExtractFromPrompt map[string]string `json:"extract_from_prompt,omitempty"`
	ExpectError       bool              `json:"expect_error,omitempty"`
	SayResult         bool              `json:"say_result,omitempty"`
}

// AgentLogEntry is one thing the scripted agent saw: a request, a
// permission answer, or a variable it has.
type AgentLogEntry struct {
	// Method is initialize, session/new, session/resume, session/load,
	// session/options, session/set_config_option, session/set_mode,
	// session/prompt, session/cancel, permission, env or stall.
	Method  string `json:"method"`
	Session string `json:"session,omitempty"`
	// Text is the prompt, the option set as id=value, the mode set, the
	// chosen permission option or cancelled, the variable's name, or the
	// method of the request that stalls.
	Text string `json:"text,omitempty"`
	// Images are the media types of the images a prompt shows.
	Images []string `json:"images,omitempty"`
	// Cwd is where the process runs, for initialize, or the session's
	// directory.
	Cwd        string   `json:"cwd,omitempty"`
	Present    bool     `json:"present,omitempty"`
	MCPServers []string `json:"mcp_servers,omitempty"`
}

// agentArg is the first argument of a test binary started as the agent.
const agentArg = "acorntest-agent"

// Agent is the scripted ACP agent of one test: the command that starts it
// and the files it keeps beside its script.
type Agent struct {
	Command []string
	dir     string
}

// NewAgent writes script for an agent the test binary itself plays; the
// package's TestMain calls ServeAgentIfAsked first.
func NewAgent(t testing.TB, script AgentScript) *Agent {
	t.Helper()
	self, err := os.Executable()
	if err != nil {
		t.Fatalf("find the test binary: %v", err)
	}
	dir := t.TempDir()
	body, err := json.Marshal(script)
	if err != nil {
		t.Fatalf("encode agent script: %v", err)
	}
	path := filepath.Join(dir, "script.json")
	if err := os.WriteFile(path, body, 0o600); err != nil {
		t.Fatalf("write agent script: %v", err)
	}
	return &Agent{Command: []string{self, agentArg, path}, dir: dir}
}

// Config is an agents section that names this agent name.
func (a *Agent) Config(name string) string {
	command, err := json.Marshal(a.Command)
	if err != nil {
		panic(err)
	}
	return fmt.Sprintf("agents:\n  - name: %s\n    command: %s\n", name, command)
}

// Log reads what the agent saw so far, in order.
func (a *Agent) Log(t testing.TB) []AgentLogEntry {
	t.Helper()
	file, err := os.Open(filepath.Join(a.dir, "agent.log"))
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		t.Fatalf("open agent log: %v", err)
	}
	defer file.Close()
	var entries []AgentLogEntry
	scanner := bufio.NewScanner(file)
	for scanner.Scan() {
		var entry AgentLogEntry
		if err := json.Unmarshal(scanner.Bytes(), &entry); err != nil {
			t.Fatalf("read agent log: %v", err)
		}
		entries = append(entries, entry)
	}
	if err := scanner.Err(); err != nil {
		t.Fatalf("read agent log: %v", err)
	}
	return entries
}

// Logged lists the entries of the agent's log with method.
func (a *Agent) Logged(t testing.TB, method string) []AgentLogEntry {
	t.Helper()
	var found []AgentLogEntry
	for _, entry := range a.Log(t) {
		if entry.Method == method {
			found = append(found, entry)
		}
	}
	return found
}

// ServeAgentIfAsked plays the scripted ACP agent or the scripted Claude Code
// on standard input and output and exits when the test binary was started as
// one. A package whose tests start either calls it first in TestMain.
func ServeAgentIfAsked() {
	serveClaudeIfAsked()
	serveCodexIfAsked()
	if len(os.Args) < 3 || os.Args[1] != agentArg {
		return
	}
	if err := serveAgent(os.Args[2], os.Stdin, os.Stdout); err != nil {
		fmt.Fprintln(os.Stderr, "scripted agent:", err)
		os.Exit(1)
	}
	os.Exit(0)
}

func serveAgent(scriptPath string, in io.Reader, out io.Writer) error {
	body, err := os.ReadFile(scriptPath)
	if err != nil {
		return err
	}
	agent := &scriptedAgent{dir: filepath.Dir(scriptPath)}
	if err := json.Unmarshal(body, &agent.script); err != nil {
		return err
	}
	agent.conn = sdk.NewAgentSideConnection(agent, out, in)
	<-agent.conn.Done()
	return nil
}

type scriptedAgent struct {
	script AgentScript
	dir    string
	conn   *sdk.AgentSideConnection

	mu      sync.Mutex
	servers map[string]sdk.McpServerHttpInline
	// current holds the session's value of each config option, by id.
	current map[string]string
	// live holds new sessions not yet persisted to disk under PersistOnActivity.
	live map[sdk.SessionId]bool
}

var (
	_ sdk.AgentLoader                 = (*scriptedAgent)(nil)
	_ sdk.AgentUnstableSessionOptions = (*scriptedAgent)(nil)
)

func (a *scriptedAgent) Initialize(context.Context, sdk.InitializeRequest) (sdk.InitializeResponse, error) {
	wd, err := os.Getwd()
	if err != nil {
		return sdk.InitializeResponse{}, err
	}
	if err := a.log(AgentLogEntry{Method: "initialize", Cwd: wd}); err != nil {
		return sdk.InitializeResponse{}, err
	}
	for _, line := range a.script.Stderr {
		fmt.Fprintln(os.Stderr, line)
	}
	for _, name := range a.script.Env {
		_, present := os.LookupEnv(name)
		if err := a.log(AgentLogEntry{Method: "env", Text: name, Present: present}); err != nil {
			return sdk.InitializeResponse{}, err
		}
	}
	capabilities := sdk.AgentCapabilities{
		LoadSession:        !a.script.NoLoad,
		McpCapabilities:    sdk.McpCapabilities{Http: !a.script.NoMCPHTTP},
		PromptCapabilities: sdk.PromptCapabilities{Image: a.script.Images},
	}
	if !a.script.NoResume {
		capabilities.SessionCapabilities.Resume = &sdk.SessionResumeCapabilities{}
	}
	if a.script.SessionOptions {
		capabilities.SessionCapabilities.Options = &sdk.SessionOptionsCapabilities{}
	}
	return sdk.InitializeResponse{ProtocolVersion: sdk.ProtocolVersionNumber, AgentCapabilities: capabilities, AuthMethods: []sdk.AuthMethod{}}, nil
}

func (a *scriptedAgent) NewSession(_ context.Context, p sdk.NewSessionRequest) (sdk.NewSessionResponse, error) {
	if a.script.NeedsLogin {
		return sdk.NewSessionResponse{}, sdk.NewAuthRequired(nil)
	}
	if a.script.FailOpen != "" {
		return sdk.NewSessionResponse{}, sdk.NewInternalError(map[string]any{"details": a.script.FailOpen})
	}
	if err := a.stall("session/new"); err != nil {
		return sdk.NewSessionResponse{}, err
	}
	names := a.recordMCPServers(p.McpServers)
	id := sdk.SessionId(fmt.Sprintf("fake_%d", time.Now().UnixNano()))
	if a.script.PersistOnActivity {
		a.mu.Lock()
		if a.live == nil {
			a.live = map[sdk.SessionId]bool{}
		}
		a.live[id] = true
		a.mu.Unlock()
	} else if err := a.saveSession(id, nil); err != nil {
		return sdk.NewSessionResponse{}, err
	}
	options, modes := a.open()
	return sdk.NewSessionResponse{SessionId: id, ConfigOptions: options, Modes: modes}, a.log(AgentLogEntry{Method: "session/new", Session: string(id), Cwd: p.Cwd, MCPServers: names})
}

// UnstableSessionOptions answers with the options a new session starts with.
func (a *scriptedAgent) UnstableSessionOptions(_ context.Context, p sdk.UnstableSessionOptionsRequest) (sdk.UnstableSessionOptionsResponse, error) {
	if !a.script.SessionOptions {
		return sdk.UnstableSessionOptionsResponse{}, sdk.NewMethodNotFound(sdk.AgentMethodSessionOptions)
	}
	if a.script.NeedsLogin {
		return sdk.UnstableSessionOptionsResponse{}, sdk.NewAuthRequired(nil)
	}
	options, modes := a.open()
	return sdk.UnstableSessionOptionsResponse{ConfigOptions: options, Modes: modes}, a.log(AgentLogEntry{Method: "session/options", Cwd: p.Cwd})
}

func (a *scriptedAgent) ResumeSession(_ context.Context, p sdk.ResumeSessionRequest) (sdk.ResumeSessionResponse, error) {
	if a.script.NoResume {
		return sdk.ResumeSessionResponse{}, sdk.NewMethodNotFound(sdk.AgentMethodSessionResume)
	}
	if err := a.reattach("session/resume", p.SessionId, p.Cwd, p.McpServers); err != nil {
		return sdk.ResumeSessionResponse{}, err
	}
	options, modes := a.open()
	return sdk.ResumeSessionResponse{ConfigOptions: options, Modes: modes}, nil
}

func (a *scriptedAgent) LoadSession(ctx context.Context, p sdk.LoadSessionRequest) (sdk.LoadSessionResponse, error) {
	if a.script.NoLoad {
		return sdk.LoadSessionResponse{}, sdk.NewMethodNotFound(sdk.AgentMethodSessionLoad)
	}
	if err := a.reattach("session/load", p.SessionId, p.Cwd, p.McpServers); err != nil {
		return sdk.LoadSessionResponse{}, err
	}
	prompts, err := a.sessionPrompts(p.SessionId)
	if err != nil {
		return sdk.LoadSessionResponse{}, err
	}
	for i, prompt := range prompts {
		replay := []sdk.SessionUpdate{
			sdk.UpdateUserMessageText(prompt),
			sdk.StartToolCall(sdk.ToolCallId(fmt.Sprintf("replayed_%d", i)), "replayed call", sdk.WithStartKind(sdk.ToolKindRead), sdk.WithStartStatus(sdk.ToolCallStatusCompleted)),
			sdk.UpdateAgentMessageText("replayed reply"),
		}
		for _, update := range replay {
			if err := a.conn.SessionUpdate(ctx, sdk.SessionNotification{SessionId: p.SessionId, Update: update}); err != nil {
				return sdk.LoadSessionResponse{}, err
			}
		}
	}
	options, modes := a.open()
	return sdk.LoadSessionResponse{ConfigOptions: options, Modes: modes}, nil
}

func (a *scriptedAgent) reattach(method string, id sdk.SessionId, cwd string, servers []sdk.McpServer) error {
	if a.script.NeedsLogin {
		return sdk.NewAuthRequired(nil)
	}
	if a.script.FailOpen != "" {
		return sdk.NewInternalError(map[string]any{"details": a.script.FailOpen})
	}
	if err := a.stall(method); err != nil {
		return err
	}
	if _, err := a.sessionPrompts(id); err != nil {
		return err
	}
	names := a.recordMCPServers(servers)
	return a.log(AgentLogEntry{Method: method, Session: string(id), Cwd: cwd, MCPServers: names})
}

// stall hangs the request of method until the agent's input closes while
// fewer than limit requests stalled under counter before it, and returns
// nil otherwise.
func (a *scriptedAgent) stall(method string) error {
	return a.stallCounter("stalls", a.script.StallOpens, method)
}

func (a *scriptedAgent) stallSettle(method string) error {
	return a.stallCounter("stalls-settle", a.script.StallSettle, method)
}

func (a *scriptedAgent) stallCounter(counter string, limit int, method string) error {
	stalls, err := a.countStall(counter, limit)
	if err != nil || !stalls {
		return err
	}
	if err := a.log(AgentLogEntry{Method: "stall", Text: method}); err != nil {
		return err
	}
	<-a.conn.Done()
	return fmt.Errorf("%s stalled until the input closed", method)
}

// countStall reports whether the next request stalls under counter, and
// counts it when it does.
func (a *scriptedAgent) countStall(counter string, limit int) (bool, error) {
	if limit <= 0 {
		return false, nil
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	path := filepath.Join(a.dir, counter)
	counted, err := os.ReadFile(path)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return false, err
	}
	if len(counted) >= limit {
		return false, nil
	}
	return true, os.WriteFile(path, append(counted, '.'), 0o600)
}

func (a *scriptedAgent) recordMCPServers(servers []sdk.McpServer) []string {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.servers = make(map[string]sdk.McpServerHttpInline, len(servers))
	names := make([]string, 0, len(servers))
	for _, srv := range servers {
		if srv.Http == nil {
			continue
		}
		a.servers[srv.Http.Name] = *srv.Http
		names = append(names, srv.Http.Name)
	}
	return names
}

func (a *scriptedAgent) Prompt(ctx context.Context, p sdk.PromptRequest) (sdk.PromptResponse, error) {
	var text strings.Builder
	var images []string
	for _, block := range p.Prompt {
		if block.Text != nil {
			text.WriteString(block.Text.Text)
		}
		if block.Image != nil {
			images = append(images, block.Image.MimeType)
		}
	}
	if err := a.log(AgentLogEntry{Method: "session/prompt", Session: string(p.SessionId), Text: text.String(), Images: images}); err != nil {
		return sdk.PromptResponse{}, err
	}
	prompts, err := a.sessionPrompts(p.SessionId)
	deferredSave := false
	if err != nil {
		a.mu.Lock()
		isLive := a.live[p.SessionId]
		a.mu.Unlock()
		if !isLive {
			return sdk.PromptResponse{}, err
		}
		prompts = nil
		deferredSave = true
	}
	if stalledPrompt, err := a.countStall("stalls-prompt", a.script.StallPrompts); err != nil {
		return sdk.PromptResponse{}, err
	} else if stalledPrompt {
		<-ctx.Done()
		return sdk.PromptResponse{StopReason: sdk.StopReasonCancelled}, nil
	}
	if len(prompts) >= len(a.script.Turns) {
		return sdk.PromptResponse{}, sdk.NewInternalError(map[string]any{"error": fmt.Sprintf("no scripted turn %d", len(prompts)+1)})
	}
	turn := a.script.Turns[len(prompts)]
	persist := func() error {
		if !deferredSave {
			return nil
		}
		deferredSave = false
		return a.saveSession(p.SessionId, append(prompts, text.String()))
	}
	if !deferredSave {
		if err := a.saveSession(p.SessionId, append(prompts, text.String())); err != nil {
			return sdk.PromptResponse{}, err
		}
	}
	play := &turnPlayer{agent: a, session: p.SessionId, prompt: text.String()}
	noise := []sdk.SessionUpdate{
		{AvailableCommandsUpdate: &sdk.SessionAvailableCommandsUpdate{AvailableCommands: []sdk.AvailableCommand{{Name: "compact", Description: "Compact the conversation"}}}},
		{SessionInfoUpdate: &sdk.SessionSessionInfoUpdate{Title: sdk.PatchSet("scripted")}},
		{UsageUpdate: &sdk.SessionUsageUpdate{Used: 100, Size: 1000}},
	}
	for _, update := range noise {
		if err := play.send(ctx, update); err != nil {
			return sdk.PromptResponse{}, err
		}
	}
	for _, step := range turn.Steps {
		if !step.WaitCancel && !step.Exit {
			if err := persist(); err != nil {
				return sdk.PromptResponse{}, err
			}
		}
		stop, err := play.step(ctx, step)
		if err != nil {
			return sdk.PromptResponse{}, err
		}
		if stop != "" {
			return sdk.PromptResponse{StopReason: stop}, nil
		}
	}
	if err := persist(); err != nil {
		return sdk.PromptResponse{}, err
	}
	if turn.StopReason != "" {
		return sdk.PromptResponse{StopReason: sdk.StopReason(turn.StopReason)}, nil
	}
	return sdk.PromptResponse{StopReason: sdk.StopReasonEndTurn}, nil
}

// Cancel logs the cancel; the connection itself ends the context of the
// session's prompt.
func (a *scriptedAgent) Cancel(_ context.Context, p sdk.CancelNotification) error {
	return a.log(AgentLogEntry{Method: "session/cancel", Session: string(p.SessionId)})
}

func (*scriptedAgent) Authenticate(context.Context, sdk.AuthenticateRequest) (sdk.AuthenticateResponse, error) {
	return sdk.AuthenticateResponse{}, sdk.NewMethodNotFound(sdk.AgentMethodAuthenticate)
}

func (*scriptedAgent) Logout(context.Context, sdk.LogoutRequest) (sdk.LogoutResponse, error) {
	return sdk.LogoutResponse{}, sdk.NewMethodNotFound(sdk.AgentMethodLogout)
}

func (*scriptedAgent) CloseSession(context.Context, sdk.CloseSessionRequest) (sdk.CloseSessionResponse, error) {
	return sdk.CloseSessionResponse{}, sdk.NewMethodNotFound(sdk.AgentMethodSessionClose)
}

func (*scriptedAgent) DeleteSession(context.Context, sdk.DeleteSessionRequest) (sdk.DeleteSessionResponse, error) {
	return sdk.DeleteSessionResponse{}, sdk.NewMethodNotFound(sdk.AgentMethodSessionDelete)
}

func (*scriptedAgent) ListSessions(context.Context, sdk.ListSessionsRequest) (sdk.ListSessionsResponse, error) {
	return sdk.ListSessionsResponse{}, sdk.NewMethodNotFound(sdk.AgentMethodSessionList)
}

// open starts a session at the first value of each option and returns
// what the session reports: its config options and its modes.
func (a *scriptedAgent) open() ([]sdk.SessionConfigOption, *sdk.SessionModeState) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.current = map[string]string{}
	if len(a.script.Models) > 0 {
		a.current["model"] = a.script.Models[0]
	}
	for id, values := range a.choices() {
		if len(values) > 0 {
			a.current[id] = values[0]
		}
	}
	return a.reported()
}

// choices are the values of each config option the agent offers, by id.
func (a *scriptedAgent) choices() map[string][]string {
	if a.script.ModesOnly {
		return map[string][]string{"mode": a.script.Modes}
	}
	choices := map[string][]string{}
	if len(a.script.Models) > 0 {
		choices["model"] = a.script.Models
	}
	if len(a.script.Modes) > 0 {
		choices["mode"] = a.script.Modes
	}
	if len(choices) > 0 {
		choices["effort"] = []string{"low", "high"}
		if levels, ok := a.script.Efforts[a.current["model"]]; ok {
			choices["effort"] = levels
		}
	}
	return choices
}

// reported is what the session reports with a.mu held.
func (a *scriptedAgent) reported() ([]sdk.SessionConfigOption, *sdk.SessionModeState) {
	var modes *sdk.SessionModeState
	if len(a.script.Modes) > 0 {
		modes = &sdk.SessionModeState{CurrentModeId: sdk.SessionModeId(a.current["mode"])}
		for _, id := range a.script.Modes {
			modes.AvailableModes = append(modes.AvailableModes, sdk.SessionMode{Id: sdk.SessionModeId(id), Name: ValueName(id)})
		}
	}
	if a.script.ModesOnly {
		return nil, modes
	}
	var options []sdk.SessionConfigOption
	choices := a.choices()
	for _, option := range []struct {
		id       string
		category sdk.SessionConfigOptionCategory
	}{{"model", sdk.SessionConfigOptionCategoryModel}, {"effort", sdk.SessionConfigOptionCategoryThoughtLevel}, {"mode", sdk.SessionConfigOptionCategoryMode}} {
		values, ok := choices[option.id]
		if !ok || len(values) == 0 {
			continue
		}
		listed := make([]sdk.SessionConfigSelectOption, 0, len(values))
		for _, v := range values {
			description := "the " + v + " " + option.id
			listed = append(listed, sdk.SessionConfigSelectOption{Value: sdk.SessionConfigValueId(v), Name: ValueName(v), Description: &description})
		}
		var offered sdk.SessionConfigSelectOptions
		if option.id == "model" && a.script.GroupModels {
			groups := make(sdk.SessionConfigSelectOptionsGrouped, 0, len(listed))
			for _, v := range listed {
				groups = append(groups, sdk.SessionConfigSelectGroup{Group: sdk.SessionConfigGroupId(v.Value), Name: v.Name, Options: []sdk.SessionConfigSelectOption{v}})
			}
			offered.Grouped = &groups
		} else {
			ungrouped := sdk.SessionConfigSelectOptionsUngrouped(listed)
			offered.Ungrouped = &ungrouped
		}
		category := option.category
		options = append(options, sdk.SessionConfigOption{Select: &sdk.SessionConfigOptionSelect{
			Id: sdk.SessionConfigId(option.id), Name: ValueName(option.id), Category: &category,
			CurrentValue: sdk.SessionConfigValueId(a.current[option.id]), Options: offered, Type: "select",
		}})
	}
	return options, modes
}

// ValueName is the name the scripted agent gives a value: the value with its
// first letter in upper case.
func ValueName(value string) string {
	if value == "" {
		return ""
	}
	return strings.ToUpper(value[:1]) + value[1:]
}

func (a *scriptedAgent) SetSessionConfigOption(_ context.Context, p sdk.SetSessionConfigOptionRequest) (sdk.SetSessionConfigOptionResponse, error) {
	if a.script.ModesOnly || p.ValueId == nil {
		return sdk.SetSessionConfigOptionResponse{}, sdk.NewMethodNotFound(sdk.AgentMethodSessionSetConfigOption)
	}
	if err := a.stallSettle("session/set_config_option"); err != nil {
		return sdk.SetSessionConfigOptionResponse{}, err
	}
	id, value := string(p.ValueId.ConfigId), string(p.ValueId.Value)
	if err := a.choose(id, value); err != nil {
		return sdk.SetSessionConfigOptionResponse{}, err
	}
	a.mu.Lock()
	options, _ := a.reported()
	a.mu.Unlock()
	return sdk.SetSessionConfigOptionResponse{ConfigOptions: options}, a.log(AgentLogEntry{Method: "session/set_config_option", Session: string(p.ValueId.SessionId), Text: id + "=" + value})
}

func (a *scriptedAgent) SetSessionMode(_ context.Context, p sdk.SetSessionModeRequest) (sdk.SetSessionModeResponse, error) {
	if len(a.script.Modes) == 0 {
		return sdk.SetSessionModeResponse{}, sdk.NewMethodNotFound(sdk.AgentMethodSessionSetMode)
	}
	if err := a.stallSettle("session/set_mode"); err != nil {
		return sdk.SetSessionModeResponse{}, err
	}
	if err := a.choose("mode", string(p.ModeId)); err != nil {
		return sdk.SetSessionModeResponse{}, err
	}
	return sdk.SetSessionModeResponse{}, a.log(AgentLogEntry{Method: "session/set_mode", Session: string(p.SessionId), Text: string(p.ModeId)})
}

// choose sets the option id to value, or to what Coerce puts in its place,
// and refuses a value the agent does not offer.
func (a *scriptedAgent) choose(id, value string) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	values, ok := a.choices()[id]
	if !ok || !slices.Contains(values, value) {
		return sdk.NewInvalidParams(map[string]any{"error": fmt.Sprintf("no value %q for %s", value, id)})
	}
	if coerced, ok := a.script.Coerce[value]; ok {
		value = coerced
	}
	a.current[id] = value
	if levels := a.choices()["effort"]; id == "model" && len(levels) > 0 && !slices.Contains(levels, a.current["effort"]) {
		a.current["effort"] = levels[0]
	}
	return nil
}

// mode is the session's permission mode.
func (a *scriptedAgent) mode() string {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.current["mode"]
}

// turnPlayer plays the steps of one turn.
type turnPlayer struct {
	agent   *scriptedAgent
	session sdk.SessionId
	prompt  string
}

func (p *turnPlayer) send(ctx context.Context, update sdk.SessionUpdate) error {
	return p.agent.conn.SessionUpdate(ctx, sdk.SessionNotification{SessionId: p.session, Update: update})
}

// step plays one step and returns the turn's stop reason when the step ends
// the turn.
func (p *turnPlayer) step(ctx context.Context, step AgentStep) (sdk.StopReason, error) {
	switch {
	case step.Say != "":
		return "", p.chunks(ctx, step.Say, sdk.UpdateAgentMessageText)
	case step.Think != "":
		return "", p.chunks(ctx, step.Think, sdk.UpdateAgentThoughtText)
	case len(step.Plan) > 0:
		entries := make([]sdk.PlanEntry, 0, len(step.Plan))
		for _, entry := range step.Plan {
			entries = append(entries, sdk.PlanEntry{Content: entry.Content, Status: sdk.PlanEntryStatus(entry.Status), Priority: sdk.PlanEntryPriorityMedium})
		}
		return "", p.send(ctx, sdk.UpdatePlan(entries...))
	case step.Tool != nil:
		return p.tool(ctx, *step.Tool)
	case step.MCP != nil:
		return p.mcpCall(ctx, *step.MCP)
	case step.WaitCancel:
		<-ctx.Done()
		return sdk.StopReasonCancelled, nil
	case step.Exit:
		fmt.Fprintln(os.Stderr, "the scripted agent exits in the middle of its turn")
		os.Exit(3)
	}
	return "", errors.New("an agent step sets nothing")
}

func (p *turnPlayer) chunks(ctx context.Context, text string, chunk func(string) sdk.SessionUpdate) error {
	runes := []rune(text)
	half := len(runes) / 2
	for _, part := range []string{string(runes[:half]), string(runes[half:])} {
		if part == "" {
			continue
		}
		if err := p.send(ctx, chunk(part)); err != nil {
			return err
		}
	}
	return nil
}

func (p *turnPlayer) tool(ctx context.Context, tool AgentTool) (sdk.StopReason, error) {
	id := sdk.ToolCallId(tool.ID)
	kind := sdk.ToolKind(tool.Kind)
	if tool.Late {
		if err := p.send(ctx, sdk.StartToolCall(id, tool.ID, sdk.WithStartStatus(sdk.ToolCallStatusPending))); err != nil {
			return "", err
		}
		if err := p.send(ctx, sdk.UpdateToolCall(id, sdk.WithUpdateKind(kind), sdk.WithUpdateTitle(tool.Title), sdk.WithUpdateRawInput(tool.Input))); err != nil {
			return "", err
		}
	} else if err := p.send(ctx, sdk.StartToolCall(id, tool.Title, sdk.WithStartKind(kind), sdk.WithStartStatus(sdk.ToolCallStatusPending), sdk.WithStartRawInput(tool.Input))); err != nil {
		return "", err
	}
	if tool.Ask || slices.Contains(tool.AskInModes, p.agent.mode()) {
		allowed, err := p.ask(ctx, tool)
		if err != nil || allowed == "" {
			return sdk.StopReasonCancelled, err
		}
		if allowed != sdk.PermissionOptionKindAllowOnce {
			return "", p.send(ctx, sdk.UpdateToolCall(id, sdk.WithUpdateStatus(sdk.ToolCallStatusFailed), sdk.WithUpdateContent([]sdk.ToolCallContent{sdk.ToolContent(sdk.TextBlock("the owner refused"))})))
		}
	}
	if err := p.send(ctx, sdk.UpdateToolCall(id, sdk.WithUpdateStatus(sdk.ToolCallStatusInProgress))); err != nil {
		return "", err
	}
	if tool.HoldUntilCancel {
		<-ctx.Done()
		return sdk.StopReasonCancelled, p.send(context.WithoutCancel(ctx), sdk.UpdateToolCall(id,
			sdk.WithUpdateStatus(sdk.ToolCallStatusFailed),
			sdk.WithUpdateContent([]sdk.ToolCallContent{sdk.ToolContent(sdk.TextBlock(claudeCodeRefusal))}),
		))
	}
	if tool.Write != "" {
		if err := os.WriteFile(tool.Write, []byte(tool.Output), 0o600); err != nil {
			return "", err
		}
	}
	if len(tool.Exec) > 0 {
		cmd := exec.CommandContext(ctx, tool.Exec[0], tool.Exec[1:]...)
		out, err := cmd.CombinedOutput()
		if err != nil {
			return "", fmt.Errorf("scripted exec %v: %w\n%s", tool.Exec, err, out)
		}
		if tool.Output == "" {
			tool.Output = string(out)
		}
	}
	status := sdk.ToolCallStatusCompleted
	if tool.Fail {
		status = sdk.ToolCallStatusFailed
	}
	return "", p.send(ctx, sdk.UpdateToolCall(id,
		sdk.WithUpdateStatus(status),
		sdk.WithUpdateContent([]sdk.ToolCallContent{sdk.ToolContent(sdk.TextBlock(tool.Output))}),
		sdk.WithUpdateRawOutput(map[string]any{"output": tool.Output}),
	))
}

// ask asks the client's permission for tool and returns the kind of the
// option it chose, or empty when it cancelled.
func (p *turnPlayer) ask(ctx context.Context, tool AgentTool) (sdk.PermissionOptionKind, error) {
	options := []sdk.PermissionOption{
		{OptionId: "allow", Name: "Allow", Kind: sdk.PermissionOptionKindAllowOnce},
		{OptionId: "reject", Name: "Deny", Kind: sdk.PermissionOptionKindRejectOnce},
	}
	call := sdk.ToolCallUpdate{
		ToolCallId: sdk.ToolCallId(tool.ID),
		Title:      sdk.PatchSet(tool.Title),
		Kind:       sdk.PatchSet(sdk.ToolKind(tool.Kind)),
		RawInput:   sdk.PatchSet(json.RawMessage(mustJSON(tool.Input))),
	}
	if tool.Write != "" {
		// Like the agents that show an edit they ask about, the request
		// carries the change the call makes.
		path, err := filepath.Abs(tool.Write)
		if err != nil {
			return "", err
		}
		diff := sdk.ToolDiffContent(path, tool.Output)
		switch before, err := os.ReadFile(path); {
		case err == nil:
			diff = sdk.ToolDiffContent(path, tool.Output, string(before))
		case !errors.Is(err, os.ErrNotExist):
			return "", err
		}
		call.Content = sdk.PatchSet([]sdk.ToolCallContent{diff})
	}
	answer, err := p.agent.conn.RequestPermission(ctx, sdk.RequestPermissionRequest{
		SessionId: p.session,
		ToolCall:  call,
		Options:   options,
	})
	if err != nil && ctx.Err() == nil {
		return "", err
	}
	if err != nil || answer.Outcome.Selected == nil {
		return "", p.agent.log(AgentLogEntry{Method: "permission", Session: string(p.session), Text: "cancelled"})
	}
	for _, option := range options {
		if option.OptionId == answer.Outcome.Selected.OptionId {
			return option.Kind, p.agent.log(AgentLogEntry{Method: "permission", Session: string(p.session), Text: string(option.Kind)})
		}
	}
	return "", fmt.Errorf("the client chose option %q, which was not offered", answer.Outcome.Selected.OptionId)
}

type headerTransport struct {
	base    http.RoundTripper
	headers []sdk.HttpHeader
}

func (t *headerTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	cloned := req.Clone(req.Context())
	for _, h := range t.headers {
		cloned.Header.Set(h.Name, h.Value)
	}
	return t.base.RoundTrip(cloned)
}

func (p *turnPlayer) mcpCall(ctx context.Context, call AgentMCPCall) (sdk.StopReason, error) {
	srv, err := p.resolveMCPServer(call)
	if err != nil {
		return p.handleMCPError(ctx, call, err)
	}
	if call.SaveAs != "" {
		raw, err := json.Marshal(srv)
		if err != nil {
			return "", err
		}
		if err := os.WriteFile(filepath.Join(p.agent.dir, "mcp-"+call.SaveAs+".json"), raw, 0o600); err != nil {
			return "", err
		}
	}
	client := mcp.NewClient(&mcp.Implementation{Name: "acorntest-agent", Version: "1"}, nil)
	transport := &mcp.StreamableClientTransport{
		Endpoint:             srv.Url,
		HTTPClient:           &http.Client{Transport: &headerTransport{base: http.DefaultTransport, headers: srv.Headers}},
		MaxRetries:           -1,
		DisableStandaloneSSE: true,
	}
	session, err := client.Connect(ctx, transport, nil)
	if err != nil {
		return p.handleMCPError(ctx, call, err)
	}
	defer session.Close()

	if call.ListTools {
		listed, err := session.ListTools(ctx, nil)
		if err != nil {
			return p.handleMCPError(ctx, call, err)
		}
		names := make([]string, 0, len(listed.Tools))
		for _, tool := range listed.Tools {
			names = append(names, tool.Name)
		}
		slices.Sort(names)
		if err := p.agent.log(AgentLogEntry{Method: "mcp/list", Session: string(p.session), Text: strings.Join(names, ",")}); err != nil {
			return "", err
		}
	}
	if call.Tool != "" {
		args := make(map[string]any, len(call.Args)+len(call.ExtractFromPrompt))
		for k, v := range call.Args {
			args[k] = v
		}
		for argKey, prefix := range call.ExtractFromPrompt {
			_, after, ok := strings.Cut(p.prompt, prefix)
			if !ok {
				return p.handleMCPError(ctx, call, fmt.Errorf("prompt missing prefix %q for arg %s", prefix, argKey))
			}
			fields := strings.Fields(after)
			if len(fields) == 0 {
				return p.handleMCPError(ctx, call, fmt.Errorf("prompt has no token after prefix %q for arg %s", prefix, argKey))
			}
			args[argKey] = fields[0]
		}
		res, err := session.CallTool(ctx, &mcp.CallToolParams{Name: call.Tool, Arguments: args})
		if err != nil {
			return p.handleMCPError(ctx, call, err)
		}
		if res.IsError {
			msg := mcpResultText(res)
			if msg == "" {
				msg = "tool call returned error"
			}
			return p.handleMCPError(ctx, call, errors.New(msg))
		}
		text := mcpResultText(res)
		if err := p.agent.log(AgentLogEntry{Method: "mcp/call", Session: string(p.session), Text: text}); err != nil {
			return "", err
		}
		if call.SayResult && text != "" {
			if err := p.chunks(ctx, text, sdk.UpdateAgentMessageText); err != nil {
				return "", err
			}
		}
	}
	return "", nil
}

func (p *turnPlayer) resolveMCPServer(call AgentMCPCall) (sdk.McpServerHttpInline, error) {
	if call.ReplayFrom != "" {
		body, err := os.ReadFile(filepath.Join(p.agent.dir, "mcp-"+call.ReplayFrom+".json"))
		if err != nil {
			return sdk.McpServerHttpInline{}, err
		}
		var srv sdk.McpServerHttpInline
		if err := json.Unmarshal(body, &srv); err != nil {
			return sdk.McpServerHttpInline{}, err
		}
		return srv, nil
	}
	p.agent.mu.Lock()
	defer p.agent.mu.Unlock()
	name := call.Server
	if name == "" && len(p.agent.servers) == 1 {
		for only := range p.agent.servers {
			name = only
		}
	}
	srv, ok := p.agent.servers[name]
	if !ok {
		return sdk.McpServerHttpInline{}, fmt.Errorf("no mounted HTTP MCP server named %q", name)
	}
	return srv, nil
}

func (p *turnPlayer) handleMCPError(ctx context.Context, call AgentMCPCall, err error) (sdk.StopReason, error) {
	select {
	case <-ctx.Done():
		return sdk.StopReasonCancelled, nil
	default:
	}
	if call.ExpectError {
		return "", p.agent.log(AgentLogEntry{Method: "mcp/error", Session: string(p.session), Text: err.Error()})
	}
	return "", err
}

func mcpResultText(res *mcp.CallToolResult) string {
	var parts []string
	for _, item := range res.Content {
		if text, ok := item.(*mcp.TextContent); ok {
			parts = append(parts, text.Text)
		}
	}
	return strings.Join(parts, "\n")
}

func (a *scriptedAgent) log(entry AgentLogEntry) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	file, err := os.OpenFile(filepath.Join(a.dir, "agent.log"), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	line, err := json.Marshal(entry)
	if err != nil {
		return errors.Join(err, file.Close())
	}
	_, err = file.Write(append(line, '\n'))
	return errors.Join(err, file.Close())
}

// sessionPrompts reads the prompts a session has played, or fails as the
// agent does for a session it does not know.
func (a *scriptedAgent) sessionPrompts(id sdk.SessionId) ([]string, error) {
	sessions, err := a.sessions()
	if err != nil {
		return nil, err
	}
	prompts, ok := sessions[id]
	if !ok {
		return nil, sdk.NewRequestError(-32002, "Resource not found", map[string]any{"sessionId": id})
	}
	return prompts, nil
}

func (a *scriptedAgent) saveSession(id sdk.SessionId, prompts []string) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	sessions, err := a.readSessions()
	if err != nil {
		return err
	}
	if prompts == nil {
		prompts = []string{}
	}
	sessions[id] = prompts
	body, err := json.Marshal(sessions)
	if err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(a.dir, "sessions.json"), body, 0o600)
}

func (a *scriptedAgent) sessions() (map[sdk.SessionId][]string, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.readSessions()
}

func (a *scriptedAgent) readSessions() (map[sdk.SessionId][]string, error) {
	body, err := os.ReadFile(filepath.Join(a.dir, "sessions.json"))
	if errors.Is(err, os.ErrNotExist) {
		return map[sdk.SessionId][]string{}, nil
	}
	if err != nil {
		return nil, err
	}
	sessions := map[sdk.SessionId][]string{}
	return sessions, json.Unmarshal(body, &sessions)
}
