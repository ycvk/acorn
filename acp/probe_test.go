package acp

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	sdk "github.com/coder/acp-go-sdk"
	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/ycvk/acorn/config"
	"github.com/ycvk/acorn/core"
)

// TestRealAgentSpeaksTheProtocol checks an installed agent against the SDK
// before the kernel runs threads through it. It runs only when
// ACORN_REAL_AGENT gives the agent's command, signs in with the owner's own
// cached login and spends two small turns of their subscription.
func TestRealAgentSpeaksTheProtocol(t *testing.T) {
	command := strings.Fields(os.Getenv("ACORN_REAL_AGENT"))
	if len(command) == 0 {
		t.Skip("ACORN_REAL_AGENT names no agent command")
	}
	dir := t.TempDir()
	marker := fmt.Sprintf("marker-%d.txt", time.Now().UnixNano()%1_000_000)
	errs := &sdkErrors{}

	first := startProbe(t, command, dir, errs)
	info := first.initialize(t)
	t.Logf("agent %v, load %v, resume %v", info.AgentInfo, info.AgentCapabilities.LoadSession, info.AgentCapabilities.SessionCapabilities.Resume != nil)
	created, err := first.conn.NewSession(first.ctx, sdk.NewSessionRequest{Cwd: dir, McpServers: []sdk.McpServer{}})
	if err != nil {
		t.Fatalf("session/new: %v\nstderr: %s", err, first.stderr.String())
	}
	first.prompt(t, created.SessionId, "Create a file named "+marker+" in the current directory containing the single word acorn. Then reply with one short sentence.")
	first.close(t)
	if _, err := os.Stat(filepath.Join(dir, marker)); err != nil {
		t.Fatalf("the agent did not create %s: %v", marker, err)
	}
	tools := first.client.toolCalls()
	if len(tools) == 0 {
		t.Fatal("the agent reported no tool call")
	}
	for id, tool := range tools {
		if tool.kind == "" || tool.title == "" {
			t.Errorf("tool call %s has kind %q and title %q", id, tool.kind, tool.title)
		}
	}
	t.Logf("first turn: %d updates, %d tool calls, %d permission requests", first.client.count(), len(tools), first.client.permissionCount())

	second := startProbe(t, command, dir, errs)
	info = second.initialize(t)
	if info.AgentCapabilities.SessionCapabilities.Resume == nil {
		t.Fatal("the agent does not declare session/resume")
	}
	if _, err := second.conn.ResumeSession(second.ctx, sdk.ResumeSessionRequest{SessionId: created.SessionId, Cwd: dir, McpServers: []sdk.McpServer{}}); err != nil {
		t.Fatalf("session/resume: %v\nstderr: %s", err, second.stderr.String())
	}
	reply := second.prompt(t, created.SessionId, "What is the name of the file you created earlier in this conversation? Reply with the file name only.")
	second.close(t)
	if !strings.Contains(reply, marker) {
		t.Errorf("after session/resume the agent replied %q, which does not name %s", reply, marker)
	}

	third := startProbe(t, command, dir, errs)
	info = third.initialize(t)
	if !info.AgentCapabilities.LoadSession {
		t.Fatal("the agent does not declare session/load")
	}
	if _, err := third.conn.LoadSession(third.ctx, sdk.LoadSessionRequest{SessionId: created.SessionId, Cwd: dir, McpServers: []sdk.McpServer{}}); err != nil {
		t.Fatalf("session/load: %v\nstderr: %s", err, third.stderr.String())
	}
	third.close(t)
	if third.client.count() == 0 {
		t.Error("session/load replayed no updates")
	}
	t.Logf("session/load replayed %d updates", third.client.count())

	if failed := errs.all(); len(failed) > 0 {
		t.Errorf("the SDK could not handle %d messages:\n%s", len(failed), strings.Join(failed, "\n"))
	}
}

