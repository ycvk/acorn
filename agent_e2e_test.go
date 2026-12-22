package acorn

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/ycvk/acorn/acorntest"
	"github.com/ycvk/acorn/api"
	"github.com/ycvk/acorn/core"
)

// A thread is opened with one of the configured agents or with none, and
// keeps it; an agent the config does not name is refused, and an agent's
// thread needs a directory to run in.
func TestThreadKeepsTheAgentItWasOpenedWith(t *testing.T) {
	cfg := serveModel(t, acorntest.NewModel(), "agents:\n  - name: grok\n    command: [grok, agent, stdio]\n")
	k := openKernel(t, cfg, core.ApprovalRules{})
	defer closeKernel(t, k)
	ctx := context.Background()
	threads := k.Services().Threads

	opened, err := threads.CreateThread(ctx, "by grok", t.TempDir(), "grok")
	if err != nil {
		t.Fatal(err)
	}
	if opened.Agent != "grok" {
		t.Fatalf("opened with agent %q", opened.Agent)
	}
	loaded, err := threads.GetThread(ctx, opened.ID)
	if err != nil {
		t.Fatal(err)
	}
	if loaded.Agent != "grok" {
		t.Fatalf("loaded with agent %q", loaded.Agent)
	}
	kernel, err := threads.CreateThread(ctx, "by the kernel", "", "")
	if err != nil {
		t.Fatal(err)
	}
	if kernel.Agent != "" {
		t.Fatalf("a thread opened without an agent has %q", kernel.Agent)
	}
	if _, err := threads.CreateThread(ctx, "by claude", t.TempDir(), "claude"); !errors.Is(err, core.ErrUnknownAgent) {
		t.Fatalf("a thread opened with an agent the config does not name: %v", err)
	}
	if _, err := threads.CreateThread(ctx, "nowhere", "", "grok"); !errors.Is(err, api.ErrInvalidRequest) {
		t.Fatalf("an agent's thread without a directory: %v", err)
	}
	if agents := k.Services().Capabilities.Snapshot(ctx, api.CapabilitySnapshotOptions{}).Agents; !slices.Equal(agents, []string{"grok"}) {
		t.Fatalf("capabilities list agents %v", agents)
	}
}

// The agent carries out the turn: its reply streams into the conversation,
// its tool calls are steps with their kind, title, input and output, its
// plan is the run's plan, and the model is never called. The next turn
// resumes the same session.
func TestAgentRunsTheThreadsTurns(t *testing.T) {
	agent := acorntest.NewAgent(t, acorntest.AgentScript{Turns: []acorntest.AgentTurn{
		{Steps: []acorntest.AgentStep{
			{Think: "Look first, then write."},
			{Plan: []acorntest.AgentPlanEntry{{Content: "Read the readme", Status: "completed"}, {Content: "Write  hello.txt", Status: "in_progress"}}},
			{Say: "Looking at the readme."},
			{Tool: &acorntest.AgentTool{ID: "call_read", Kind: "read", Title: "Read README.md", Input: map[string]any{"path": "README.md"}, Output: "# scratch"}},
			{Tool: &acorntest.AgentTool{ID: "call_edit", Kind: "edit", Title: "Write hello.txt", Input: map[string]any{"path": "hello.txt"}, Output: "hi", Write: "hello.txt", Late: true}},
			{Say: "Done: hello.txt says hi."},
		}},
		{Steps: []acorntest.AgentStep{{Say: "Second turn."}}},
	}})
	model := acorntest.NewModel()
	k := openKernel(t, serveModel(t, model, agent.Config("fake")), core.ApprovalRules{})
	defer closeKernel(t, k)
	ctx := context.Background()
	dir := t.TempDir()
	thread, err := k.Services().Threads.CreateThread(ctx, "agent", dir, "fake")
	if err != nil {
		t.Fatal(err)
	}

	first := sendOwner(t, k, thread.ID, "Make hello.txt say hi")
	waitRun(t, k, first.ID, "completed")
	if body, err := os.ReadFile(filepath.Join(dir, "hello.txt")); err != nil || string(body) != "hi" {
		t.Fatalf("hello.txt = %q, %v", body, err)
	}
	messages, err := k.Services().Threads.ListMessages(ctx, thread.ID, 10)
	if err != nil {
		t.Fatal(err)
	}
	reply := messages[len(messages)-1]
	if reply.Role != "assistant" || reply.Content.Text != "Done: hello.txt says hi." {
		t.Fatalf("reply = %s %q", reply.Role, reply.Content.Text)
	}
	want := []api.ToolStep{
		{CallID: "call_read", ToolName: "read", Summary: "Read README.md", Outcome: api.ToolStepSucceeded},
		{CallID: "call_edit", ToolName: "edit", Summary: "Write hello.txt", Outcome: api.ToolStepSucceeded},
	}
	if !slices.Equal(reply.Steps, want) {
		t.Fatalf("steps = %+v, want %+v", reply.Steps, want)
	}
	if labels := planLabels(reply.Plan); !slices.Equal(labels, []string{"Read the readme:done", "Write hello.txt:done"}) {
		t.Fatalf("plan = %v", labels)
	}
	step, err := k.Services().Threads.StepOutput(ctx, first.ID, "call_edit")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(step.Arguments, "hello.txt") || step.Output != "hi" {
		t.Fatalf("step output = %+v", step)
	}
	events, err := k.store.LoadEvents(ctx, first.ID)
	if err != nil {
		t.Fatal(err)
	}
	if deltas := countKind(events, "assistant.delta"); deltas < 4 {
		t.Fatalf("the reply streamed in %d deltas: %s", deltas, acorntest.EventKinds(events))
	}

	second := sendOwner(t, k, thread.ID, "Once more")
	waitRun(t, k, second.ID, "completed")
	created := agent.Logged(t, "session/new")
	resumed := agent.Logged(t, "session/resume")
	if len(created) != 1 || len(resumed) != 1 || resumed[0].Session != created[0].Session {
		t.Fatalf("sessions: new %+v, resumed %+v", created, resumed)
	}
	if prompts := agent.Logged(t, "session/prompt"); len(prompts) != 2 || prompts[0].Text != "Make hello.txt say hi" || prompts[1].Text != "Once more" {
		t.Fatalf("prompts = %+v", prompts)
	}
	started := agent.Logged(t, "initialize")
	if len(started) != 2 || !sameDir(t, started[0].Cwd, dir) {
		t.Fatalf("the agent started %+v, want two turns in %s", started, dir)
	}
	if n := len(model.Requests()); n != 0 {
		t.Fatalf("the model got %d requests", n)
	}
}

