package acorntest

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// ClaudeScript is what the scripted Claude Code does. Each session plays the
// turns in order, one per message it is sent, across the processes that
// resume it.
type ClaudeScript struct {
	Turns []ClaudeTurn `json:"turns"`
	// Version is the version initialize reports; empty is 2.1.351.
	Version string `json:"version,omitempty"`
	// Models are the values of the models initialize offers; empty offers
	// default, sonnet and haiku.
	Models []string `json:"models,omitempty"`
	// Running is the model a process starts with, as the owner's settings
	// choose it; empty is the first it offers.
	Running string `json:"running,omitempty"`
	// Efforts are the levels of effort a model takes, by its value; a model
	// it leaves out takes low, medium and high.
	Efforts map[string][]string `json:"efforts,omitempty"`
	// MCPSource, MCPURL and MCPStatus replace what mcp_status reports of the
	// mounted servers: where they came from (dynamic), their address and
	// their status (connected). MCPPending is how many mcp_status answers of
	// a process report them pending first.
	MCPSource  string `json:"mcp_source,omitempty"`
	MCPURL     string `json:"mcp_url,omitempty"`
	MCPStatus  string `json:"mcp_status,omitempty"`
	MCPPending int    `json:"mcp_pending,omitempty"`
	// Env names variables the process logs, as it starts, whether it has.
	Env []string `json:"env,omitempty"`
	// NeedsLogin answers every message the way Claude Code that is not
	// signed in does.
	NeedsLogin bool `json:"needs_login,omitempty"`
	// Request is a control request the process sends the client as its
	// first turn starts, which it waits for an answer to.
	Request string `json:"request,omitempty"`
}

// ClaudeTurn is the turn that answers one message: its steps, then its
// result, which fails with Fail when set. Background is a turn the process
// starts on its own once this one ended.
type ClaudeTurn struct {
	Steps      []ClaudeStep      `json:"steps"`
	Fail       string            `json:"fail,omitempty"`
	Background *ClaudeBackground `json:"background,omitempty"`
}

// ClaudeBackground is a turn the process starts on its own after Delay, as
// Claude Code does once a background task ends: a task notification with
// Summary, then the turn's steps.
type ClaudeBackground struct {
	Delay   time.Duration `json:"delay"`
	Summary string        `json:"summary,omitempty"`
	Steps   []ClaudeStep  `json:"steps"`
}

// ClaudeStep is one thing the process does in a turn; set one field.
type ClaudeStep struct {
	// Say and Think stream text in two deltas, then the whole message.
	Say   string      `json:"say,omitempty"`
	Think string      `json:"think,omitempty"`
	Tool  *ClaudeTool `json:"tool,omitempty"`
	// Questions asks them with AskUserQuestion.
	Questions []ClaudeQuestion `json:"questions,omitempty"`
	// Plan asks to leave plan mode with ExitPlanMode and this plan.
	Plan string `json:"plan,omitempty"`
	// Todos writes the todo list with TodoWrite.
	Todos []ClaudeTodo `json:"todos,omitempty"`
	// MCP calls a tool of a mounted server with the real Streamable HTTP
	// client.
	MCP *ClaudeMCPCall `json:"mcp,omitempty"`
	// Hold runs a command until the client interrupts the turn, which then
	// ends in error; HoldForever runs one that an interrupt does not end.
	Hold        bool `json:"hold,omitempty"`
	HoldForever bool `json:"hold_forever,omitempty"`
	// Pause waits this long, making no call, as while the model writes.
	Pause time.Duration `json:"pause,omitempty"`
	// Exit ends the process in the middle of the turn.
	Exit bool `json:"exit,omitempty"`
	// Limits reports the five-hour and seven-day windows used this much;
	// they reset some hours and some days after the process started.
	Limits []float64 `json:"limits,omitempty"`
	// Context starts a model call that reads this many tokens, of the
	// ClaudeContextWindow of the model.
	Context int64 `json:"context,omitempty"`
}

// ClaudeContextWindow is the context window of the scripted Claude Code's
// model, which it reports as a turn ends, as Claude Code does.
const ClaudeContextWindow = 200_000

// ClaudeTool is a call the process makes and carries out itself. Ask asks
// the client's permission first; a refusal fails the call without carrying
// it out. Write is a file in the working directory the call writes with
// Output; Exec is a command it runs there, whose output is the call's when
// Output is empty. Await has the call return once the client sent a message
// during it, which the turn reads with the call's result, or leaves unread
// with Unread, as one that came too late for it; messages a turn leaves
// unread start the session's next turns before the process is idle.
type ClaudeTool struct {
	ID     string         `json:"id"`
	Name   string         `json:"name"`
	Input  map[string]any `json:"input,omitempty"`
	Output string         `json:"output,omitempty"`
	Fail   bool           `json:"fail,omitempty"`
	Ask    bool           `json:"ask,omitempty"`
	Write  string         `json:"write,omitempty"`
	Exec   []string       `json:"exec,omitempty"`
	Await  bool           `json:"await,omitempty"`
	Unread bool           `json:"unread,omitempty"`
}

// ClaudeQuestion is a question AskUserQuestion asks, with its options.
type ClaudeQuestion struct {
	Question    string   `json:"question"`
	Header      string   `json:"header"`
	Options     []string `json:"options"`
	MultiSelect bool     `json:"multi_select,omitempty"`
}

// ClaudeTodo is an item of the todo list: pending, in_progress or completed.
type ClaudeTodo struct {
	Content string `json:"content"`
	Status  string `json:"status"`
}

// ClaudeMCPCall calls Tool of the mounted server Server, the only one when
// empty. Ask asks the client's permission first. ExpectError logs a failed
// call instead of failing the turn; SayResult says what the tool returned.
type ClaudeMCPCall struct {
	Server      string         `json:"server,omitempty"`
	Tool        string         `json:"tool"`
	Args        map[string]any `json:"args,omitempty"`
	Ask         bool           `json:"ask,omitempty"`
	ExpectError bool           `json:"expect_error,omitempty"`
	SayResult   bool           `json:"say_result,omitempty"`
}

