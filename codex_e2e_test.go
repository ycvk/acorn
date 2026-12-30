package acorn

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
	"sync"
	"syscall"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/ycvk/acorn/acorntest"
	"github.com/ycvk/acorn/api"
	"github.com/ycvk/acorn/core"
)

func openCodex(t *testing.T, codex *acorntest.Codex, hooks Hooks) (k *Kernel, threadID, dir string) {
	t.Helper()
	k = openKernelWithHooks(t, serveModel(t, acorntest.NewModel(), codex.Config("codex")), core.ApprovalRules{}, hooks)
	dir = t.TempDir()
	thread, err := k.Services().Threads.CreateThread(context.Background(), "codex", dir, "codex")
	if err != nil {
		t.Fatal(err)
	}
	return k, thread.ID, dir
}

func codexPIDs(entries []acorntest.CodexLogEntry) []int {
	var found []int
	for _, entry := range entries {
		if !slices.Contains(found, entry.PID) {
			found = append(found, entry.PID)
		}
	}
	return found
}

// Codex runs a thread's turns in one persistent app-server process, resumes
// the same Codex thread after a process crash, records plan/usage/context/rate
// limits, and applies per-turn settings.
func TestCodexPersistentProcessResumeAndTelemetry(t *testing.T) {
	codex := acorntest.NewCodex(t, acorntest.CodexScript{
		Turns: []acorntest.CodexTurn{
			{Steps: []acorntest.CodexStep{
				{Think: "Inspecting workspace."},
				{Plan: []acorntest.CodexPlanStep{{Step: "Read code", Status: "inProgress"}, {Step: "Write fix", Status: "pending"}}},
				{Command: &acorntest.CodexCommand{ID: "cmd-1", Command: "echo hi", Output: "hi\n"}},
				{Context: 18_000},
				{Limits: []int{42, 15}},
				{Say: "First turn done."},
			}},
			{Steps: []acorntest.CodexStep{
				{Say: "Second turn reused process."},
			}},
			{Steps: []acorntest.CodexStep{
				{Say: "Third turn resumed after kill."},
			}},
		},
	})
	var mu sync.Mutex
	settings := core.AgentSettings{Model: "gpt-6-luna", Effort: "low", Mode: "on-request"}
	k, threadID, _ := openCodex(t, codex, Hooks{
		AgentSettings: codexSettingsFunc(func(context.Context, core.AgentTurn) (core.AgentSettings, error) {
			mu.Lock()
			defer mu.Unlock()
			return settings, nil
		}),
	})
	defer closeKernel(t, k)
	ctx := context.Background()

	run1 := sendOwner(t, k, threadID, "Start")
	waitRun(t, k, run1.ID, "completed")
	messages, err := k.Services().Threads.ListMessages(ctx, threadID, 10)
	if err != nil {
		t.Fatal(err)
	}
	if reply := messages[len(messages)-1]; reply.Role != "assistant" || reply.Content.Text != "First turn done." {
		t.Fatalf("run1 reply = %s %q", reply.Role, reply.Content.Text)
	}
	sess1, err := k.store.LoadSession(ctx, threadID)
	if err != nil || sess1.AgentSession == "" {
		t.Fatalf("session after run1 = %+v, %v", sess1, err)
	}

	events := runEventsOf(t, k, run1.ID)
	for kind, want := range map[string]int{
		core.EventAgentProcessStarted: 1,
		core.EventAgentPrompted:       1,
		core.EventAgentContext:        1,
		core.EventAgentUsage:          1,
		core.EventAgentRateLimits:     1,
	} {
		if got := countKind(events, kind); got < want {
			t.Fatalf("run1 recorded %d %s (want >= %d): %s", got, kind, want, acorntest.EventKinds(events))
		}
	}
	if countKind(events, "plan.updated") < 1 {
		t.Fatalf("run1 missing plan.updated: %s", acorntest.EventKinds(events))
	}

	// Switch settings for turn 2; same persistent process should handle it.
	mu.Lock()
	settings = core.AgentSettings{Model: "gpt-5.6-luna", Effort: "high", Mode: "read-only"}
	mu.Unlock()
	run2 := sendOwner(t, k, threadID, "Continue")
	waitRun(t, k, run2.ID, "completed")
	starts := codex.Logged(t, "start")
	if len(starts) != 1 {
		t.Fatalf("expected process reuse across turns, starts = %+v", starts)
	}
	turns := codex.Logged(t, "turn/start")
	if len(turns) != 2 || turns[0].Policy != "on-request" || turns[0].Sandbox != "workspaceWrite" ||
		turns[1].Model != "gpt-5.6-luna" || turns[1].Effort != "high" || turns[1].Sandbox != "readOnly" {
		t.Fatalf("turn/start settings = %+v", turns)
	}

	// Kill the persistent Codex process; turn 3 must spawn a new process and thread/resume.
	if err := syscall.Kill(-starts[0].PID, syscall.SIGKILL); err != nil && !errors.Is(err, syscall.ESRCH) {
		t.Fatalf("kill codex: %v", err)
	}
	waitFor(t, "killed codex process to exit", func() bool {
		return errors.Is(syscall.Kill(starts[0].PID, 0), syscall.ESRCH)
	})

	run3 := sendOwner(t, k, threadID, "After crash")
	waitRun(t, k, run3.ID, "completed")
	resumes := codex.Logged(t, "thread/resume")
	if len(resumes) != 1 || resumes[0].Session != sess1.AgentSession {
		t.Fatalf("resumes = %+v, want session %q", resumes, sess1.AgentSession)
	}
	if len(codexPIDs(codex.Logged(t, "start"))) != 2 {
		t.Fatalf("expected 2 distinct PIDs after kill")
	}
}