// A thread run by an agent needs no model: with none configured the kernel
// opens and the agent runs the turn. The agent's process gets none of the
// variables the config's secrets refer to.
func TestAgentThreadRunsWithoutAModel(t *testing.T) {
	t.Setenv("ACORN_AGENT_SECRET", "s3cret")
	agent := acorntest.NewAgent(t, acorntest.AgentScript{
		Turns: []acorntest.AgentTurn{{Steps: []acorntest.AgentStep{{Say: "No model needed."}}}},
		Env:   []string{"ACORN_AGENT_SECRET", "PATH"},
	})
	dir := t.TempDir()
	t.Setenv("HOME", dir)
	path := filepath.Join(dir, "acorn.yaml")
	body := "runtime:\n  storage_dir: " + filepath.Join(dir, "state") + "\nweb_access:\n  search:\n    provider: exa\n    api_key: ${ACORN_AGENT_SECRET}\n" + agent.Config("fake")
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg := loadConfig(t, path)
	cfg.Providers = nil
	if cfg.ValidateExecutionReady() == nil {
		t.Fatal("the config is ready for the kernel's own runtime")
	}
	k := openKernel(t, cfg, core.ApprovalRules{})
	defer closeKernel(t, k)
	thread, err := k.Services().Threads.CreateThread(context.Background(), "agent", t.TempDir(), "fake")
	if err != nil {
		t.Fatal(err)
	}
	run := sendOwner(t, k, thread.ID, "Hello")
	waitRun(t, k, run.ID, "completed")
	present := map[string]bool{}
	for _, entry := range agent.Logged(t, "env") {
		present[entry.Text] = entry.Present
	}
	if present["ACORN_AGENT_SECRET"] || !present["PATH"] {
		t.Fatalf("the agent's environment: %v", present)
	}
}

// An agent that only loads sessions reattaches by load; what it replays is
// already the thread's and stays out of the run.
func TestAgentReattachesByLoadWithoutTheReplay(t *testing.T) {
	agent := acorntest.NewAgent(t, acorntest.AgentScript{NoResume: true, Turns: []acorntest.AgentTurn{
		{Steps: []acorntest.AgentStep{{Say: "First."}}},
		{Steps: []acorntest.AgentStep{{Say: "Second."}}},
	}})
	k := openKernel(t, serveModel(t, acorntest.NewModel(), agent.Config("fake")), core.ApprovalRules{})
	defer closeKernel(t, k)
	thread, err := k.Services().Threads.CreateThread(context.Background(), "agent", t.TempDir(), "fake")
	if err != nil {
		t.Fatal(err)
	}
	waitRun(t, k, sendOwner(t, k, thread.ID, "one").ID, "completed")
	second := sendOwner(t, k, thread.ID, "two")
	waitRun(t, k, second.ID, "completed")
	if loads := agent.Logged(t, "session/load"); len(loads) != 1 {
		t.Fatalf("loads = %+v", loads)
	}
	events, err := k.store.LoadEvents(context.Background(), second.ID)
	if err != nil {
		t.Fatal(err)
	}
	for _, event := range events {
		if strings.Contains(eventText(event), "replayed") {
			t.Fatalf("the replay reached the run: %s", acorntest.EventKinds(events))
		}
	}
}

// A turn that cannot run or that the agent ends badly fails the run with
// the reason.
func TestAgentTurnFailures(t *testing.T) {
	twoTurns := func(second acorntest.AgentTurn) []acorntest.AgentTurn {
		return []acorntest.AgentTurn{{Steps: []acorntest.AgentStep{{Say: "first"}}}, second}
	}
	for name, tc := range map[string]struct {
		script  acorntest.AgentScript
		command []string
		turns   int
		want    string
	}{
		"missing program": {command: []string{filepath.Join(t.TempDir(), "no-such-agent")}, turns: 1, want: "start agent fake"},
		"exits mid-turn":  {script: acorntest.AgentScript{Turns: []acorntest.AgentTurn{{Steps: []acorntest.AgentStep{{Say: "about to"}, {Exit: true}}}}}, turns: 1, want: "exits in the middle of its turn"},
		"needs a login":   {script: acorntest.AgentScript{NeedsLogin: true}, turns: 1, want: "agent fake needs a login"},
		"max tokens":      {script: acorntest.AgentScript{Turns: []acorntest.AgentTurn{{Steps: []acorntest.AgentStep{{Say: "long"}}, StopReason: "max_tokens"}}}, turns: 1, want: "agent fake stopped the turn: max_tokens"},
		"cannot reattach": {script: acorntest.AgentScript{NoResume: true, NoLoad: true, Turns: twoTurns(acorntest.AgentTurn{Steps: []acorntest.AgentStep{{Say: "second"}}})}, turns: 2, want: "can neither resume nor load"},
	} {
		t.Run(name, func(t *testing.T) {
			agent := acorntest.NewAgent(t, tc.script)
			if tc.command != nil {
				agent.Command = tc.command
			}
			k := openKernel(t, serveModel(t, acorntest.NewModel(), agent.Config("fake")), core.ApprovalRules{})
			defer closeKernel(t, k)
			thread, err := k.Services().Threads.CreateThread(context.Background(), "agent", t.TempDir(), "fake")
			if err != nil {
				t.Fatal(err)
			}
			var run *api.Run
			for i := range tc.turns {
				run = sendOwner(t, k, thread.ID, "turn")
				if i < tc.turns-1 {
					waitRun(t, k, run.ID, "completed")
				}
			}
			failure := waitFailed(t, k, run.ID)
			if !strings.Contains(failure, tc.want) {
				t.Fatalf("the run failed with %q, want it to say %q", failure, tc.want)
			}
			t.Logf("the run failed with %q", failure)
		})
	}
}