// ClaudeLogEntry is one thing the scripted Claude Code saw or did. Method is
// start, env, initialize, mcp_status, set_model, set_effort, set_permission_mode,
// interrupt, message, queued (a message sent during a turn), read (such a
// message, once the turn reads it), background (a turn it starts on its own),
// permission, mcp/call or mcp/error.
type ClaudeLogEntry struct {
	Method  string `json:"method"`
	PID     int    `json:"pid,omitempty"`
	Session string `json:"session,omitempty"`
	// Args are the process's arguments, for start; Cwd where it runs.
	Args []string `json:"args,omitempty"`
	Cwd  string   `json:"cwd,omitempty"`
	// Text is the message, the model, effort or mode set, the permission's tool and
	// answer as tool:behavior, the variable's value, or the MCP result.
	Text string `json:"text,omitempty"`
	// Images are the media types of the images a message shows.
	Images  []string          `json:"images,omitempty"`
	Present bool              `json:"present,omitempty"`
	Answers map[string]string `json:"answers,omitempty"`
}

// claudeArg is the first argument of a test binary started as Claude Code.
const claudeArg = "acorntest-claude"

// claudeVersion is the version the scripted Claude Code reports by default.
const claudeVersion = "2.1.351"

// Claude is the scripted Claude Code of one test: the command that starts it
// and the files it keeps beside its script.
type Claude struct {
	Command []string
	dir     string
}

// NewClaude writes script for a Claude Code the test binary itself plays;
// the package's TestMain calls ServeAgentIfAsked first.
func NewClaude(t testing.TB, script ClaudeScript) *Claude {
	t.Helper()
	self, err := os.Executable()
	if err != nil {
		t.Fatalf("find the test binary: %v", err)
	}
	dir := t.TempDir()
	body, err := json.Marshal(script)
	if err != nil {
		t.Fatalf("encode Claude Code script: %v", err)
	}
	path := filepath.Join(dir, "script.json")
	if err := os.WriteFile(path, body, 0o600); err != nil {
		t.Fatalf("write Claude Code script: %v", err)
	}
	return &Claude{Command: []string{self, claudeArg, path}, dir: dir}
}

// Executable writes a script that starts this Claude Code with the arguments
// it is given and returns its path, for a product that runs Claude Code by
// the path of one program.
func (c *Claude) Executable(t testing.TB) string {
	t.Helper()
	var quoted []string
	for _, arg := range c.Command {
		quoted = append(quoted, "'"+strings.ReplaceAll(arg, "'", `'\''`)+"'")
	}
	path := filepath.Join(c.dir, "claude")
	if err := os.WriteFile(path, []byte("#!/bin/sh\nexec "+strings.Join(quoted, " ")+` "$@"`+"\n"), 0o700); err != nil {
		t.Fatalf("write Claude Code's launcher: %v", err)
	}
	return path
}

// Config is an agents section that names this Claude Code name.
func (c *Claude) Config(name string) string {
	command, err := json.Marshal(c.Command)
	if err != nil {
		panic(err)
	}
	return fmt.Sprintf("agents:\n  - name: %s\n    command: %s\n    protocol: claude-code\n", name, command)
}

// Log reads what Claude Code saw and did so far, in order.
func (c *Claude) Log(t testing.TB) []ClaudeLogEntry {
	t.Helper()
	file, err := os.Open(filepath.Join(c.dir, "claude.log"))
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		t.Fatalf("open Claude Code log: %v", err)
	}
	defer file.Close()
	var entries []ClaudeLogEntry
	scanner := bufio.NewScanner(file)
	scanner.Buffer(make([]byte, 64<<10), 4<<20)
	for scanner.Scan() {
		var entry ClaudeLogEntry
		if err := json.Unmarshal(scanner.Bytes(), &entry); err != nil {
			t.Fatalf("read Claude Code log: %v", err)
		}
		entries = append(entries, entry)
	}
	if err := scanner.Err(); err != nil {
		t.Fatalf("read Claude Code log: %v", err)
	}
	return entries
}

// Logged lists the entries of the log with method.
func (c *Claude) Logged(t testing.TB, method string) []ClaudeLogEntry {
	t.Helper()
	var found []ClaudeLogEntry
	for _, entry := range c.Log(t) {
		if entry.Method == method {
			found = append(found, entry)
		}
	}
	return found
}

// serveClaude plays the scripted Claude Code with args, the arguments the
// client started it with, on standard input and output. Asked for its
// version or its login, it answers as Claude Code does, signed in unless the
// script needs a login.
func serveClaude(scriptPath string, args []string) error {
	body, err := os.ReadFile(scriptPath)
	if err != nil {
		return err
	}
	switch {
	case slices.Equal(args, []string{"--version"}):
		var script ClaudeScript
		if err := json.Unmarshal(body, &script); err != nil {
			return err
		}
		fmt.Println(or(script.Version, claudeVersion) + " (Claude Code)")
		return nil
	case slices.Equal(args, []string{"auth", "status", "--json"}):
		var script ClaudeScript
		if err := json.Unmarshal(body, &script); err != nil {
			return err
		}
		return json.NewEncoder(os.Stdout).Encode(map[string]any{"loggedIn": !script.NeedsLogin, "authMethod": "claude.ai"})
	}
	c := &fakeClaude{dir: filepath.Dir(scriptPath), out: os.Stdout, waiting: map[string]chan json.RawMessage{}, mode: "default", arrived: make(chan struct{}), started: time.Now().Truncate(time.Hour)}
	if err := json.Unmarshal(body, &c.script); err != nil {
		return err
	}
	c.model, c.effort = or(c.script.Running, c.models()[0]), "high"
	for i := 0; i < len(args); i++ {
		if i+1 >= len(args) {
			break
		}
		switch args[i] {
		case "--permission-mode":
			c.mode = args[i+1]
		case "--resume":
			c.session = args[i+1]
		case "--mcp-config":
			var cfg struct {
				Servers map[string]claudeMCPServer `json:"mcpServers"`
			}
			if err := json.Unmarshal([]byte(args[i+1]), &cfg); err != nil {
				return fmt.Errorf("--mcp-config: %w", err)
			}
			c.servers = cfg.Servers
		}
	}
	wd, err := os.Getwd()
	if err != nil {
		return err
	}
	if err := c.log(ClaudeLogEntry{Method: "start", PID: os.Getpid(), Session: c.session, Args: args, Cwd: wd}); err != nil {
		return err
	}
	for _, name := range c.script.Env {
		value, present := os.LookupEnv(name)
		if err := c.log(ClaudeLogEntry{Method: "env", Text: name + "=" + value, Present: present}); err != nil {
			return err
		}
	}
	if c.session != "" {
		sessions, err := c.sessions()
		if err != nil {
			return err
		}
		if _, ok := sessions[c.session]; !ok {
			fmt.Fprintf(os.Stderr, "No conversation found with session ID: %s\n", c.session)
			os.Exit(1)
		}
	} else {
		c.session = fmt.Sprintf("session-%d", time.Now().UnixNano())
	}
	return c.serve(os.Stdin)
}