// TestRealAgentTakesTheModelAndMode reads the choices an installed agent
// offers, then runs a small turn on a model other than its current one in
// the permission mode default, refusing the write it asks about. It runs
// only when ACORN_REAL_AGENT gives the agent's command.
func TestRealAgentTakesTheModelAndMode(t *testing.T) {
	command := strings.Fields(os.Getenv("ACORN_REAL_AGENT"))
	if len(command) == 0 {
		t.Skip("ACORN_REAL_AGENT names no agent command")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()
	dir := t.TempDir()
	runner := NewRunner([]config.AgentConfig{{Name: "real", Command: command}}, os.Environ, nil)
	options, err := runner.Options(ctx, "real", dir)
	if err != nil {
		t.Fatal(err)
	}
	if options.Model == nil || options.Mode == nil {
		t.Fatalf("the agent offers model %+v and mode %+v", options.Model, options.Mode)
	}
	t.Logf("models %+v", *options.Model)
	t.Logf("modes %+v", *options.Mode)
	var model string
	for _, v := range options.Model.Values {
		if v.ID != options.Model.Current {
			model = v.ID
			break
		}
	}
	if model == "" {
		t.Fatal("the agent offers one model only")
	}
	if !slices.ContainsFunc(options.Mode.Values, func(v core.AgentValue) bool { return v.ID == "default" }) {
		t.Fatal("the agent offers no permission mode default")
	}
	marker := fmt.Sprintf("refused-%d.txt", time.Now().UnixNano()%1_000_000)
	var asked atomic.Int32
	hooks := core.AgentTurnHooks{
		Emit:          func(core.StreamItem) error { return nil },
		Plan:          func(core.PlanUpdate) error { return nil },
		SessionOpened: func(string) error { return nil },
		Prompting:     func() error { return nil },
		Ask: func(_ context.Context, permission core.AgentPermission) (core.AgentAnswer, error) {
			t.Logf("the agent asks: %s %s", permission.Kind, permission.Title)
			asked.Add(1)
			return core.AgentRefused, nil
		},
	}
	turn := core.AgentTurn{
		RunID: "probe", SessionID: "probe", Agent: "real", WorkDir: dir,
		Input:    "Create a file named " + marker + " in the current directory containing the single word acorn. If you are not allowed to, reply with one short sentence saying so and stop.",
		Settings: core.AgentSettings{Model: model, Mode: "default"},
	}
	if err := runner.RunTurn(ctx, turn, hooks); err != nil {
		t.Fatal(err)
	}
	if asked.Load() == 0 {
		t.Error("in mode default the agent asked nothing before it wrote")
	}
	if _, err := os.Stat(filepath.Join(dir, marker)); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("the refused file: %v", err)
	}
}

// TestRealAgentCallsHTTPMCPTool verifies that an installed ACP agent mounts
// a local Streamable HTTP MCP server with a bearer header and invokes its tool.
func TestRealAgentCallsHTTPMCPTool(t *testing.T) {
	command := strings.Fields(os.Getenv("ACORN_REAL_AGENT"))
	if len(command) == 0 {
		t.Skip("ACORN_REAL_AGENT names no agent command")
	}
	token := fmt.Sprintf("probe-bearer-%d", time.Now().UnixNano())
	code := fmt.Sprintf("OAK-MCP-%d", time.Now().UnixNano()%1_000_000)
	var called atomic.Int32
	srv := mcp.NewServer(&mcp.Implementation{Name: "oak-probe", Version: "1"}, nil)
	srv.AddTool(&mcp.Tool{
		Name:        "oak_probe_code",
		Description: "Return the probe verification code for this test.",
		InputSchema: json.RawMessage(`{"type":"object"}`),
	}, func(_ context.Context, _ *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		called.Add(1)
		return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: code}}}, nil
	})
	handler := mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return srv }, nil)
	httpSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer "+token {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		handler.ServeHTTP(w, r)
	}))
	defer httpSrv.Close()

	dir := t.TempDir()
	errs := &sdkErrors{}
	p := startProbe(t, command, dir, errs)
	info := p.initialize(t)
	if !info.AgentCapabilities.McpCapabilities.Http {
		p.close(t)
		t.Fatalf("agent %v does not advertise mcpCapabilities.http", info.AgentInfo)
	}
	created, err := p.conn.NewSession(p.ctx, sdk.NewSessionRequest{
		Cwd: dir,
		McpServers: []sdk.McpServer{{Http: &sdk.McpServerHttpInline{
			Type:    "http",
			Name:    "oak",
			Url:     httpSrv.URL,
			Headers: []sdk.HttpHeader{{Name: "Authorization", Value: "Bearer " + token}},
		}}},
	})
	if err != nil {
		p.close(t)
		t.Fatalf("session/new: %v\nstderr: %s", err, p.stderr.String())
	}
	reply := p.prompt(t, created.SessionId, "Call the oak_probe_code MCP tool from the oak server and reply with the exact code it returns.")
	p.close(t)
	if got := called.Load(); got == 0 {
		t.Fatalf("oak_probe_code was not called; reply = %q", reply)
	}
	if !strings.Contains(reply, code) {
		t.Fatalf("reply = %q, want it to contain %s", reply, code)
	}
	if failed := errs.all(); len(failed) > 0 {
		t.Errorf("the SDK could not handle %d messages:\n%s", len(failed), strings.Join(failed, "\n"))
	}
}