// A failed turn says why on its first line, in the words the agent's error
// gives, and keeps the agent's standard error below for whoever looks
// further.
func TestAnAgentFailureSaysWhyOnItsFirstLine(t *testing.T) {
	// claude-agent-acp hands on everything the Claude Code CLI wrote to
	// standard error, which ends with the error itself.
	const why = "Claude Code process exited with code 1. stderr: [debug] loading settings\n[debug] loading plugins\nError: OAuth session expired. Please run /login."
	agent := acorntest.NewAgent(t, acorntest.AgentScript{
		FailOpen: why,
		Stderr: []string{
			"[session/create] phase=validate-cwd durationMs=1 totalMs=1",
			"[session/create] phase=settings durationMs=31 totalMs=32",
			"[session/query] resume=none apiType=native baseUrl=native",
			"claude auth status returned unparseable output",
		},
	})
	k := openKernel(t, serveModel(t, acorntest.NewModel(), agent.Config("fake")), core.ApprovalRules{})
	defer closeKernel(t, k)
	thread, err := k.Services().Threads.CreateThread(context.Background(), "agent", t.TempDir(), "fake")
	if err != nil {
		t.Fatal(err)
	}
	failure := waitFailed(t, k, sendOwner(t, k, thread.ID, "hello").ID)
	first, rest, _ := strings.Cut(failure, "\n")
	if first != "agent fake failed session/new: Error: OAuth session expired. Please run /login." {
		t.Fatalf("the failure's first line is %q; the failure is %q", first, failure)
	}
	if !strings.Contains(rest, why) || !strings.Contains(rest, "claude auth status returned unparseable output") || !strings.Contains(rest, "[session/create] phase=settings") {
		t.Fatalf("the failure below its first line is %q", rest)
	}
}

// A thread whose agent the config no longer names cannot run.
func TestAgentThreadFailsOnceItsAgentIsGone(t *testing.T) {
	agent := acorntest.NewAgent(t, acorntest.AgentScript{Turns: []acorntest.AgentTurn{{Steps: []acorntest.AgentStep{{Say: "hi"}}}}})
	cfg := serveModel(t, acorntest.NewModel(), agent.Config("fake"))
	k := openKernel(t, cfg, core.ApprovalRules{})
	thread, err := k.Services().Threads.CreateThread(context.Background(), "agent", t.TempDir(), "fake")
	if err != nil {
		t.Fatal(err)
	}
	closeKernel(t, k)
	without := *cfg
	without.Agents = nil
	k = openKernel(t, &without, core.ApprovalRules{})
	defer closeKernel(t, k)
	run := sendOwner(t, k, thread.ID, "hello")
	if failure := waitFailed(t, k, run.ID); !strings.Contains(failure, core.ErrUnknownAgent.Error()) {
		t.Fatalf("the run failed with %q", failure)
	}
}

// A call the agent asks about waits for the owner as a tool approval while
// the run goes on; the agent hears the owner's answer and acts on it.
func TestAgentAsksTheOwner(t *testing.T) {
	for _, decision := range []string{"accept", "decline"} {
		t.Run(decision, func(t *testing.T) {
			agent := acorntest.NewAgent(t, acorntest.AgentScript{Turns: []acorntest.AgentTurn{{Steps: []acorntest.AgentStep{
				{Tool: &acorntest.AgentTool{ID: "call_write", Kind: "edit", Title: "Write notes.txt", Input: map[string]any{"path": "notes.txt"}, Output: "noted", Write: "notes.txt", Ask: true}},
				{Say: "Over."},
			}}}})
			k := openKernel(t, serveModel(t, acorntest.NewModel(), agent.Config("fake")), core.ApprovalRules{})
			defer closeKernel(t, k)
			ctx := context.Background()
			dir := t.TempDir()
			thread, err := k.Services().Threads.CreateThread(ctx, "agent", dir, "fake")
			if err != nil {
				t.Fatal(err)
			}
			run := sendOwner(t, k, thread.ID, "Take notes")
			action := waitPendingAction(t, k, run.ID)
			if action.Kind != string(core.PendingActionKindToolApproval) || action.ToolName != "edit" || action.ToolSummary != "Write notes.txt" {
				t.Fatalf("pending action = %+v", action)
			}
			detail, err := k.Services().PendingAction.Get(ctx, action.ActionID)
			if err != nil {
				t.Fatal(err)
			}
			if diffs := detail.Diffs; len(diffs) != 1 || filepath.Base(diffs[0].Path) != "notes.txt" || !sameDir(t, filepath.Dir(diffs[0].Path), dir) || diffs[0].Old != "" || diffs[0].New != "noted" {
				t.Fatalf("the approval's diffs = %+v", diffs)
			}
			waitRun(t, k, run.ID, "running")
			decide(t, k, action.ActionID, decision)
			waitRun(t, k, run.ID, "completed")

			_, statErr := os.Stat(filepath.Join(dir, "notes.txt"))
			answers := agent.Logged(t, "permission")
			messages, err := k.Services().Threads.ListMessages(ctx, thread.ID, 10)
			if err != nil {
				t.Fatal(err)
			}
			steps := messages[len(messages)-1].Steps
			if decision == "accept" {
				if statErr != nil || len(answers) != 1 || answers[0].Text != "allow_once" || steps[0].Outcome != api.ToolStepSucceeded {
					t.Fatalf("accepted: file %v, answers %+v, steps %+v", statErr, answers, steps)
				}
				return
			}
			if !errors.Is(statErr, os.ErrNotExist) || len(answers) != 1 || answers[0].Text != "reject_once" || steps[0].Outcome != api.ToolStepFailed {
				t.Fatalf("declined: file %v, answers %+v, steps %+v", statErr, answers, steps)
			}
			if decided := messages[len(messages)-1].Decisions; len(decided) != 1 || decided[0].Accepted || decided[0].Unanswered {
				t.Fatalf("the owner's decline reads %+v", decided)
			}
		})
	}
}

// permissionPolicy allows the calls allow names and records every request
// it decides on.
type permissionPolicy struct {
	allow func(core.AgentPermission) bool

	mu   sync.Mutex
	seen []core.AgentPermission
}

func (p *permissionPolicy) AllowsPermission(_ context.Context, _ core.AgentTurn, permission core.AgentPermission) (bool, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.seen = append(p.seen, permission)
	return p.allow(permission), nil
}

func (p *permissionPolicy) saw(callID string) (core.AgentPermission, bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	for _, permission := range p.seen {
		if permission.ToolCallID == callID {
			return permission, true
		}
	}
	return core.AgentPermission{}, false
}

