package claudecode

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/ycvk/acorn/config"
	"github.com/ycvk/acorn/core"
)

// realMount mounts one HTTP MCP server with an echo tool that says which run
// it was called in.
type realMount struct {
	url string
}

func (m realMount) MountKey(context.Context, core.AgentThread) (string, error) { return "real", nil }

func (m realMount) Mount(_ context.Context, proc core.AgentProcess) (core.AgentMount, error) {
	return core.AgentMount{Key: "real", Servers: []core.AgentMCPServer{{Name: "acorn_probe", URL: m.url, Headers: map[string]string{"Authorization": "Bearer probe"}}}}, nil
}

// TestRealClaudeCode runs two turns of an installed Claude Code through the
// driver on haiku: a reply, then a call to a mounted MCP tool that the
// driver proves and a write the owner refuses, in the same process. It runs
// only when ACORN_REAL_CLAUDE gives Claude Code's command, signs in with the
// owner's own login and spends two small turns of their subscription.
func TestRealClaudeCode(t *testing.T) {
	command := strings.Fields(os.Getenv("ACORN_REAL_CLAUDE"))
	if len(command) == 0 {
		t.Skip("ACORN_REAL_CLAUDE names no Claude Code command")
	}
	srv := mcp.NewServer(&mcp.Implementation{Name: "acorn-probe", Version: "1"}, nil)
	srv.AddTool(&mcp.Tool{Name: "echo", Description: "Echo the text back", InputSchema: json.RawMessage(`{"type":"object","properties":{"text":{"type":"string"}},"required":["text"]}`)},
		func(_ context.Context, req *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
			var args struct{ Text string }
			if err := json.Unmarshal(req.Params.Arguments, &args); err != nil {
				return nil, err
			}
			return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: "echo:" + args.Text}}}, nil
		})
	handler := mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return srv }, nil)
	server := httptest.NewServer(handler)
	defer server.Close()

	d := New([]config.AgentConfig{{Name: "real", Command: command, Protocol: config.AgentProtocolClaudeCode}}, os.Environ, realMount{url: server.URL}, openerFunc(func(context.Context, string, string) (bool, error) { return false, nil }))
	defer func() {
		if err := d.Close(); err != nil {
			t.Error(err)
		}
	}()
	ctx, cancel := context.WithTimeout(context.Background(), 4*time.Minute)
	defer cancel()
	dir := t.TempDir()
	h := &heard{refuse: func(p core.AgentPermission) bool { return p.Kind == "edit" }}
	turn := core.AgentTurn{RunID: "run-1", SessionID: "thread", Agent: "real", WorkDir: dir, Settings: core.AgentSettings{Model: "haiku", Mode: "default"}, Input: "Reply with the single word ok."}
	if err := d.RunTurn(ctx, turn, h.hooks()); err != nil {
		t.Fatal(err)
	}
	if len(h.opened) != 1 {
		t.Fatalf("sessions opened = %v", h.opened)
	}
	t.Logf("first turn: %q", h.kinds())
	turn.RunID, turn.AgentSession = "run-2", h.opened[0]
	turn.Input = "Call the echo tool of the acorn_probe MCP server with text hi. Then use the Write tool once to create probe.txt containing hi. If the write is refused, stop and say refused."
	if err := d.RunTurn(ctx, turn, h.hooks()); err != nil {
		t.Fatal(err)
	}
	t.Logf("second turn: %q", h.kinds())
	h.mu.Lock()
	defer h.mu.Unlock()
	var mcpAsked, writeAsked bool
	for _, asked := range h.asked {
		t.Logf("asked %s %q mcp=%+v diffs=%d", asked.Kind, asked.Title, asked.MCP, len(asked.Diffs))
		if asked.MCP != nil && asked.MCP.Server == "acorn_probe" && asked.MCP.Tool == "echo" {
			mcpAsked = true
		}
		if asked.Kind == "edit" && len(asked.Diffs) == 1 && filepath.Base(asked.Diffs[0].Path) == "probe.txt" {
			writeAsked = true
		}
	}
	if !mcpAsked || !writeAsked {
		t.Fatalf("the owner was asked %+v", h.asked)
	}
	if _, err := os.Stat(filepath.Join(dir, "probe.txt")); !os.IsNotExist(err) {
		t.Fatalf("a refused write wrote probe.txt: %v", err)
	}
	if len(h.usage) != 2 {
		t.Fatalf("usage = %d", len(h.usage))
	}
	d.mu.Lock()
	procs := len(d.procs)
	d.mu.Unlock()
	if procs != 1 {
		t.Fatalf("the driver keeps %d processes", procs)
	}
}