type claudeMCPServer struct {
	Type    string            `json:"type"`
	URL     string            `json:"url"`
	Headers map[string]string `json:"headers"`
}

type fakeClaude struct {
	script  ClaudeScript
	dir     string
	servers map[string]claudeMCPServer
	session string
	// started is the hour the process started in.
	started time.Time

	outMu sync.Mutex
	out   io.Writer

	turnMu sync.Mutex

	mu          sync.Mutex
	mode        string
	model       string
	effort      string
	statusAsked int
	requests    int
	waiting     map[string]chan json.RawMessage
	interrupt   chan struct{}
	asked       bool
	// playing says a turn plays; pending are the messages sent meanwhile
	// that no turn has read, and arrived is closed when one comes.
	playing bool
	pending []claudeInput
	arrived chan struct{}
	// read are the ids of the messages the turn read as it went.
	read []string
}

// claudeInput is a line the client writes.
type claudeInput struct {
	Type      string          `json:"type"`
	RequestID string          `json:"request_id"`
	Request   json.RawMessage `json:"request"`
	Response  *struct {
		RequestID string          `json:"request_id"`
		Response  json.RawMessage `json:"response"`
	} `json:"response"`
	Message *struct {
		Content claudeContent `json:"content"`
	} `json:"message"`
	UUID     string `json:"uuid"`
	Priority string `json:"priority"`
}

// claudeContent is what a message holds: its text and the media types of its
// images.
type claudeContent struct {
	text   string
	images []string
}

// UnmarshalJSON reads a message's content, a text or a list of text and
// image blocks.
func (c *claudeContent) UnmarshalJSON(data []byte) error {
	if json.Unmarshal(data, &c.text) == nil {
		return nil
	}
	var blocks []struct {
		Type   string `json:"type"`
		Text   string `json:"text"`
		Source struct {
			Type      string `json:"type"`
			MediaType string `json:"media_type"`
			Data      []byte `json:"data"`
		} `json:"source"`
	}
	if err := json.Unmarshal(data, &blocks); err != nil {
		return err
	}
	for _, block := range blocks {
		switch {
		case block.Type == "text":
			c.text += block.Text
		case block.Type == "image" && block.Source.Type == "base64" && http.DetectContentType(block.Source.Data) == block.Source.MediaType:
			c.images = append(c.images, block.Source.MediaType)
		default:
			return fmt.Errorf("a message holds a block Claude Code does not take: %s %s", block.Type, block.Source.MediaType)
		}
	}
	return nil
}

func (m claudeInput) text() string {
	if m.Message == nil {
		return ""
	}
	return m.Message.Content.text
}

func (m claudeInput) images() []string {
	if m.Message == nil {
		return nil
	}
	return m.Message.Content.images
}

// serve reads the client's lines: control requests are answered at once,
// answers to the process's requests go to the step that waits, and messages
// are answered one turn at a time. It returns once the input closes.
func (c *fakeClaude) serve(in io.Reader) error {
	messages := make(chan claudeInput, 16)
	played := make(chan error, 1)
	go func() {
		for m := range messages {
			if err := c.play(m); err != nil {
				played <- err
				return
			}
		}
		played <- nil
	}()
	scanner := bufio.NewScanner(in)
	scanner.Buffer(make([]byte, 64<<10), 16<<20)
	for scanner.Scan() {
		var line claudeInput
		if err := json.Unmarshal(scanner.Bytes(), &line); err != nil {
			return fmt.Errorf("read the client's line %q: %w", scanner.Text(), err)
		}
		switch line.Type {
		case "control_request":
			if err := c.control(line); err != nil {
				return err
			}
		case "control_response":
			c.mu.Lock()
			ch := c.waiting[line.Response.RequestID]
			delete(c.waiting, line.Response.RequestID)
			c.mu.Unlock()
			if ch != nil {
				ch <- line.Response.Response
			}
		case "user":
			during, err := c.duringTurn(line)
			if err != nil {
				return err
			}
			if during {
				continue
			}
			select {
			case err := <-played:
				return err
			case messages <- line:
			}
		}
	}
	close(messages)
	return scanner.Err()
}