// The product's policy decides the calls an ACP agent asks about before the
// owner: one it allows goes ahead without a pending action and is recorded
// as allowed, the others wait for the owner. An ACP agent cannot prove that
// a call goes to a server mounted into its process, so the policy never sees
// an MCP tool.
func TestAPermissionPolicyDecidesAnACPAgentsCalls(t *testing.T) {
	ask := func(id, title string) acorntest.AgentStep {
		return acorntest.AgentStep{Tool: &acorntest.AgentTool{ID: id, Kind: "other", Title: title, Input: map[string]any{"call": id}, Output: "done", Ask: true}}
	}
	agent := acorntest.NewAgent(t, acorntest.AgentScript{Turns: []acorntest.AgentTurn{{Steps: []acorntest.AgentStep{
		ask("call_report", "mcp__oak__crew_report"),
		ask("call_spawn", "mcp__oak__crew_spawn"),
		{Say: "Reported."},
	}}}})
	policy := &permissionPolicy{allow: func(p core.AgentPermission) bool { return p.ToolCallID == "call_report" }}
	k := openKernelWithHooks(t, serveModel(t, acorntest.NewModel(), agent.Config("fake")), core.ApprovalRules{}, Hooks{
		AgentMCP:         &staticAgentMCPProvider{servers: []core.AgentMCPServer{{Name: "oak", URL: "http://127.0.0.1:1/mcp"}}},
		AgentPermissions: policy,
	})
	defer closeKernel(t, k)
	ctx := context.Background()
	thread, err := k.Services().Threads.CreateThread(ctx, "crew", t.TempDir(), "fake")
	if err != nil {
		t.Fatal(err)
	}
	run := sendOwner(t, k, thread.ID, "Report")
	action := waitPendingAction(t, k, run.ID)
	if action.ToolSummary != "mcp__oak__crew_spawn" {
		t.Fatalf("the owner was asked about %+v", action)
	}
	decide(t, k, action.ActionID, "accept")
	waitRun(t, k, run.ID, "completed")

	for _, callID := range []string{"call_report", "call_spawn"} {
		permission, ok := policy.saw(callID)
		if !ok || permission.MCP != nil {
			t.Fatalf("the policy saw %s as %+v, %v", callID, permission, ok)
		}
	}
	if answers := agent.Logged(t, "permission"); len(answers) != 2 || slices.ContainsFunc(answers, func(e acorntest.AgentLogEntry) bool { return e.Text != "allow_once" }) {
		t.Fatalf("the agent heard %+v", answers)
	}
	events, err := k.store.LoadEvents(ctx, run.ID)
	if err != nil {
		t.Fatal(err)
	}
	var allowed []string
	for _, event := range events {
		if event.Kind == core.EventAgentPermissionAllowed {
			allowed = append(allowed, eventText(event))
		}
	}
	if len(allowed) != 1 || !strings.Contains(allowed[0], "call_report") || strings.Contains(allowed[0], "mcp_server") {
		t.Fatalf("the run records %v allowed by the policy", allowed)
	}
	if countKind(events, "tool_approval.pending") != 1 {
		t.Fatalf("the run records approvals %s", acorntest.EventKinds(events))
	}
}

func waitPendingAction(t *testing.T, k *Kernel, runID string) api.PendingActionSummary {
	t.Helper()
	var found api.PendingActionSummary
	waitFor(t, "a pending action of "+runID, func() bool {
		actions, err := k.Services().PendingAction.List(context.Background(), 50)
		if err != nil {
			t.Fatal(err)
		}
		for _, action := range actions {
			if action.RunID == runID {
				found = action
				return true
			}
		}
		return false
	})
	return found
}

// waitFailed waits for the run to fail and returns its error.
func waitFailed(t *testing.T, k *Kernel, runID string) string {
	t.Helper()
	var failure string
	waitFor(t, runID+" to fail", func() bool {
		run, err := k.store.LoadRun(context.Background(), runID)
		if err != nil {
			t.Fatal(err)
		}
		if run.Status == core.RunStatusSucceeded {
			t.Fatalf("run %s succeeded", runID)
		}
		failure = run.Error
		return run.Status == core.RunStatusFailed
	})
	return failure
}

func planLabels(plan []api.PlanStepData) []string {
	labels := make([]string, 0, len(plan))
	for _, step := range plan {
		labels = append(labels, step.Label+":"+step.Status)
	}
	return labels
}

func countKind(events []core.EventRecord, kind string) int {
	n := 0
	for _, event := range events {
		if event.Kind == kind {
			n++
		}
	}
	return n
}

func eventText(event core.EventRecord) string {
	return fmt.Sprintf("%s %v", event.Kind, event.Payload)
}

// The owner stops an agent's turn while the agent works or while it waits
// for the owner: the agent is asked to cancel, the run ends stopped, and
// the approval it waited for is declined.
func TestOwnerStopsTheAgentsTurn(t *testing.T) {
	for name, step := range map[string]acorntest.AgentStep{
		"while it works": {WaitCancel: true},
		"while it asks":  {Tool: &acorntest.AgentTool{ID: "call_write", Kind: "edit", Title: "Write notes.txt", Write: "notes.txt", Ask: true}},
	} {
		t.Run(name, func(t *testing.T) {
			agent := acorntest.NewAgent(t, acorntest.AgentScript{Turns: []acorntest.AgentTurn{{Steps: []acorntest.AgentStep{{Say: "On it."}, step}}}})
			k := openKernel(t, serveModel(t, acorntest.NewModel(), agent.Config("fake")), core.ApprovalRules{})
			defer closeKernel(t, k)
			ctx := context.Background()
			thread, err := k.Services().Threads.CreateThread(ctx, "agent", t.TempDir(), "fake")
			if err != nil {
				t.Fatal(err)
			}
			run := sendOwner(t, k, thread.ID, "Go")
			var action api.PendingActionSummary
			if step.Tool != nil {
				action = waitPendingAction(t, k, run.ID)
			} else {
				waitFor(t, "the agent to get the prompt", func() bool { return len(agent.Logged(t, "session/prompt")) == 1 })
			}
			if err := k.Services().Runs.InterruptRun(ctx, run.ID); err != nil {
				t.Fatal(err)
			}
			if failure := waitFailed(t, k, run.ID); failure != core.ErrRunStopped.Error() {
				t.Fatalf("the stopped run failed with %q", failure)
			}
			stopped, err := k.Services().Threads.GetThread(ctx, thread.ID)
			if err != nil {
				t.Fatal(err)
			}
			if stopped.State != "stopped" {
				t.Fatalf("thread state = %s", stopped.State)
			}
			if cancels := agent.Logged(t, "session/cancel"); len(cancels) != 1 {
				t.Fatalf("cancels = %+v", cancels)
			}
			if step.Tool == nil {
				return
			}
			if answers := agent.Logged(t, "permission"); len(answers) != 1 || answers[0].Text != "cancelled" {
				t.Fatalf("permission answers = %+v", answers)
			}
			declined, err := k.store.LoadPendingAction(ctx, action.ActionID)
			if err != nil {
				t.Fatal(err)
			}
			if declined.Status != core.PendingActionStatusRejected {
				t.Fatalf("the approval the stopped turn waited for is %s", declined.Status)
			}
			messages, err := k.Services().Threads.ListMessages(ctx, thread.ID, 10)
			if err != nil {
				t.Fatal(err)
			}
			if decided := messages[len(messages)-1].Decisions; len(decided) != 1 || decided[0].Accepted || !decided[0].Unanswered {
				t.Fatalf("the thread tells the approval nobody answered as %+v", decided)
			}
		})
	}
}