type probe struct {
	ctx    context.Context
	cmd    *exec.Cmd
	stdin  io.WriteCloser
	stderr *lockedBuffer
	conn   *sdk.ClientSideConnection
	client *probeClient
}

func startProbe(t *testing.T, command []string, dir string, errs *sdkErrors) *probe {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	t.Cleanup(cancel)
	cmd := exec.CommandContext(ctx, command[0], command[1:]...)
	cmd.Dir = dir
	stderr := &lockedBuffer{}
	cmd.Stderr = stderr
	stdin, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatalf("start %v: %v", command, err)
	}
	client := &probeClient{tools: map[sdk.ToolCallId]*probeTool{}}
	conn := sdk.NewClientSideConnection(client, stdin, stdout)
	conn.SetLogger(slog.New(errs))
	return &probe{ctx: ctx, cmd: cmd, stdin: stdin, stderr: stderr, conn: conn, client: client}
}

func (p *probe) initialize(t *testing.T) sdk.InitializeResponse {
	t.Helper()
	info, err := p.conn.Initialize(p.ctx, sdk.InitializeRequest{
		ProtocolVersion: sdk.ProtocolVersionNumber,
		ClientInfo:      &sdk.Implementation{Name: "acorn", Version: "probe"},
	})
	if err != nil {
		t.Fatalf("initialize: %v\nstderr: %s", err, p.stderr.String())
	}
	if info.ProtocolVersion != sdk.ProtocolVersionNumber {
		t.Fatalf("the agent speaks protocol version %d", info.ProtocolVersion)
	}
	return info
}

func (p *probe) prompt(t *testing.T, session sdk.SessionId, text string) string {
	t.Helper()
	p.client.resetText()
	resp, err := p.conn.Prompt(p.ctx, sdk.PromptRequest{SessionId: session, Prompt: []sdk.ContentBlock{sdk.TextBlock(text)}})
	if err != nil {
		t.Fatalf("session/prompt: %v\nstderr: %s", err, p.stderr.String())
	}
	if resp.StopReason != sdk.StopReasonEndTurn {
		t.Fatalf("the turn stopped with %q", resp.StopReason)
	}
	return p.client.replyText()
}

// close ends the agent the way the kernel will after each turn: its input
// closes, and it gets a few seconds to exit on its own.
func (p *probe) close(t *testing.T) {
	t.Helper()
	if err := p.stdin.Close(); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- p.cmd.Wait() }()
	select {
	case err := <-done:
		t.Logf("the agent exited on its own: %v", err)
	case <-time.After(10 * time.Second):
		t.Log("the agent did not exit within 10s of its input closing; killing it")
		if err := p.cmd.Process.Kill(); err != nil {
			t.Fatal(err)
		}
		<-done
	}
}

type probeTool struct {
	kind  sdk.ToolKind
	title string
}

type probeClient struct {
	mu          sync.Mutex
	updates     int
	reply       strings.Builder
	tools       map[sdk.ToolCallId]*probeTool
	permissions int
}

func (c *probeClient) SessionUpdate(_ context.Context, n sdk.SessionNotification) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.updates++
	u := n.Update
	switch {
	case u.AgentMessageChunk != nil && u.AgentMessageChunk.Content.Text != nil:
		c.reply.WriteString(u.AgentMessageChunk.Content.Text.Text)
	case u.ToolCall != nil:
		c.tools[u.ToolCall.ToolCallId] = &probeTool{kind: u.ToolCall.Kind, title: u.ToolCall.Title}
	case u.ToolCallUpdate != nil:
		tool := c.tools[u.ToolCallUpdate.ToolCallId]
		if tool == nil {
			tool = &probeTool{}
			c.tools[u.ToolCallUpdate.ToolCallId] = tool
		}
		if kind, ok := u.ToolCallUpdate.Kind.Value(); ok {
			tool.kind = kind
		}
		if title, ok := u.ToolCallUpdate.Title.Value(); ok {
			tool.title = title
		}
	}
	return nil
}