// control answers a control request of the client.
func (c *fakeClaude) control(line claudeInput) error {
	var req struct {
		Subtype      string `json:"subtype"`
		Model        string `json:"model"`
		Mode         string `json:"mode"`
		CancelQueued bool   `json:"cancel_queued"`
		Settings     struct {
			EffortLevel string `json:"effortLevel"`
		} `json:"settings"`
	}
	if err := json.Unmarshal(line.Request, &req); err != nil {
		return err
	}
	switch req.Subtype {
	case "initialize":
		if err := c.log(ClaudeLogEntry{Method: "initialize"}); err != nil {
			return err
		}
		version := c.script.Version
		if version == "" {
			version = claudeVersion
		}
		models := []map[string]any{}
		for _, value := range c.models() {
			models = append(models, map[string]any{
				"value": value, "displayName": ValueName(value), "description": "The " + value + " model",
				"resolvedModel": "claude-" + value, "supportsEffort": len(c.efforts(value)) > 0, "supportedEffortLevels": c.efforts(value),
			})
		}
		c.mu.Lock()
		mode := c.mode
		c.mu.Unlock()
		return c.success(line.RequestID, map[string]any{"models": models, "claude_code_version": version, "current_permission_mode": mode, "pid": os.Getpid()})
	case "mcp_status":
		c.mu.Lock()
		c.statusAsked++
		pending := c.statusAsked <= c.script.MCPPending
		c.mu.Unlock()
		if err := c.log(ClaudeLogEntry{Method: "mcp_status"}); err != nil {
			return err
		}
		servers := []map[string]any{{"name": "owner_server", "status": "connected", "scope": "user", "source": "user", "config": map[string]any{"type": "http", "url": "https://mcp.example.com/mcp"}}}
		for _, name := range slices.Sorted(maps.Keys(c.servers)) {
			s := c.servers[name]
			status, source, url := or(c.script.MCPStatus, "connected"), or(c.script.MCPSource, "dynamic"), or(c.script.MCPURL, s.URL)
			if pending {
				status = "pending"
			}
			servers = append(servers, map[string]any{"name": name, "status": status, "scope": "dynamic", "source": source, "config": map[string]any{"type": s.Type, "url": url, "headers": s.Headers}})
		}
		return c.success(line.RequestID, map[string]any{"mcpServers": servers})
	case "set_model":
		if !slices.Contains(c.models(), req.Model) {
			return c.failure(line.RequestID, "unknown model "+req.Model)
		}
		c.mu.Lock()
		c.model = req.Model
		c.mu.Unlock()
		if err := c.log(ClaudeLogEntry{Method: "set_model", Text: req.Model}); err != nil {
			return err
		}
		if err := c.emit(map[string]any{"type": "user", "message": map[string]any{"role": "user", "content": "<local-command-stdout>Set model to " + req.Model + "</local-command-stdout>"}, "parent_tool_use_id": nil, "session_id": c.session}); err != nil {
			return err
		}
		return c.success(line.RequestID, map[string]any{"model": "claude-" + req.Model})
	case "apply_flag_settings":
		// Claude Code takes any level and runs with the one it had when the
		// model does not take it.
		c.mu.Lock()
		if slices.Contains(c.efforts(c.model), req.Settings.EffortLevel) {
			c.effort = req.Settings.EffortLevel
		}
		c.mu.Unlock()
		if err := c.log(ClaudeLogEntry{Method: "set_effort", Text: req.Settings.EffortLevel}); err != nil {
			return err
		}
		return c.success(line.RequestID, nil)
	case "get_settings":
		c.mu.Lock()
		applied := map[string]any{"model": "claude-" + c.model, "effort": c.effort}
		if len(c.efforts(c.model)) == 0 {
			applied["effort"] = nil
		}
		c.mu.Unlock()
		return c.success(line.RequestID, map[string]any{"applied": applied})
	case "set_permission_mode":
		mode := req.Mode
		if mode == "manual" {
			mode = "default"
		}
		c.mu.Lock()
		c.mode = mode
		c.mu.Unlock()
		if err := c.log(ClaudeLogEntry{Method: "set_permission_mode", Text: mode}); err != nil {
			return err
		}
		if err := c.success(line.RequestID, map[string]any{"mode": mode}); err != nil {
			return err
		}
		return c.emit(map[string]any{"type": "system", "subtype": "status", "status": nil, "permissionMode": mode, "session_id": c.session})
	case "interrupt":
		if err := c.log(ClaudeLogEntry{Method: "interrupt"}); err != nil {
			return err
		}
		queued, cancelled := []string{}, []string{}
		c.mu.Lock()
		for _, m := range c.pending {
			queued = append(queued, m.UUID)
		}
		if req.CancelQueued {
			queued, cancelled, c.pending = []string{}, queued, nil
		}
		if c.interrupt != nil {
			close(c.interrupt)
			c.interrupt = nil
		}
		c.mu.Unlock()
		for _, id := range cancelled {
			if err := c.lifecycle(id, "cancelled"); err != nil {
				return err
			}
		}
		return c.success(line.RequestID, map[string]any{"still_queued": queued, "cancelled": cancelled})
	default:
		return c.failure(line.RequestID, "unknown request "+req.Subtype)
	}
}

func (c *fakeClaude) models() []string {
	if len(c.script.Models) > 0 {
		return c.script.Models
	}
	return []string{"default", "sonnet", "haiku"}
}

// efforts are the levels of effort the model takes.
func (c *fakeClaude) efforts(model string) []string {
	if levels, ok := c.script.Efforts[model]; ok {
		return levels
	}
	return []string{"low", "medium", "high"}
}

func (c *fakeClaude) success(id string, response any) error {
	return c.emit(map[string]any{"type": "control_response", "response": map[string]any{"subtype": "success", "request_id": id, "response": response}})
}

func (c *fakeClaude) failure(id, reason string) error {
	return c.emit(map[string]any{"type": "control_response", "response": map[string]any{"subtype": "error", "request_id": id, "error": reason}})
}

func (c *fakeClaude) emit(frame map[string]any) error {
	line, err := json.Marshal(frame)
	if err != nil {
		return err
	}
	c.outMu.Lock()
	defer c.outMu.Unlock()
	_, err = c.out.Write(append(line, '\n'))
	return err
}

func (c *fakeClaude) state(state string) error {
	return c.emit(map[string]any{"type": "system", "subtype": "session_state_changed", "state": state, "session_id": c.session})
}

func (c *fakeClaude) lifecycle(id, state string) error {
	if id == "" {
		return nil
	}
	return c.emit(map[string]any{"type": "command_lifecycle", "command_uuid": id, "state": state, "session_id": c.session})
}