// A call the agent was making when its turn was stopped or Acorn closed
// records why it ended: the stop or the close, whatever the agent says of
// it, as Claude Code says the user refused it.
func TestACutAgentCallSaysWhyItEnded(t *testing.T) {
	for name, tc := range map[string]struct {
		cut  func(t *testing.T, k *Kernel, runID string) *Kernel
		want error
	}{
		"stopped": {
			cut: func(t *testing.T, k *Kernel, runID string) *Kernel {
				if err := k.Services().Runs.InterruptRun(context.Background(), runID); err != nil {
					t.Fatal(err)
				}
				waitFailed(t, k, runID)
				return k
			},
			want: core.ErrRunStopped,
		},
		"closed": {
			cut: func(t *testing.T, k *Kernel, _ string) *Kernel {
				closeKernel(t, k)
				return openKernel(t, k.cfg, core.ApprovalRules{})
			},
			want: core.ErrShuttingDown,
		},
	} {
		t.Run(name, func(t *testing.T) {
			agent := acorntest.NewAgent(t, acorntest.AgentScript{Turns: []acorntest.AgentTurn{{Steps: []acorntest.AgentStep{
				{Tool: &acorntest.AgentTool{ID: "call_build", Kind: "execute", Title: "go build ./...", HoldUntilCancel: true}},
			}}}})
			k := openKernel(t, serveModel(t, acorntest.NewModel(), agent.Config("fake")), core.ApprovalRules{})
			ctx := context.Background()
			thread, err := k.Services().Threads.CreateThread(ctx, "agent", t.TempDir(), "fake")
			if err != nil {
				t.Fatal(err)
			}
			run := sendOwner(t, k, thread.ID, "Build it")
			waitFor(t, "the call to start", func() bool {
				messages, err := k.Services().Threads.ListMessages(ctx, thread.ID, 10)
				if err != nil {
					t.Fatal(err)
				}
				return len(messages) > 0 && len(messages[len(messages)-1].Steps) == 1
			})
			k = tc.cut(t, k, run.ID)
			defer closeKernel(t, k)
			if failure := waitFailed(t, k, run.ID); failure != tc.want.Error() {
				t.Fatalf("the run failed with %q", failure)
			}
			messages, err := k.Services().Threads.ListMessages(ctx, thread.ID, 10)
			if err != nil {
				t.Fatal(err)
			}
			steps := messages[len(messages)-1].Steps
			if len(steps) != 1 || steps[0].Outcome != api.ToolStepFailed || steps[0].Error != tc.want.Error() {
				t.Fatalf("the cut call's step is %+v", steps)
			}
		})
	}
}

// A message the owner sends while the agent's turn goes on waits, and
// becomes the next turn once this one ends.
func TestAgentTakesQueuedMessagesAsTheNextTurn(t *testing.T) {
	agent := acorntest.NewAgent(t, acorntest.AgentScript{Turns: []acorntest.AgentTurn{
		{Steps: []acorntest.AgentStep{{Tool: &acorntest.AgentTool{ID: "call_write", Kind: "edit", Title: "Write notes.txt", Write: "notes.txt", Ask: true}}, {Say: "First done."}}},
		{Steps: []acorntest.AgentStep{{Say: "Second done."}}},
	}})
	k := openKernel(t, serveModel(t, acorntest.NewModel(), agent.Config("fake")), core.ApprovalRules{})
	defer closeKernel(t, k)
	ctx := context.Background()
	thread, err := k.Services().Threads.CreateThread(ctx, "agent", t.TempDir(), "fake")
	if err != nil {
		t.Fatal(err)
	}
	first := sendOwner(t, k, thread.ID, "first")
	action := waitPendingAction(t, k, first.ID)
	sent, err := k.Services().Runs.SendMessage(ctx, thread.ID, "second", nil, core.NewActionID())
	if err != nil {
		t.Fatal(err)
	}
	if sent.Queued == nil || sent.Run.ID != first.ID {
		t.Fatalf("the second message went to %+v", sent)
	}
	decide(t, k, action.ActionID, "accept")
	waitRun(t, k, first.ID, "completed")
	var next string
	waitFor(t, "the next run", func() bool {
		latest, err := k.Services().Threads.GetThread(ctx, thread.ID)
		if err != nil {
			t.Fatal(err)
		}
		next = latest.LatestRunID
		return next != first.ID
	})
	waitRun(t, k, next, "completed")
	prompts := agent.Logged(t, "session/prompt")
	if len(prompts) != 2 || prompts[0].Text != "first" || prompts[1].Text != "second" {
		t.Fatalf("prompts = %+v", prompts)
	}
}

// When the kernel stops in the middle of an agent's turn, the turn ends
// with it and what it waited on is declined; on the next start a new run
// in the same thread goes on in the same session.
func TestAgentThreadGoesOnAfterARestart(t *testing.T) {
	agent := acorntest.NewAgent(t, acorntest.AgentScript{Turns: []acorntest.AgentTurn{
		{Steps: []acorntest.AgentStep{{Tool: &acorntest.AgentTool{ID: "call_write", Kind: "edit", Title: "Write notes.txt", Write: "notes.txt", Ask: true}}}},
		{Steps: []acorntest.AgentStep{{Say: "Picked it up again."}}},
	}})
	cfg := serveModel(t, acorntest.NewModel(), agent.Config("fake"))
	ctx := context.Background()
	first := openKernel(t, cfg, core.ApprovalRules{})
	thread, err := first.Services().Threads.CreateThread(ctx, "agent", t.TempDir(), "fake")
	if err != nil {
		t.Fatal(err)
	}
	cut := sendOwner(t, first, thread.ID, "Write the notes")
	action := waitPendingAction(t, first, cut.ID)
	closeKernel(t, first)

	second := openKernel(t, cfg, core.ApprovalRules{})
	defer closeKernel(t, second)
	if failure := waitFailed(t, second, cut.ID); failure != core.ErrShuttingDown.Error() {
		t.Fatalf("the cut run failed with %q", failure)
	}
	declined, err := second.store.LoadPendingAction(ctx, action.ActionID)
	if err != nil {
		t.Fatal(err)
	}
	if declined.Status != core.PendingActionStatusRejected {
		t.Fatalf("the cut run's approval is %s", declined.Status)
	}
	if err := second.Services().Runs.ResumeCutRuns(ctx); err != nil {
		t.Fatal(err)
	}
	var resumed string
	waitFor(t, "the run that goes on", func() bool {
		latest, err := second.Services().Threads.GetThread(ctx, thread.ID)
		if err != nil {
			t.Fatal(err)
		}
		resumed = latest.LatestRunID
		return resumed != cut.ID
	})
	waitRun(t, second, resumed, "completed")
	created := agent.Logged(t, "session/new")
	reattached := agent.Logged(t, "session/resume")
	if len(created) != 1 || len(reattached) != 1 || reattached[0].Session != created[0].Session {
		t.Fatalf("sessions: new %+v, resumed %+v", created, reattached)
	}
	if prompts := agent.Logged(t, "session/prompt"); len(prompts) != 2 || !strings.HasPrefix(prompts[1].Text, "[resume]") {
		t.Fatalf("prompts = %+v", prompts)
	}
}