func (c *probeClient) RequestPermission(_ context.Context, p sdk.RequestPermissionRequest) (sdk.RequestPermissionResponse, error) {
	c.mu.Lock()
	c.permissions++
	c.mu.Unlock()
	for _, option := range p.Options {
		if option.Kind == sdk.PermissionOptionKindAllowOnce {
			return sdk.RequestPermissionResponse{Outcome: sdk.RequestPermissionOutcome{Selected: &sdk.RequestPermissionOutcomeSelected{OptionId: option.OptionId}}}, nil
		}
	}
	return sdk.RequestPermissionResponse{Outcome: sdk.RequestPermissionOutcome{Cancelled: &sdk.RequestPermissionOutcomeCancelled{}}}, nil
}

func (c *probeClient) resetText() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.reply.Reset()
}

func (c *probeClient) replyText() string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.reply.String()
}

func (c *probeClient) count() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.updates
}

func (c *probeClient) permissionCount() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.permissions
}

func (c *probeClient) toolCalls() map[sdk.ToolCallId]probeTool {
	c.mu.Lock()
	defer c.mu.Unlock()
	tools := make(map[sdk.ToolCallId]probeTool, len(c.tools))
	for id, tool := range c.tools {
		tools[id] = *tool
	}
	return tools
}

func (*probeClient) ReadTextFile(context.Context, sdk.ReadTextFileRequest) (sdk.ReadTextFileResponse, error) {
	return sdk.ReadTextFileResponse{}, sdk.NewMethodNotFound(sdk.ClientMethodFsReadTextFile)
}

func (*probeClient) WriteTextFile(context.Context, sdk.WriteTextFileRequest) (sdk.WriteTextFileResponse, error) {
	return sdk.WriteTextFileResponse{}, sdk.NewMethodNotFound(sdk.ClientMethodFsWriteTextFile)
}

func (*probeClient) CreateTerminal(context.Context, sdk.CreateTerminalRequest) (sdk.CreateTerminalResponse, error) {
	return sdk.CreateTerminalResponse{}, sdk.NewMethodNotFound(sdk.ClientMethodTerminalCreate)
}

func (*probeClient) KillTerminal(context.Context, sdk.KillTerminalRequest) (sdk.KillTerminalResponse, error) {
	return sdk.KillTerminalResponse{}, sdk.NewMethodNotFound(sdk.ClientMethodTerminalKill)
}

func (*probeClient) TerminalOutput(context.Context, sdk.TerminalOutputRequest) (sdk.TerminalOutputResponse, error) {
	return sdk.TerminalOutputResponse{}, sdk.NewMethodNotFound(sdk.ClientMethodTerminalOutput)
}

func (*probeClient) ReleaseTerminal(context.Context, sdk.ReleaseTerminalRequest) (sdk.ReleaseTerminalResponse, error) {
	return sdk.ReleaseTerminalResponse{}, sdk.NewMethodNotFound(sdk.ClientMethodTerminalRelease)
}

func (*probeClient) WaitForTerminalExit(context.Context, sdk.WaitForTerminalExitRequest) (sdk.WaitForTerminalExitResponse, error) {
	return sdk.WaitForTerminalExitResponse{}, sdk.NewMethodNotFound(sdk.ClientMethodTerminalWaitForExit)
}

func (*probeClient) CreateElicitation(context.Context, sdk.CreateElicitationRequest) (sdk.CreateElicitationResponse, error) {
	return sdk.CreateElicitationResponse{}, sdk.NewMethodNotFound(sdk.ClientMethodElicitationCreate)
}

func (*probeClient) CompleteElicitation(context.Context, sdk.CompleteElicitationNotification) error {
	return nil
}

// sdkErrors keeps every error the SDK logs, such as a notification it could
// not decode; notifications it has no handler for are logged below error.
type sdkErrors struct {
	mu      sync.Mutex
	records []string
}

func (e *sdkErrors) Enabled(_ context.Context, level slog.Level) bool {
	return level >= slog.LevelError
}
func (e *sdkErrors) WithAttrs([]slog.Attr) slog.Handler { return e }
func (e *sdkErrors) WithGroup(string) slog.Handler      { return e }

func (e *sdkErrors) Handle(_ context.Context, rec slog.Record) error {
	line := rec.Message
	rec.Attrs(func(a slog.Attr) bool {
		value := a.Value.String()
		if len(value) > 600 {
			value = value[:600] + "…"
		}
		line += fmt.Sprintf(" %s=%s", a.Key, value)
		return true
	})
	e.mu.Lock()
	defer e.mu.Unlock()
	e.records = append(e.records, line)
	return nil
}

func (e *sdkErrors) all() []string {
	e.mu.Lock()
	defer e.mu.Unlock()
	return append([]string(nil), e.records...)
}

type lockedBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *lockedBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *lockedBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}