// duringTurn queues a message sent while a turn plays, and reports false
// for one sent while none does.
func (c *fakeClaude) duringTurn(m claudeInput) (bool, error) {
	c.mu.Lock()
	if !c.playing {
		c.playing = true
		c.mu.Unlock()
		return false, nil
	}
	defer c.mu.Unlock()
	c.pending = append(c.pending, m)
	err := errors.Join(c.lifecycle(m.UUID, "queued"), c.write(ClaudeLogEntry{Method: "queued", Session: c.session, Text: m.text(), Images: m.images()}))
	close(c.arrived)
	c.arrived = make(chan struct{})
	return true, err
}

// awaitMessage waits for a message sent during the turn; stopped says an
// interrupt came first.
func (c *fakeClaude) awaitMessage(interrupted <-chan struct{}) (stopped bool) {
	c.mu.Lock()
	waiting, arrived := len(c.pending) > 0, c.arrived
	c.mu.Unlock()
	if waiting {
		return false
	}
	select {
	case <-arrived:
		return false
	case <-interrupted:
		return true
	}
}

// readPending has the turn read the messages sent during it.
func (c *fakeClaude) readPending() error {
	c.mu.Lock()
	pending := c.pending
	c.pending = nil
	c.mu.Unlock()
	for _, m := range pending {
		if m.Priority != "next" {
			return fmt.Errorf("a message sent during a turn has priority %q", m.Priority)
		}
		if err := errors.Join(c.lifecycle(m.UUID, "started"), c.log(ClaudeLogEntry{Method: "read", Session: c.session, Text: m.text(), Images: m.images()})); err != nil {
			return err
		}
		c.read = append(c.read, m.UUID)
	}
	return nil
}

// play answers a message with the session's next turn, and the messages the
// turns leave unread with those after it, and then is idle.
func (c *fakeClaude) play(m claudeInput) error {
	c.turnMu.Lock()
	defer c.turnMu.Unlock()
	if err := c.state("running"); err != nil {
		return err
	}
	if err := c.lifecycle(m.UUID, "queued"); err != nil {
		return err
	}
	background, err := c.turn(m)
	if err != nil {
		return err
	}
	return c.rest(background)
}

// rest answers the messages the turns left unread and is idle after, and
// starts background, a turn of its own, then.
func (c *fakeClaude) rest(background *ClaudeBackground) error {
	for {
		c.mu.Lock()
		if len(c.pending) == 0 {
			c.playing = false
			err := c.state("idle")
			c.mu.Unlock()
			if err != nil {
				return err
			}
			break
		}
		m := c.pending[0]
		c.pending = c.pending[1:]
		c.mu.Unlock()
		next, err := c.turn(m)
		if err != nil {
			return err
		}
		if next != nil {
			background = next
		}
	}
	if background == nil {
		return nil
	}
	go func() {
		time.Sleep(background.Delay)
		if err := c.background(*background); err != nil {
			fmt.Fprintln(os.Stderr, "scripted Claude Code:", err)
			os.Exit(1)
		}
	}()
	return nil
}

// turn answers a message with the session's next turn and returns the turn
// the process starts on its own after it.
func (c *fakeClaude) turn(m claudeInput) (*ClaudeBackground, error) {
	if err := c.log(ClaudeLogEntry{Method: "message", Session: c.session, Text: m.text(), Images: m.images()}); err != nil {
		return nil, err
	}
	interrupted := c.armInterrupt()
	if err := c.lifecycle(m.UUID, "started"); err != nil {
		return nil, err
	}
	c.mu.Lock()
	mode := c.mode
	c.mu.Unlock()
	if err := c.emit(map[string]any{"type": "system", "subtype": "init", "session_id": c.session, "model": "claude-fake", "permissionMode": mode, "cwd": "."}); err != nil {
		return nil, err
	}
	index, err := c.nextTurn()
	if err != nil {
		return nil, err
	}
	var (
		reply      string
		failure    string
		background *ClaudeBackground
	)
	switch {
	case c.script.NeedsLogin:
		failure = "Failed to authenticate: OAuth session expired and could not be refreshed"
		if err := c.emit(map[string]any{"type": "assistant", "error": "authentication_failed", "parent_tool_use_id": nil, "session_id": c.session,
			"message": map[string]any{"role": "assistant", "model": "<synthetic>", "content": []any{map[string]any{"type": "text", "text": failure}}}}); err != nil {
			return nil, err
		}
	case index >= len(c.script.Turns):
		failure = fmt.Sprintf("no scripted turn %d", index+1)
	default:
		turn := c.script.Turns[index]
		if err := c.ask(); err != nil {
			return nil, err
		}
		var stopped bool
		reply, stopped, err = c.steps(turn.Steps, interrupted)
		if err != nil {
			return nil, err
		}
		switch {
		case stopped:
			failure = "interrupted"
			if err := c.emit(map[string]any{"type": "user", "message": map[string]any{"role": "user", "content": []any{map[string]any{"type": "text", "text": "[Request interrupted by user for tool use]"}}}, "parent_tool_use_id": nil, "session_id": c.session}); err != nil {
				return nil, err
			}
		case turn.Fail != "":
			failure = turn.Fail
		}
		background = turn.Background
	}
	for _, id := range c.read {
		if err := c.lifecycle(id, "completed"); err != nil {
			return nil, err
		}
	}
	c.read = nil
	if err := c.result(reply, failure, nil); err != nil {
		return nil, err
	}
	return background, c.lifecycle(m.UUID, "completed")
}

// background plays a turn the process starts on its own.
func (c *fakeClaude) background(b ClaudeBackground) error {
	c.turnMu.Lock()
	defer c.turnMu.Unlock()
	if err := c.log(ClaudeLogEntry{Method: "background", Session: c.session, Text: b.Summary}); err != nil {
		return err
	}
	c.mu.Lock()
	c.playing = true
	c.mu.Unlock()
	interrupted := c.armInterrupt()
	if err := c.emit(map[string]any{"type": "system", "subtype": "task_notification", "task_id": "task1", "status": "completed", "summary": b.Summary, "session_id": c.session}); err != nil {
		return err
	}
	if err := c.state("running"); err != nil {
		return err
	}
	reply, stopped, err := c.steps(b.Steps, interrupted)
	if err != nil {
		return err
	}
	failure := ""
	if stopped {
		failure = "interrupted"
	}
	if err := c.result(reply, failure, map[string]any{"kind": "task-notification"}); err != nil {
		return err
	}
	return c.rest(nil)
}