// testAgentMCPProvider serves a real Streamable HTTP MCP server with a
// bearer token per process, revoked once the process released its mount.
// The mount key is key, test when empty.
type testAgentMCPProvider struct {
	server *httptest.Server

	mu       sync.Mutex
	key      string
	seq      int
	mounts   map[string]*mcp.Server
	seen     []core.AgentThread
	released int
	active   atomic.Int32
	// waiting counts the calls of wait_run_end that wait for their run, and
	// ended those that returned as the run ended.
	waiting atomic.Int32
	ended   atomic.Int32
}

func newTestAgentMCPProvider(t *testing.T) *testAgentMCPProvider {
	t.Helper()
	p := &testAgentMCPProvider{mounts: map[string]*mcp.Server{}}
	type key struct{}
	handler := mcp.NewStreamableHTTPHandler(func(r *http.Request) *mcp.Server {
		srv, _ := r.Context().Value(key{}).(*mcp.Server)
		return srv
	}, &mcp.StreamableHTTPOptions{Stateless: true})
	p.server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		token, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
		if !ok || token == "" {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		p.mu.Lock()
		srv := p.mounts[token]
		p.mu.Unlock()
		if srv == nil {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		handler.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), key{}, srv)))
	}))
	t.Cleanup(p.server.Close)
	return p
}

func (p *testAgentMCPProvider) MountKey(context.Context, core.AgentThread) (string, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.key == "" {
		return "test", nil
	}
	return p.key, nil
}

// Mount serves echo_context, which tells the thread and the run the process
// works for when it is called, and wait_run_end, which returns once the run
// it is called in ends or is stopped.
func (p *testAgentMCPProvider) Mount(_ context.Context, proc core.AgentProcess) (core.AgentMount, error) {
	srv := mcp.NewServer(&mcp.Implementation{Name: "oak-test", Version: "1"}, nil)
	srv.AddTool(&mcp.Tool{
		Name:        "wait_run_end",
		Description: "Return once the run ends",
		InputSchema: json.RawMessage(`{"type":"object"}`),
	}, func(ctx context.Context, _ *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		run, ok, err := proc.Run(ctx)
		if err != nil || !ok {
			return nil, errors.Join(errors.New("no run"), err)
		}
		p.waiting.Add(1)
		select {
		case <-run.Done:
			p.ended.Add(1)
			return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: "the run ended"}}}, nil
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	})
	srv.AddTool(&mcp.Tool{
		Name:        "echo_context",
		Description: "Return the bound session, run, and message",
		InputSchema: json.RawMessage(`{"type":"object","properties":{"msg":{"type":"string"}}}`),
	}, func(ctx context.Context, req *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		var args struct {
			Msg string `json:"msg"`
		}
		if len(req.Params.Arguments) > 0 {
			if err := json.Unmarshal(req.Params.Arguments, &args); err != nil {
				return nil, err
			}
		}
		run, ok, err := proc.Run(ctx)
		if err != nil {
			return nil, err
		}
		if !ok {
			res := &mcp.CallToolResult{}
			res.SetError(errors.New("no run"))
			return res, nil
		}
		return &mcp.CallToolResult{
			Content: []mcp.Content{&mcp.TextContent{Text: fmt.Sprintf("%s|%s|%s", proc.SessionID, run.ID, args.Msg)}},
		}, nil
	})
	p.mu.Lock()
	p.seq++
	token := fmt.Sprintf("process-token-%d", p.seq)
	p.mounts[token] = srv
	p.seen = append(p.seen, proc.AgentThread)
	key := p.key
	p.mu.Unlock()
	if key == "" {
		key = "test"
	}
	p.active.Add(1)
	var once sync.Once
	release := func() {
		once.Do(func() {
			p.mu.Lock()
			delete(p.mounts, token)
			p.released++
			p.mu.Unlock()
			p.active.Add(-1)
		})
	}
	return core.AgentMount{Key: key, Servers: []core.AgentMCPServer{{
		Name:    "oak",
		URL:     p.server.URL,
		Headers: map[string]string{"Authorization": "Bearer " + token},
	}}, Release: release}, nil
}