// Approvals (command accept/decline, file change with diffs, user input
// questions) flow through Acorn's pending actions cleanly.
func TestCodexApprovalsDiffsAndQuestions(t *testing.T) {
	codex := acorntest.NewCodex(t, acorntest.CodexScript{
		Turns: []acorntest.CodexTurn{{Steps: []acorntest.CodexStep{
			{Command: &acorntest.CodexCommand{ID: "cmd-allow", Command: "echo ok", Output: "ok", Ask: true}},
			{Command: &acorntest.CodexCommand{ID: "cmd-deny", Command: "rm -rf /tmp/x", Ask: true}},
			{FileChange: &acorntest.CodexFileChange{
				ID:      "edit-allow",
				Path:    "hello.txt",
				Kind:    "add",
				Diff:    "@@ -0,0 +1 @@\n+hello codex",
				Content: "hello codex\n",
				Ask:     true,
			}},
			{Questions: []acorntest.CodexQuestion{{
				ID:       "q1",
				Header:   "Target",
				Question: "Which environment?",
				Options:  []string{"staging", "prod"},
			}}},
			{Say: "All answered."},
		}}},
	})
	k, threadID, dir := openCodex(t, codex, Hooks{})
	defer closeKernel(t, k)
	ctx := context.Background()
	run := sendOwner(t, k, threadID, "Do gated work")

	// 1. Approve cmd-allow
	a1 := waitPendingAction(t, k, run.ID)
	d1, err := k.Services().PendingAction.Get(ctx, a1.ActionID)
	if err != nil {
		t.Fatal(err)
	}
	if d1.Kind != string(core.PendingActionKindToolApproval) || !strings.Contains(d1.ToolSummary, "echo ok") {
		t.Fatalf("d1 = %+v", d1)
	}
	decide(t, k, a1.ActionID, "accept")

	// 2. Refuse cmd-deny (Codex receives "decline" and continues the turn)
	a2 := waitNextPendingCodexAction(t, k, run.ID, a1.ActionID)
	decide(t, k, a2.ActionID, "decline")

	// 3. Approve fileChange and confirm Diffs were attached to the approval card
	a3 := waitNextPendingCodexAction(t, k, run.ID, a2.ActionID)
	d3, err := k.Services().PendingAction.Get(ctx, a3.ActionID)
	if err != nil {
		t.Fatal(err)
	}
	if len(d3.Diffs) != 1 || filepath.Base(d3.Diffs[0].Path) != "hello.txt" || d3.Diffs[0].New != "hello codex" {
		t.Fatalf("d3 diffs = %+v", d3.Diffs)
	}
	decide(t, k, a3.ActionID, "accept")

	// 4. Answer structured question
	a4 := waitNextPendingCodexAction(t, k, run.ID, a3.ActionID)
	if a4.Kind != string(core.PendingActionKindOperatorQuestion) || len(a4.Options) != 2 {
		t.Fatalf("a4 = %+v", a4)
	}
	if _, err := k.Services().PendingAction.Decide(ctx, a4.ActionID, api.PendingActionDecisionInput{
		Decision:         "answer",
		SelectedOptionID: a4.Options[0].ID,
	}); err != nil {
		t.Fatal(err)
	}

	waitRun(t, k, run.ID, "completed")
	data, err := os.ReadFile(filepath.Join(dir, "hello.txt"))
	if err != nil || string(data) != "hello codex\n" {
		t.Fatalf("hello.txt = %q, %v", data, err)
	}
	qLogs := codex.Logged(t, "questions")
	if len(qLogs) != 1 || qLogs[0].Answers["q1"] != "staging" {
		t.Fatalf("questions log = %+v", qLogs)
	}
	pLogs := codex.Logged(t, "permission")
	if len(pLogs) != 3 || pLogs[0].Text != "cmd-allow:accept" || pLogs[1].Text != "cmd-deny:decline" || pLogs[2].Text != "edit-allow:accept" {
		t.Fatalf("permission log = %+v", pLogs)
	}
}