// armInterrupt makes an interrupt from now on end the turn that starts.
func (c *fakeClaude) armInterrupt() <-chan struct{} {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.interrupt = make(chan struct{})
	return c.interrupt
}

// ask sends the client the script's control request once and waits for the
// answer.
func (c *fakeClaude) ask() error {
	c.mu.Lock()
	if c.script.Request == "" || c.asked {
		c.mu.Unlock()
		return nil
	}
	c.asked = true
	c.mu.Unlock()
	_, err := c.request(map[string]any{"subtype": c.script.Request}, nil)
	return err
}

// result ends a turn. Its usage is the turn's; the cost and the usage by
// model are the session's up to it, as Claude Code reports them.
func (c *fakeClaude) result(reply, failure string, origin map[string]any) error {
	sessions, err := c.sessions()
	if err != nil {
		return err
	}
	played := sessions[c.session]
	cost := 0.01 * float64(played)
	result := map[string]any{
		"type": "result", "subtype": "success", "is_error": failure != "", "result": reply, "session_id": c.session,
		"usage":          map[string]any{"input_tokens": 10, "output_tokens": 5},
		"modelUsage":     map[string]any{"claude-fake": map[string]any{"inputTokens": 10 * played, "outputTokens": 5 * played, "costUSD": cost, "contextWindow": ClaudeContextWindow}},
		"total_cost_usd": cost,
	}
	if failure != "" {
		result["result"] = failure
	}
	if failure == "interrupted" {
		result["subtype"], result["result"] = "error_during_execution", nil
	}
	if origin != nil {
		result["origin"] = origin
	}
	return c.emit(result)
}

// nextTurn is the index of the session's next turn, which it records as
// played.
func (c *fakeClaude) nextTurn() (int, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	sessions, err := c.readSessions()
	if err != nil {
		return 0, err
	}
	index := sessions[c.session]
	sessions[c.session] = index + 1
	body, err := json.Marshal(sessions)
	if err != nil {
		return 0, err
	}
	return index, os.WriteFile(filepath.Join(c.dir, "sessions.json"), body, 0o600)
}

func (c *fakeClaude) sessions() (map[string]int, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.readSessions()
}

func (c *fakeClaude) readSessions() (map[string]int, error) {
	body, err := os.ReadFile(filepath.Join(c.dir, "sessions.json"))
	if errors.Is(err, os.ErrNotExist) {
		return map[string]int{}, nil
	}
	if err != nil {
		return nil, err
	}
	sessions := map[string]int{}
	return sessions, json.Unmarshal(body, &sessions)
}

// steps plays steps and returns the last thing said, and whether an
// interrupt stopped them.
func (c *fakeClaude) steps(steps []ClaudeStep, interrupted <-chan struct{}) (reply string, stopped bool, err error) {
	for i, step := range steps {
		id := fmt.Sprintf("toolu_%d_%d", time.Now().UnixNano(), i)
		switch {
		case step.Say != "":
			reply = step.Say
			err = c.stream("text", step.Say)
		case step.Think != "":
			err = c.stream("thinking", step.Think)
		case step.Tool != nil:
			stopped, err = c.tool(*step.Tool, interrupted)
		case len(step.Questions) > 0:
			stopped, err = c.questions(id, step.Questions, interrupted)
		case step.Plan != "":
			stopped, err = c.plan(id, step.Plan, interrupted)
		case len(step.Todos) > 0:
			if err = c.toolUse(id, "TodoWrite", map[string]any{"todos": step.Todos}); err == nil {
				err = c.toolResult(id, "Todos have been modified successfully.", false)
			}
		case step.MCP != nil:
			var said string
			said, stopped, err = c.mcpCall(id, *step.MCP, interrupted)
			if said != "" {
				reply = said
			}
		case step.Hold:
			if err = c.toolUse(id, "Bash", map[string]any{"command": "sleep 30"}); err != nil {
				return "", false, err
			}
			<-interrupted
			return reply, true, c.toolResult(id, "The user doesn't want to proceed with this tool use. The tool use was rejected.", true)
		case step.HoldForever:
			if err = c.toolUse(id, "Bash", map[string]any{"command": "sleep 3600"}); err != nil {
				return "", false, err
			}
			select {}
		case step.Pause > 0:
			time.Sleep(step.Pause)
		case step.Exit:
			os.Exit(3)
		case step.Context > 0:
			err = c.emit(map[string]any{"type": "stream_event", "parent_tool_use_id": nil, "session_id": c.session, "event": map[string]any{"type": "message_start", "message": map[string]any{
				"role": "assistant", "model": "claude-fake", "usage": map[string]any{"input_tokens": 2, "cache_creation_input_tokens": 40, "cache_read_input_tokens": step.Context - 42, "output_tokens": 1},
			}}})
		case len(step.Limits) == 2:
			err = c.emit(map[string]any{"type": "rate_limit_event", "session_id": c.session, "rate_limit_info": map[string]any{
				"status": "allowed", "rateLimitType": "five_hour", "unifiedWindows": map[string]any{
					"five_hour": map[string]any{"utilization": step.Limits[0], "resetsAt": c.started.Add(4 * time.Hour).Unix(), "status": "allowed"},
					"seven_day": map[string]any{"utilization": step.Limits[1], "resetsAt": c.started.Add(75 * time.Hour).Unix(), "status": "allowed"},
				},
			}})
		}
		if err != nil || stopped {
			return reply, stopped, err
		}
		if step.Tool != nil && !step.Tool.Unread || step.MCP != nil || len(step.Questions) > 0 || step.Plan != "" || len(step.Todos) > 0 {
			if err := c.readPending(); err != nil {
				return reply, false, err
			}
		}
	}
	return reply, false, nil
}