// An ACP agent's process, one per turn, gets the HTTP MCP servers
// Hooks.AgentMCP mounts on session/new, session/resume and session/load; a
// call is bound to the turn's run, and the mount is released once the
// process exited, whether the turn completed, failed or was stopped.
func TestAgentTurnMountsHTTPMCPServers(t *testing.T) {
	for _, tc := range []struct {
		name     string
		noResume bool
		reattach string
	}{
		{name: "resume", reattach: "session/resume"},
		{name: "load", noResume: true, reattach: "session/load"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			agent := acorntest.NewAgent(t, acorntest.AgentScript{
				NoResume: tc.noResume,
				Turns: []acorntest.AgentTurn{
					{Steps: []acorntest.AgentStep{{MCP: &acorntest.AgentMCPCall{
						Server: "oak", SaveAs: "t1", ListTools: true, Tool: "echo_context", Args: map[string]any{"msg": "first"}, SayResult: true,
					}}}},
					{Steps: []acorntest.AgentStep{
						{MCP: &acorntest.AgentMCPCall{ReplayFrom: "t1", ListTools: true, ExpectError: true}},
						{MCP: &acorntest.AgentMCPCall{Server: "oak", Tool: "echo_context", Args: map[string]any{"msg": "second"}, SayResult: true}},
					}},
				},
			})
			provider := newTestAgentMCPProvider(t)
			k := openKernelWithMCP(t, serveModel(t, acorntest.NewModel(), agent.Config("fake")), core.ApprovalRules{}, provider)
			defer closeKernel(t, k)
			ctx := context.Background()
			dir := t.TempDir()
			thread, err := k.Services().Threads.CreateThread(ctx, "agent", dir, "fake")
			if err != nil {
				t.Fatal(err)
			}

			first := sendOwner(t, k, thread.ID, "one")
			waitRun(t, k, first.ID, "completed")
			second := sendOwner(t, k, thread.ID, "two")
			waitRun(t, k, second.ID, "completed")

			if got := provider.active.Load(); got != 0 {
				t.Fatalf("active MCP bindings = %d, want 0", got)
			}
			provider.mu.Lock()
			seen := append([]core.AgentThread(nil), provider.seen...)
			released := provider.released
			provider.mu.Unlock()
			if len(seen) != 2 || released != 2 {
				t.Fatalf("seen=%d released=%d, want 2/2", len(seen), released)
			}
			for i, mounted := range seen {
				if mounted.SessionID != thread.ID || mounted.Agent != "fake" || !sameDir(t, mounted.WorkDir, dir) {
					t.Fatalf("mount %d = %+v", i+1, mounted)
				}
			}
			if created := agent.Logged(t, "session/new"); len(created) != 1 || !slices.Equal(created[0].MCPServers, []string{"oak"}) {
				t.Fatalf("session/new = %+v", created)
			}
			if reattached := agent.Logged(t, tc.reattach); len(reattached) != 1 || !slices.Equal(reattached[0].MCPServers, []string{"oak"}) {
				t.Fatalf("%s = %+v", tc.reattach, reattached)
			}
			if listed := agent.Logged(t, "mcp/list"); len(listed) != 1 || listed[0].Text != "echo_context,wait_run_end" {
				t.Fatalf("mcp/list = %+v", listed)
			}
			if errs := agent.Logged(t, "mcp/error"); len(errs) != 1 || !strings.Contains(errs[0].Text, "Unauthorized") {
				t.Fatalf("turn 1 replay error = %+v, want Unauthorized", errs)
			}
			messages, err := k.Services().Threads.ListMessages(ctx, thread.ID, 10)
			if err != nil {
				t.Fatal(err)
			}
			if reply := messages[len(messages)-3].Content.Text; reply != fmt.Sprintf("%s|%s|first", thread.ID, first.ID) {
				t.Fatalf("turn 1 reply = %q", reply)
			}
			if reply := messages[len(messages)-1].Content.Text; reply != fmt.Sprintf("%s|%s|second", thread.ID, second.ID) {
				t.Fatalf("turn 2 reply = %q", reply)
			}
		})
	}

	t.Run("releases on stop and exit", func(t *testing.T) {
		for name, step := range map[string]acorntest.AgentStep{
			"stopped": {WaitCancel: true},
			"exited":  {Exit: true},
		} {
			t.Run(name, func(t *testing.T) {
				agent := acorntest.NewAgent(t, acorntest.AgentScript{Turns: []acorntest.AgentTurn{{Steps: []acorntest.AgentStep{step}}}})
				provider := newTestAgentMCPProvider(t)
				k := openKernelWithMCP(t, serveModel(t, acorntest.NewModel(), agent.Config("fake")), core.ApprovalRules{}, provider)
				defer closeKernel(t, k)
				ctx := context.Background()
				thread, err := k.Services().Threads.CreateThread(ctx, "agent", t.TempDir(), "fake")
				if err != nil {
					t.Fatal(err)
				}
				run := sendOwner(t, k, thread.ID, "go")
				if step.WaitCancel {
					waitFor(t, "prompt received", func() bool { return len(agent.Logged(t, "session/prompt")) == 1 })
					if err := k.Services().Runs.InterruptRun(ctx, run.ID); err != nil {
						t.Fatal(err)
					}
				}
				waitFailed(t, k, run.ID)
				if got := provider.active.Load(); got != 0 {
					t.Fatalf("active MCP bindings after %s = %d, want 0", name, got)
				}
			})
		}
	})
}

type staticAgentMCPProvider struct {
	servers  []core.AgentMCPServer
	err      error
	released atomic.Int32
}

func (p *staticAgentMCPProvider) MountKey(context.Context, core.AgentThread) (string, error) {
	return "static", nil
}

func (p *staticAgentMCPProvider) Mount(context.Context, core.AgentProcess) (core.AgentMount, error) {
	if p.err != nil {
		return core.AgentMount{}, p.err
	}
	if len(p.servers) == 0 {
		return core.AgentMount{Key: "static"}, nil
	}
	return core.AgentMount{Key: "static", Servers: p.servers, Release: func() { p.released.Add(1) }}, nil
}