// Mounted HTTP MCP server identity proof: verified server routes through
// AgentPermissionPolicy (auto-allowing read-only tools and escalating write
// tools); mismatched URL never auto-approves.
func TestCodexMCPIdentityProofAndPolicy(t *testing.T) {
	srv := mcp.NewServer(&mcp.Implementation{Name: "oak-test", Version: "1"}, nil)
	srv.AddTool(&mcp.Tool{Name: "read_state", Description: "Read", InputSchema: json.RawMessage(`{"type":"object"}`)},
		func(context.Context, *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
			return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: "state-ok"}}}, nil
		})
	srv.AddTool(&mcp.Tool{Name: "mutate_state", Description: "Write", InputSchema: json.RawMessage(`{"type":"object"}`)},
		func(context.Context, *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
			return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: "mutated"}}}, nil
		})
	httpSrv := httptest.NewServer(mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return srv }, nil))
	defer httpSrv.Close()

	mount := &codexMCPMount{
		key: "v1",
		servers: []core.AgentMCPServer{{
			Name:    "oak_deadbeef",
			URL:     httpSrv.URL,
			Headers: map[string]string{"Authorization": "Bearer secret-tok"},
		}},
	}
	policy := codexPermPolicyFunc(func(_ context.Context, _ core.AgentTurn, p core.AgentPermission) (bool, error) {
		return p.MCP != nil && p.MCP.Server == "oak_deadbeef" && p.MCP.Tool == "read_state", nil
	})

	// 1. Proven server: read_state auto-allowed, mutate_state asks owner.
	codex := acorntest.NewCodex(t, acorntest.CodexScript{
		MCPPending: 1,
		Turns: []acorntest.CodexTurn{{Steps: []acorntest.CodexStep{
			{MCP: &acorntest.CodexMCPCall{Tool: "read_state", Ask: true}},
			{MCP: &acorntest.CodexMCPCall{Tool: "mutate_state", Ask: true, SayResult: true}},
		}}},
	})
	k, threadID, _ := openCodex(t, codex, Hooks{AgentMCP: mount, AgentPermissions: policy})
	defer closeKernel(t, k)
	ctx := context.Background()
	run := sendOwner(t, k, threadID, "Use MCP")
	pending := waitPendingAction(t, k, run.ID)
	detail, err := k.Services().PendingAction.Get(ctx, pending.ActionID)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(detail.ToolSummary, "mutate_state") {
		t.Fatalf("expected mutate_state approval, got %+v", detail)
	}
	decide(t, k, pending.ActionID, "accept")
	waitRun(t, k, run.ID, "completed")
	messages, err := k.Services().Threads.ListMessages(ctx, threadID, 10)
	if err != nil {
		t.Fatal(err)
	}
	if got := messages[len(messages)-1].Content.Text; got != "mutated" {
		t.Fatalf("reply = %q, want mutated", got)
	}

	// 2. Spoofed URL: read_state must NOT be auto-allowed; owner is asked.
	spoofed := acorntest.NewCodex(t, acorntest.CodexScript{
		MCPURL: "http://127.0.0.1:9999/other",
		Turns: []acorntest.CodexTurn{{Steps: []acorntest.CodexStep{
			{MCP: &acorntest.CodexMCPCall{Tool: "read_state", Ask: true, ExpectError: true}},
			{Say: "done"},
		}}},
	})
	k2, thread2, _ := openCodex(t, spoofed, Hooks{AgentMCP: mount, AgentPermissions: policy})
	defer closeKernel(t, k2)
	run2 := sendOwner(t, k2, thread2, "Try spoofed")
	spoofPending := waitPendingAction(t, k2, run2.ID)
	spoofDetail, err := k2.Services().PendingAction.Get(ctx, spoofPending.ActionID)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(spoofDetail.ToolSummary, "read_state") {
		t.Fatalf("spoofed server bypassed owner approval: %+v", spoofDetail)
	}
	decide(t, k2, spoofPending.ActionID, "decline")
	waitRun(t, k2, run2.ID, "completed")
}