// TestRealClaudeCodeReadsAMessageDuringATurn sends an installed Claude Code
// a message while it runs a command, which it reads with the command's result
// and answers in the same turn, and then stops a turn that has not read one:
// Claude Code drops it and takes the next turn in the same process. It runs
// as TestRealClaudeCode does and spends three small turns.
func TestRealClaudeCodeReadsAMessageDuringATurn(t *testing.T) {
	command := strings.Fields(os.Getenv("ACORN_REAL_CLAUDE"))
	if len(command) == 0 {
		t.Skip("ACORN_REAL_CLAUDE names no Claude Code command")
	}
	d := New([]config.AgentConfig{{Name: "real", Command: command, Protocol: config.AgentProtocolClaudeCode}}, os.Environ, nil, openerFunc(func(context.Context, string, string) (bool, error) { return false, nil }))
	defer func() {
		if err := d.Close(); err != nil {
			t.Error(err)
		}
	}()
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	h := &heard{answer: core.AgentAllowed}
	// queue has the owner send text once Claude Code makes its nth call.
	queue := func(calls int, id int64, text string) {
		waitUntil(t, "Claude Code's call", func() bool {
			started := 0
			for _, kind := range h.kinds() {
				if strings.HasPrefix(kind, "tool_call_started:") {
					started++
				}
			}
			return started >= calls
		})
		h.mu.Lock()
		h.queued = append(h.queued, core.AgentMessage{QueuedID: id, Text: text})
		h.mu.Unlock()
	}
	turn := core.AgentTurn{RunID: "run-1", SessionID: "thread", Agent: "real", WorkDir: t.TempDir(), Settings: core.AgentSettings{Model: "haiku", Mode: "default"},
		Input: "Use the Bash tool once to run `sleep 4`. Then reply with one short sentence."}
	ended := make(chan error, 1)
	go func() { ended <- d.RunTurn(ctx, turn, h.hooks()) }()
	queue(1, 1, "Also: end your reply with the word PINEAPPLE.")
	if err := <-ended; err != nil {
		t.Fatal(err)
	}
	kinds := h.kinds()
	t.Logf("the turn a message joined: %q", kinds)
	if last := kinds[len(kinds)-1]; !strings.Contains(last, "PINEAPPLE") || !slices.Equal(h.taken, []int64{1}) || len(h.usage) != 1 {
		t.Fatalf("the turn ended with %q, took %v and replied %d times", last, h.taken, len(h.usage))
	}

	turn.RunID, turn.AgentSession = "run-2", h.opened[0]
	turn.Input = "Use the Bash tool once to run `sleep 20`. Then reply with one short sentence."
	stopCtx, stop := context.WithCancelCause(ctx)
	go func() { ended <- d.RunTurn(stopCtx, turn, h.hooks()) }()
	queue(2, 2, "Reply with the word MANGO.")
	time.Sleep(3 * queuePoll)
	stopped := time.Now()
	stop(core.ErrRunStopped)
	if err := <-ended; !errors.Is(err, core.ErrRunStopped) {
		t.Fatalf("the stopped turn ended with %v", err)
	}
	if took := time.Since(stopped); took > 3*time.Second || !slices.Equal(h.taken, []int64{1}) {
		t.Fatalf("the turn stopped after %s having taken %v", took, h.taken)
	}
	turn.RunID, turn.Input = "run-3", "Reply with the single word ok."
	if err := d.RunTurn(ctx, turn, h.hooks()); err != nil {
		t.Fatal(err)
	}
	kinds = h.kinds()
	t.Logf("the turn after the stop: %q", kinds[len(kinds)-1])
	if strings.Contains(strings.Join(kinds, " "), "MANGO") {
		t.Fatalf("Claude Code answered a message the stop dropped: %q", kinds)
	}
}