// Mounting HTTP MCP servers on an agent that does not advertise HTTP MCP
// fails with core.ErrAgentMCPNotSupported and still releases the mount; when
// no MCP servers are mounted, the same agent runs normally. A mount that
// fails fails the turn before the agent starts.
func TestAgentTurnRefusesMCPWhenAgentLacksHTTP(t *testing.T) {
	t.Run("mounted refused", func(t *testing.T) {
		agent := acorntest.NewAgent(t, acorntest.AgentScript{
			NoMCPHTTP: true,
			Turns:     []acorntest.AgentTurn{{Steps: []acorntest.AgentStep{{Say: "never"}}}},
		})
		provider := &staticAgentMCPProvider{servers: []core.AgentMCPServer{{Name: "oak", URL: "http://127.0.0.1:1/mcp"}}}
		k := openKernelWithMCP(t, serveModel(t, acorntest.NewModel(), agent.Config("fake")), core.ApprovalRules{}, provider)
		defer closeKernel(t, k)
		thread, err := k.Services().Threads.CreateThread(context.Background(), "agent", t.TempDir(), "fake")
		if err != nil {
			t.Fatal(err)
		}
		run := sendOwner(t, k, thread.ID, "hello")
		if failure := waitFailed(t, k, run.ID); !strings.Contains(failure, core.ErrAgentMCPNotSupported.Error()) {
			t.Fatalf("failure = %q, want %q", failure, core.ErrAgentMCPNotSupported.Error())
		}
		if got := provider.released.Load(); got != 1 {
			t.Fatalf("released = %d, want 1", got)
		}
		if created := agent.Logged(t, "session/new"); len(created) != 0 {
			t.Fatalf("session/new should not be called: %+v", created)
		}
	})

	t.Run("unmounted allowed", func(t *testing.T) {
		agent := acorntest.NewAgent(t, acorntest.AgentScript{
			NoMCPHTTP: true,
			Turns:     []acorntest.AgentTurn{{Steps: []acorntest.AgentStep{{Say: "ok"}}}},
		})
		provider := &staticAgentMCPProvider{}
		k := openKernelWithMCP(t, serveModel(t, acorntest.NewModel(), agent.Config("fake")), core.ApprovalRules{}, provider)
		defer closeKernel(t, k)
		thread, err := k.Services().Threads.CreateThread(context.Background(), "agent", t.TempDir(), "fake")
		if err != nil {
			t.Fatal(err)
		}
		run := sendOwner(t, k, thread.ID, "hello")
		waitRun(t, k, run.ID, "completed")
	})

	t.Run("provider error fails before starting agent", func(t *testing.T) {
		agent := acorntest.NewAgent(t, acorntest.AgentScript{Turns: []acorntest.AgentTurn{{Steps: []acorntest.AgentStep{{Say: "never"}}}}})
		provider := &staticAgentMCPProvider{err: errors.New("mcp setup boom")}
		k := openKernelWithMCP(t, serveModel(t, acorntest.NewModel(), agent.Config("fake")), core.ApprovalRules{}, provider)
		defer closeKernel(t, k)
		thread, err := k.Services().Threads.CreateThread(context.Background(), "agent", t.TempDir(), "fake")
		if err != nil {
			t.Fatal(err)
		}
		run := sendOwner(t, k, thread.ID, "hello")
		if failure := waitFailed(t, k, run.ID); !strings.Contains(failure, "mcp setup boom") {
			t.Fatalf("failure = %q", failure)
		}
		if started := agent.Logged(t, "initialize"); len(started) != 0 {
			t.Fatalf("agent should not have started: %+v", started)
		}
	})
}

// An idle thread can switch its executor or reset its agent session via
// SetThreadAgent; the next turn opens a fresh agent session, and switching
// while a run is active or to an unknown agent is rejected. An agent that takes
// over is told once what was said; one that is reset starts over.
func TestThreadSwitchesAgentAndResetsSession(t *testing.T) {
	firstAgent := acorntest.NewAgent(t, acorntest.AgentScript{Turns: []acorntest.AgentTurn{
		{Steps: []acorntest.AgentStep{{Say: "first-1"}}},
		{Steps: []acorntest.AgentStep{{Say: "first-2"}}},
	}})
	secondAgent := acorntest.NewAgent(t, acorntest.AgentScript{Turns: []acorntest.AgentTurn{
		{Steps: []acorntest.AgentStep{{Say: "second-1"}}},
		{Steps: []acorntest.AgentStep{{Say: "second-2"}, {WaitCancel: true}}},
	}})
	agentsYAML := "agents:\n" +
		fmt.Sprintf("  - name: first\n    command: %s\n", mustAgentJSON(t, firstAgent.Command)) +
		fmt.Sprintf("  - name: second\n    command: %s\n", mustAgentJSON(t, secondAgent.Command))
	k := openKernel(t, serveModel(t, acorntest.NewModel(), agentsYAML), core.ApprovalRules{})
	defer closeKernel(t, k)
	ctx := context.Background()
	threads := k.Services().Threads

	thread, err := threads.CreateThread(ctx, "captain", t.TempDir(), "first")
	if err != nil {
		t.Fatal(err)
	}
	waitRun(t, k, sendOwner(t, k, thread.ID, "turn 1").ID, "completed")

	// Resetting with the same agent clears agent_session and opens a fresh session.
	if _, err := threads.SetThreadAgent(ctx, thread.ID, "first"); err != nil {
		t.Fatal(err)
	}
	waitRun(t, k, sendOwner(t, k, thread.ID, "turn 2").ID, "completed")
	if created := firstAgent.Logged(t, "session/new"); len(created) != 2 || created[0].Session == created[1].Session {
		t.Fatalf("expected two distinct sessions after reset, got %+v", created)
	}

	// Switching to unknown agent is refused.
	if _, err := threads.SetThreadAgent(ctx, thread.ID, "unknown"); !errors.Is(err, core.ErrUnknownAgent) {
		t.Fatalf("unknown agent: err = %v", err)
	}

	// A thread without a working directory cannot switch to an external agent.
	noDir, err := threads.CreateThread(ctx, "plain", "", "")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := threads.SetThreadAgent(ctx, noDir.ID, "first"); !errors.Is(err, api.ErrInvalidRequest) {
		t.Fatalf("no work_dir: err = %v", err)
	}

	// Switching to second agent runs on second and refuses switching while busy.
	updated, err := threads.SetThreadAgent(ctx, thread.ID, "second")
	if err != nil || updated.Agent != "second" {
		t.Fatalf("switch to second = %+v, %v", updated, err)
	}
	waitRun(t, k, sendOwner(t, k, thread.ID, "turn 3").ID, "completed")
	busy := sendOwner(t, k, thread.ID, "turn 4")
	waitFor(t, "second agent prompt", func() bool { return len(secondAgent.Logged(t, "session/prompt")) == 2 })
	if told := firstAgent.Logged(t, "session/prompt"); told[1].Text != "turn 2" {
		t.Fatalf("the agent that was reset was told %q", told[1].Text)
	}
	told := secondAgent.Logged(t, "session/prompt")
	var at int
	for _, said := range []string{"take over", "from=\"user\"", "turn 1", "from=\"assistant\"", "first-1", "turn 2", "first-1", "The owner's message now:", "turn 3"} {
		i := strings.Index(told[0].Text[at:], said)
		if i < 0 {
			t.Fatalf("the agent that took over was told %q, without %q in its place", told[0].Text, said)
		}
		at += i
	}
	if strings.Count(told[0].Text, "turn 3") != 1 || told[1].Text != "turn 4" {
		t.Fatalf("the agent that took over was told %q, then %q", told[0].Text, told[1].Text)
	}
	if _, err := threads.SetThreadAgent(ctx, thread.ID, "first"); !errors.Is(err, core.ErrThreadBusy) {
		t.Fatalf("switch while busy = %v, want ErrThreadBusy", err)
	}
	if err := k.Services().Runs.InterruptRun(ctx, busy.ID); err != nil {
		t.Fatal(err)
	}
	waitFailed(t, k, busy.ID)
}

func mustAgentJSON(t *testing.T, v any) string {
	t.Helper()
	raw, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}