// Mid-turn owner messages are steered into the active Codex turn via
// turn/steer and taken out of the queue into the running run.
func TestCodexSteersQueuedMessageDuringTurn(t *testing.T) {
	codex := acorntest.NewCodex(t, acorntest.CodexScript{
		Turns: []acorntest.CodexTurn{{Steps: []acorntest.CodexStep{
			{AwaitSteer: true},
		}}},
	})
	k, threadID, _ := openCodex(t, codex, Hooks{})
	defer closeKernel(t, k)
	run := sendOwner(t, k, threadID, "Initial task")
	waitFor(t, "codex turn/start", func() bool { return len(codex.Logged(t, "turn/start")) == 1 })

	sendMessage(t, k, threadID, "Also include PINEAPPLE", sendQueued)
	waitRun(t, k, run.ID, "completed")
	messages, err := k.Services().Threads.ListMessages(context.Background(), threadID, 10)
	if err != nil {
		t.Fatal(err)
	}
	if got := messages[len(messages)-1].Content.Text; got != "Steered: Also include PINEAPPLE" {
		t.Fatalf("steered reply = %q", got)
	}
	steers := codex.Logged(t, "turn/steer")
	if len(steers) != 1 || steers[0].Text != "Also include PINEAPPLE" {
		t.Fatalf("turn/steer log = %+v", steers)
	}
}

// Structured Codex turn errors (401/402/429) preserve error codes and HTTP
// status codes in the failed run's Error text, and InterruptRun sends
// turn/interrupt cleanly.
func TestCodexStructuredErrorsAndStop(t *testing.T) {
	codex := acorntest.NewCodex(t, acorntest.CodexScript{
		Turns: []acorntest.CodexTurn{
			{Fail: "Credit exhausted", ErrorCode: "usageLimitExceeded"},
			{Fail: "Invalid auth", ErrorCode: "unauthorized"},
			{Steps: []acorntest.CodexStep{{Hold: true}}},
		},
	})
	k, threadID, _ := openCodex(t, codex, Hooks{})
	defer closeKernel(t, k)

	run1 := sendOwner(t, k, threadID, "Turn 1")
	if errText := waitFailed(t, k, run1.ID); !strings.Contains(errText, "usageLimitExceeded") || !strings.Contains(errText, "Credit exhausted") {
		t.Fatalf("run1 error = %q", errText)
	}

	run2 := sendOwner(t, k, threadID, "Turn 2")
	if errText := waitFailed(t, k, run2.ID); !strings.Contains(errText, "needs a login") || !strings.Contains(errText, "unauthorized") {
		t.Fatalf("run2 error = %q", errText)
	}

	run3 := sendOwner(t, k, threadID, "Turn 3")
	waitFor(t, "turn 3 started", func() bool { return len(codex.Logged(t, "turn/start")) == 3 })
	if err := k.Services().Runs.InterruptRun(context.Background(), run3.ID); err != nil {
		t.Fatal(err)
	}
	if errText := waitFailed(t, k, run3.ID); errText != core.ErrRunStopped.Error() {
		t.Fatalf("stopped run error = %q", errText)
	}
	if len(codex.Logged(t, "turn/interrupt")) == 0 {
		t.Fatal("expected turn/interrupt on stop")
	}
}

type codexSettingsFunc func(context.Context, core.AgentTurn) (core.AgentSettings, error)

func (f codexSettingsFunc) SettingsForTurn(ctx context.Context, turn core.AgentTurn) (core.AgentSettings, error) {
	return f(ctx, turn)
}

type codexPermPolicyFunc func(context.Context, core.AgentTurn, core.AgentPermission) (bool, error)

func (f codexPermPolicyFunc) AllowsPermission(ctx context.Context, turn core.AgentTurn, p core.AgentPermission) (bool, error) {
	return f(ctx, turn, p)
}

type codexMCPMount struct {
	key     string
	servers []core.AgentMCPServer
}

func (m *codexMCPMount) MountKey(context.Context, core.AgentThread) (string, error) {
	return m.key, nil
}

func (m *codexMCPMount) Mount(context.Context, core.AgentProcess) (core.AgentMount, error) {
	return core.AgentMount{Key: m.key, Servers: m.servers}, nil
}

func waitNextPendingCodexAction(t *testing.T, k *Kernel, runID, prevID string) api.PendingActionSummary {
	t.Helper()
	var next api.PendingActionSummary
	waitFor(t, "next pending action after "+prevID, func() bool {
		summary := waitPendingAction(t, k, runID)
		if summary.ActionID != prevID {
			next = summary
			return true
		}
		return false
	})
	return next
}