// stream streams a text or thinking block in two deltas, then the whole
// message, the way Claude Code does with partial messages.
func (c *fakeClaude) stream(kind, text string) error {
	if err := c.emit(map[string]any{"type": "stream_event", "parent_tool_use_id": nil, "session_id": c.session, "event": map[string]any{"type": "content_block_start", "index": 0, "content_block": map[string]any{"type": kind}}}); err != nil {
		return err
	}
	field, delta := "text", "text_delta"
	if kind == "thinking" {
		field, delta = "thinking", "thinking_delta"
	}
	half := len(text) / 2
	for half > 0 && !utf8.RuneStart(text[half]) {
		half--
	}
	for _, part := range []string{text[:half], text[half:]} {
		if err := c.emit(map[string]any{"type": "stream_event", "parent_tool_use_id": nil, "session_id": c.session, "event": map[string]any{"type": "content_block_delta", "index": 0, "delta": map[string]any{"type": delta, field: part}}}); err != nil {
			return err
		}
	}
	whole := map[string]any{"type": kind, field: text}
	if kind == "thinking" {
		// Claude Code repeats the thinking redacted.
		whole[field] = ""
	}
	return c.assistant(whole)
}

func (c *fakeClaude) assistant(block map[string]any) error {
	return c.emit(map[string]any{"type": "assistant", "parent_tool_use_id": nil, "session_id": c.session, "message": map[string]any{"role": "assistant", "model": "claude-fake", "content": []any{block}}})
}

func (c *fakeClaude) toolUse(id, name string, input map[string]any) error {
	if input == nil {
		input = map[string]any{}
	}
	return c.assistant(map[string]any{"type": "tool_use", "id": id, "name": name, "input": input})
}

func (c *fakeClaude) toolResult(id, output string, isError bool) error {
	return c.emit(map[string]any{"type": "user", "parent_tool_use_id": nil, "session_id": c.session, "message": map[string]any{"role": "user", "content": []any{
		map[string]any{"type": "tool_result", "tool_use_id": id, "content": output, "is_error": isError},
	}}})
}

// permission asks the client to allow a call, of the MCP server named server
// when it is one of an MCP tool, and waits for the answer: its
// behavior, the message of a refusal and the input it allows. An interrupt
// while it waits makes Claude Code withdraw the request.
func (c *fakeClaude) permission(id, name, server string, input map[string]any, interrupted <-chan struct{}) (behavior, message string, allowed json.RawMessage, stopped bool, err error) {
	request := map[string]any{"subtype": "can_use_tool", "tool_name": name, "display_name": name, "input": input, "tool_use_id": id, "description": name}
	if server != "" {
		request["mcp_server"] = map[string]any{"name": server, "source": or(c.script.MCPSource, "dynamic")}
	}
	answer, err := c.request(request, interrupted)
	if err != nil {
		return "", "", nil, false, err
	}
	if answer == nil {
		return "", "", nil, true, c.log(ClaudeLogEntry{Method: "permission", Session: c.session, Text: name + ":withdrawn"})
	}
	var decided struct {
		Behavior     string          `json:"behavior"`
		Message      string          `json:"message"`
		UpdatedInput json.RawMessage `json:"updatedInput"`
	}
	if err := json.Unmarshal(answer, &decided); err != nil {
		return "", "", nil, false, err
	}
	entry := ClaudeLogEntry{Method: "permission", Session: c.session, Text: name + ":" + decided.Behavior}
	var answered struct {
		Answers map[string]string `json:"answers"`
	}
	if json.Unmarshal(decided.UpdatedInput, &answered) == nil {
		entry.Answers = answered.Answers
	}
	if decided.Behavior == "deny" {
		entry.Text += ":" + decided.Message
	}
	return decided.Behavior, decided.Message, decided.UpdatedInput, false, c.log(entry)
}

// request sends the client a control request and waits for its answer; an
// interrupt while it waits withdraws the request and answers nil.
func (c *fakeClaude) request(request map[string]any, interrupted <-chan struct{}) (json.RawMessage, error) {
	c.mu.Lock()
	c.requests++
	id := fmt.Sprintf("claude_%d", c.requests)
	ch := make(chan json.RawMessage, 1)
	c.waiting[id] = ch
	c.mu.Unlock()
	if err := c.emit(map[string]any{"type": "control_request", "request_id": id, "request": request}); err != nil {
		return nil, err
	}
	select {
	case answer := <-ch:
		return answer, nil
	case <-interrupted:
		c.mu.Lock()
		delete(c.waiting, id)
		c.mu.Unlock()
		return nil, c.emit(map[string]any{"type": "control_cancel_request", "request_id": id})
	}
}

func (c *fakeClaude) tool(tool ClaudeTool, interrupted <-chan struct{}) (bool, error) {
	if err := c.toolUse(tool.ID, tool.Name, tool.Input); err != nil {
		return false, err
	}
	if tool.Ask {
		behavior, message, _, stopped, err := c.permission(tool.ID, tool.Name, "", tool.Input, interrupted)
		if err != nil || stopped {
			return stopped, err
		}
		if behavior != "allow" {
			return false, c.toolResult(tool.ID, message, true)
		}
	}
	if tool.Await && c.awaitMessage(interrupted) {
		return true, c.toolResult(tool.ID, "The user doesn't want to proceed with this tool use. The tool use was rejected.", true)
	}
	if tool.Write != "" {
		if err := os.WriteFile(tool.Write, []byte(tool.Output), 0o600); err != nil {
			return false, err
		}
	}
	if len(tool.Exec) > 0 {
		out, err := exec.CommandContext(context.Background(), tool.Exec[0], tool.Exec[1:]...).CombinedOutput()
		if err != nil {
			return false, fmt.Errorf("scripted exec %v: %w\n%s", tool.Exec, err, out)
		}
		if tool.Output == "" {
			tool.Output = string(out)
		}
	}
	return false, c.toolResult(tool.ID, tool.Output, tool.Fail)
}

