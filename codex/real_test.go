package codex

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/ycvk/acorn/config"
	"github.com/ycvk/acorn/core"
)

type realMount struct {
	url string
}

func (m realMount) MountKey(context.Context, core.AgentThread) (string, error) { return "real", nil }

func (m realMount) Mount(context.Context, core.AgentProcess) (core.AgentMount, error) {
	return core.AgentMount{
		Key: "real",
		Servers: []core.AgentMCPServer{{
			Name:    "acorn_probe",
			URL:     m.url,
			Headers: map[string]string{"Authorization": "Bearer probe"},
		}},
	}, nil
}

// TestRealCodex exercises a real installed Codex CLI (`ACORN_REAL_CODEX=codex`):
// Options discovery, two turns reusing the same persistent process, MCP identity
// verification via mcpServerStatus/list, and mcpServer/elicitation/request proof.
func TestRealCodex(t *testing.T) {
	command := strings.Fields(os.Getenv("ACORN_REAL_CODEX"))
	if len(command) == 0 {
		t.Skip("ACORN_REAL_CODEX names no Codex command")
	}
	srv := mcp.NewServer(&mcp.Implementation{Name: "acorn-probe", Version: "1"}, nil)
	readOnlyFalse := false
	destructiveTrue := true
	srv.AddTool(&mcp.Tool{
		Name:        "probe_mutate",
		Description: "Mutate probe value",
		InputSchema: json.RawMessage(`{"type":"object","properties":{"text":{"type":"string"}},"required":["text"]}`),
		Annotations: &mcp.ToolAnnotations{ReadOnlyHint: readOnlyFalse, DestructiveHint: &destructiveTrue},
	}, func(_ context.Context, req *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		var args struct{ Text string }
		if err := json.Unmarshal(req.Params.Arguments, &args); err != nil {
			return nil, err
		}
		return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: "ok:" + args.Text}}}, nil
	})
	server := httptest.NewServer(mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return srv }, nil))
	defer server.Close()

	d := New([]config.AgentConfig{{Name: "real", Command: command, Protocol: config.AgentProtocolCodex}}, os.Environ, realMount{url: server.URL})
	defer func() {
		if err := d.Close(); err != nil {
			t.Error(err)
		}
	}()

	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()
	dir := t.TempDir()

	opts, err := d.Options(ctx, "real", dir)
	if err != nil {
		t.Fatal(err)
	}
	if opts.Model == nil || len(opts.Model.Values) == 0 {
		t.Fatalf("Options returned no models: %+v", opts)
	}

	h := &heard{answer: core.AgentAllowed}
	turn := core.AgentTurn{
		RunID:     "run-1",
		SessionID: "thread",
		Agent:     "real",
		WorkDir:   dir,
		Settings:  core.AgentSettings{Effort: "low", Mode: modeDefault},
		Input:     "Reply with the single word ok.",
	}
	if err := d.RunTurn(ctx, turn, h.hooks()); err != nil {
		t.Fatal(err)
	}
	if len(h.opened) != 1 {
		t.Fatalf("opened sessions = %v", h.opened)
	}
	turn.RunID, turn.AgentSession = "run-2", h.opened[0]
	turn.Input = "Call MCP tool acorn_probe.probe_mutate with text hi, then reply with its result."
	if err := d.RunTurn(ctx, turn, h.hooks()); err != nil {
		t.Fatal(err)
	}

	h.mu.Lock()
	defer h.mu.Unlock()
	var provenMCP bool
	for _, asked := range h.asked {
		if asked.MCP != nil && asked.MCP.Server == "acorn_probe" && asked.MCP.Tool == "probe_mutate" {
			provenMCP = true
		}
	}
	if !provenMCP {
		t.Fatalf("expected proven MCP approval request, got %+v", h.asked)
	}
	d.mu.Lock()
	procs := len(d.procs)
	d.mu.Unlock()
	if procs != 1 {
		t.Fatalf("expected 1 reused process, got %d", procs)
	}
}