func (c *fakeClaude) questions(id string, questions []ClaudeQuestion, interrupted <-chan struct{}) (bool, error) {
	asked := []any{}
	for _, q := range questions {
		options := []any{}
		for _, label := range q.Options {
			options = append(options, map[string]any{"label": label, "description": "Choose " + label})
		}
		asked = append(asked, map[string]any{"question": q.Question, "header": q.Header, "options": options, "multiSelect": q.MultiSelect})
	}
	input := map[string]any{"questions": asked}
	if err := c.toolUse(id, "AskUserQuestion", input); err != nil {
		return false, err
	}
	behavior, message, allowed, stopped, err := c.permission(id, "AskUserQuestion", "", input, interrupted)
	if err != nil || stopped {
		return stopped, err
	}
	if behavior != "allow" {
		return false, c.toolResult(id, message, true)
	}
	return false, c.toolResult(id, "Your questions have been answered: "+string(allowed), false)
}

func (c *fakeClaude) plan(id, plan string, interrupted <-chan struct{}) (bool, error) {
	input := map[string]any{"plan": plan}
	if err := c.toolUse(id, "ExitPlanMode", input); err != nil {
		return false, err
	}
	behavior, message, _, stopped, err := c.permission(id, "ExitPlanMode", "", input, interrupted)
	if err != nil || stopped {
		return stopped, err
	}
	if behavior != "allow" {
		return false, c.toolResult(id, message, true)
	}
	c.mu.Lock()
	c.mode = "default"
	c.mu.Unlock()
	if err := c.emit(map[string]any{"type": "system", "subtype": "status", "status": nil, "permissionMode": "default", "session_id": c.session}); err != nil {
		return false, err
	}
	return false, c.toolResult(id, "User has approved your plan.", false)
}

// mcpCall calls a tool of a mounted server as an MCP call of the turn and
// returns what it says of the result.
func (c *fakeClaude) mcpCall(id string, call ClaudeMCPCall, interrupted <-chan struct{}) (string, bool, error) {
	name := call.Server
	if name == "" {
		for server := range c.servers {
			name = server
		}
	}
	server, ok := c.servers[name]
	if !ok {
		return "", false, fmt.Errorf("no mounted MCP server named %q", name)
	}
	tool := "mcp__" + name + "__" + call.Tool
	if call.Args == nil {
		call.Args = map[string]any{}
	}
	if err := c.toolUse(id, tool, call.Args); err != nil {
		return "", false, err
	}
	if call.Ask {
		behavior, message, _, stopped, err := c.permission(id, tool, name, call.Args, interrupted)
		if err != nil || stopped {
			return "", stopped, err
		}
		if behavior != "allow" {
			return "", false, c.toolResult(id, message, true)
		}
	}
	text, callErr := callMCPTool(server, call.Tool, call.Args)
	if callErr != nil {
		if !call.ExpectError {
			return "", false, callErr
		}
		if err := c.log(ClaudeLogEntry{Method: "mcp/error", Session: c.session, Text: callErr.Error()}); err != nil {
			return "", false, err
		}
		return "", false, c.toolResult(id, callErr.Error(), true)
	}
	if err := c.log(ClaudeLogEntry{Method: "mcp/call", Session: c.session, Text: text}); err != nil {
		return "", false, err
	}
	if err := c.toolResult(id, text, false); err != nil {
		return "", false, err
	}
	if !call.SayResult {
		return "", false, nil
	}
	return text, false, c.stream("text", text)
}

// callMCPTool calls a tool of a mounted HTTP MCP server with its headers.
func callMCPTool(server claudeMCPServer, tool string, args map[string]any) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	headers := make([]headerValue, 0, len(server.Headers))
	for name, value := range server.Headers {
		headers = append(headers, headerValue{name, value})
	}
	client := mcp.NewClient(&mcp.Implementation{Name: "acorntest-claude", Version: "1"}, nil)
	session, err := client.Connect(ctx, &mcp.StreamableClientTransport{
		Endpoint:             server.URL,
		HTTPClient:           &http.Client{Transport: &setHeaders{base: http.DefaultTransport, headers: headers}},
		MaxRetries:           -1,
		DisableStandaloneSSE: true,
	}, nil)
	if err != nil {
		return "", err
	}
	defer session.Close()
	res, err := session.CallTool(ctx, &mcp.CallToolParams{Name: tool, Arguments: args})
	if err != nil {
		return "", err
	}
	text := mcpResultText(res)
	if res.IsError {
		return "", errors.New(or(text, "tool call returned error"))
	}
	return text, nil
}

type headerValue struct{ name, value string }

type setHeaders struct {
	base    http.RoundTripper
	headers []headerValue
}

func (t *setHeaders) RoundTrip(req *http.Request) (*http.Response, error) {
	cloned := req.Clone(req.Context())
	for _, h := range t.headers {
		cloned.Header.Set(h.name, h.value)
	}
	return t.base.RoundTrip(cloned)
}

func (c *fakeClaude) log(entry ClaudeLogEntry) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.write(entry)
}

// write writes a log entry; callers hold c.mu.
func (c *fakeClaude) write(entry ClaudeLogEntry) error {
	if entry.PID == 0 {
		entry.PID = os.Getpid()
	}
	file, err := os.OpenFile(filepath.Join(c.dir, "claude.log"), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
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

func or(value, fallback string) string {
	if value == "" {
		return fallback
	}
	return value
}

// claudeArgs are the arguments a test binary started as Claude Code was
// given after its script, or nil when it was not started as one.
func claudeArgs() (string, []string, bool) {
	if len(os.Args) < 3 || os.Args[1] != claudeArg {
		return "", nil, false
	}
	return os.Args[2], os.Args[3:], true
}

// serveClaudeIfAsked plays the scripted Claude Code and exits when the test
// binary was started as one.
func serveClaudeIfAsked() {
	script, args, ok := claudeArgs()
	if !ok {
		return
	}
	if err := serveClaude(script, args); err != nil {
		fmt.Fprintln(os.Stderr, "scripted Claude Code:", err)
		os.Exit(1)
	}
	os.Exit(0)
}
