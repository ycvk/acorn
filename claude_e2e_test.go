package acorn

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/ycvk/acorn/acorntest"
	"github.com/ycvk/acorn/api"
	"github.com/ycvk/acorn/core"
)

// openClaude opens a kernel whose agent claude is the scripted Claude Code,
// with the agent hooks of hooks, and a thread run by it in a directory of
// its own.
func openClaude(t *testing.T, claude *acorntest.Claude, hooks Hooks) (k *Kernel, threadID, dir string) {
	t.Helper()
	k = openKernelWithHooks(t, serveModel(t, acorntest.NewModel(), claude.Config("claude")), core.ApprovalRules{}, hooks)
	dir = t.TempDir()
	thread, err := k.Services().Threads.CreateThread(context.Background(), "claude", dir, "claude")
	if err != nil {
		t.Fatal(err)
	}
	return k, thread.ID, dir
}

// runEventsOf lists the kinds of the events a run recorded.
func runEventsOf(t *testing.T, k *Kernel, runID string) []core.EventRecord {
	t.Helper()
	events, err := k.store.LoadEvents(context.Background(), runID)
	if err != nil {
		t.Fatal(err)
	}
	return events
}

// eventJSON is an event's payload as JSON.
func eventJSON(t *testing.T, event core.EventRecord) string {
	t.Helper()
	body, err := json.Marshal(event.Payload)
	if err != nil {
		t.Fatal(err)
	}
	return string(body)
}

// pids lists the processes that logged the entries, in order.
func pids(entries []acorntest.ClaudeLogEntry) []int {
	var found []int
	for _, entry := range entries {
		if !slices.Contains(found, entry.PID) {
			found = append(found, entry.PID)
		}
	}
	return found
}

// hasArgs reports whether args holds want in a row.
func hasArgs(args []string, want ...string) bool {
	for i := range args {
		if i+len(want) <= len(args) && slices.Equal(args[i:i+len(want)], want) {
			return true
		}
	}
	return false
}

// Claude Code runs the thread's turns in one process that lives on between
// them: it starts with the stream-json protocol, permission requests sent to
// the kernel, an explicit permission mode and session state reports, without
// the variables of a Claude Code session the kernel runs in. Its reply,
// thinking, calls and todo list become the run's, the session it opens is
// recorded once it answers, and the next turn is written into the same
// process.
func TestClaudeCodeRunsTheThreadsTurnsInOneProcess(t *testing.T) {
	t.Setenv("CLAUDECODE", "1")
	t.Setenv("CLAUDE_CODE_ENTRYPOINT", "cli")
	claude := acorntest.NewClaude(t, acorntest.ClaudeScript{
		Env: []string{"CLAUDECODE", "CLAUDE_CODE_ENTRYPOINT", "CLAUDE_CODE_SDK_READS_SESSION_STATE"},
		Turns: []acorntest.ClaudeTurn{
			{Steps: []acorntest.ClaudeStep{
				{Think: "Look first, then write."},
				{Todos: []acorntest.ClaudeTodo{{Content: "Read the readme", Status: "completed"}, {Content: "Write  hello.txt", Status: "in_progress"}}},
				{Say: "Looking at the readme."},
				{Tool: &acorntest.ClaudeTool{ID: "call_read", Name: "Read", Input: map[string]any{"file_path": "README.md"}, Output: "# scratch"}},
				{Tool: &acorntest.ClaudeTool{ID: "call_write", Name: "Write", Input: map[string]any{"file_path": "hello.txt", "content": "hi"}, Output: "hi", Write: "hello.txt"}},
				{Say: "Done: hello.txt says hi."},
			}},
			{Steps: []acorntest.ClaudeStep{{Say: "Second turn."}}},
		},
	})
	k, threadID, dir := openClaude(t, claude, Hooks{})
	defer closeKernel(t, k)
	ctx := context.Background()

	first := sendOwner(t, k, threadID, "Make hello.txt say hi")
	waitRun(t, k, first.ID, "completed")
	if body, err := os.ReadFile(filepath.Join(dir, "hello.txt")); err != nil || string(body) != "hi" {
		t.Fatalf("hello.txt = %q, %v", body, err)
	}
	messages, err := k.Services().Threads.ListMessages(ctx, threadID, 10)
	if err != nil {
		t.Fatal(err)
	}
	reply := messages[len(messages)-1]
	if reply.Role != "assistant" || reply.Content.Text != "Done: hello.txt says hi." {
		t.Fatalf("reply = %s %q", reply.Role, reply.Content.Text)
	}
	want := []api.ToolStep{
		{CallID: "call_read", ToolName: "read", Summary: "README.md", Outcome: api.ToolStepSucceeded},
		{CallID: "call_write", ToolName: "edit", Summary: "hello.txt", Outcome: api.ToolStepSucceeded},
	}
	if !slices.Equal(reply.Steps, want) {
		t.Fatalf("steps = %+v, want %+v", reply.Steps, want)
	}
	if labels := planLabels(reply.Plan); !slices.Equal(labels, []string{"Read the readme:done", "Write hello.txt:done"}) {
		t.Fatalf("plan = %v", labels)
	}
	events := runEventsOf(t, k, first.ID)
	for kind, n := range map[string]int{core.EventAgentProcessStarted: 1, core.EventAgentPrompted: 1, core.EventAgentUsage: 1} {
		if got := countKind(events, kind); got != n {
			t.Fatalf("the first run records %d %s: %s", got, kind, acorntest.EventKinds(events))
		}
	}
	if deltas := countKind(events, "assistant.delta"); deltas < 6 {
		t.Fatalf("the reply and thinking streamed in %d deltas", deltas)
	}
	thread, err := k.store.LoadSession(ctx, threadID)
	if err != nil {
		t.Fatal(err)
	}
	said := claude.Logged(t, "message")
	if len(said) != 1 || thread.AgentSession == "" || said[0].Session != thread.AgentSession {
		t.Fatalf("the thread records session %q, Claude Code answered %+v", thread.AgentSession, said)
	}

	second := sendOwner(t, k, threadID, "Once more")
	waitRun(t, k, second.ID, "completed")
	said = claude.Logged(t, "message")
	if len(said) != 2 || said[1].Text != "Once more" || said[1].Session != thread.AgentSession || said[1].PID != said[0].PID {
		t.Fatalf("messages = %+v", said)
	}
	events = runEventsOf(t, k, second.ID)
	if countKind(events, core.EventAgentProcessStarted) != 0 || countKind(events, core.EventAgentPrompted) != 1 {
		t.Fatalf("the second run records %s", acorntest.EventKinds(events))
	}
	started := claude.Logged(t, "start")
	if len(started) != 1 || !sameDir(t, started[0].Cwd, dir) {
		t.Fatalf("Claude Code started %+v, want once in %s", started, dir)
	}
	args := started[0].Args
	for _, want := range [][]string{
		{"-p", "--input-format", "stream-json", "--output-format", "stream-json", "--verbose", "--include-partial-messages"},
		{"--permission-prompt-tool", "stdio"},
		{"--permission-mode", "default"},
	} {
		if !hasArgs(args, want...) {
			t.Fatalf("Claude Code started with %q, without %q", args, want)
		}
	}
	if slices.Contains(args, "--resume") {
		t.Fatalf("a new thread's Claude Code resumed: %q", args)
	}
	for _, entry := range claude.Logged(t, "env") {
		name, value, _ := strings.Cut(entry.Text, "=")
		if wantPresent := name == "CLAUDE_CODE_SDK_READS_SESSION_STATE"; entry.Present != wantPresent || wantPresent && value != "1" {
			t.Fatalf("Claude Code has %s: %v", entry.Text, entry.Present)
		}
	}
}

// A thread whose process is gone resumes its session in a new one: after
// the kernel restarts, and after the process is killed between turns. The
// session stays the thread's.
func TestClaudeCodeResumesTheThreadsSessionInANewProcess(t *testing.T) {
	claude := acorntest.NewClaude(t, acorntest.ClaudeScript{Turns: []acorntest.ClaudeTurn{
		{Steps: []acorntest.ClaudeStep{{Say: "one"}}},
		{Steps: []acorntest.ClaudeStep{{Say: "two"}}},
		{Steps: []acorntest.ClaudeStep{{Say: "three"}}},
	}})
	cfg := serveModel(t, acorntest.NewModel(), claude.Config("claude"))
	k := openKernel(t, cfg, core.ApprovalRules{})
	ctx := context.Background()
	thread, err := k.Services().Threads.CreateThread(ctx, "claude", t.TempDir(), "claude")
	if err != nil {
		t.Fatal(err)
	}
	waitRun(t, k, sendOwner(t, k, thread.ID, "one").ID, "completed")
	closeKernel(t, k)

	k = openKernel(t, cfg, core.ApprovalRules{})
	defer closeKernel(t, k)
	second := sendOwner(t, k, thread.ID, "two")
	waitRun(t, k, second.ID, "completed")
	started := claude.Logged(t, "start")
	if len(started) != 2 {
		t.Fatalf("Claude Code started %+v", started)
	}
	session := claude.Logged(t, "message")[0].Session
	if !hasArgs(started[1].Args, "--resume", session) {
		t.Fatalf("after a restart Claude Code started with %q, want it to resume %s", started[1].Args, session)
	}
	if events := runEventsOf(t, k, second.ID); countKind(events, core.EventAgentProcessStarted) != 1 || !strings.Contains(eventJSON(t, events[slices.IndexFunc(events, func(e core.EventRecord) bool { return e.Kind == core.EventAgentProcessStarted })]), `"resumed":true`) {
		t.Fatalf("the run after the restart records %s", acorntest.EventKinds(events))
	}

	if err := syscall.Kill(-started[1].PID, syscall.SIGKILL); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "the killed process to be gone", func() bool { return syscall.Kill(started[1].PID, 0) != nil })
	third := sendOwner(t, k, thread.ID, "three")
	waitRun(t, k, third.ID, "completed")
	started = claude.Logged(t, "start")
	said := claude.Logged(t, "message")
	if len(started) != 3 || !hasArgs(started[2].Args, "--resume", session) || len(said) != 3 || said[2].Session != session {
		t.Fatalf("after the kill Claude Code started %+v and was told %+v", started, said)
	}
	loaded, err := k.store.LoadSession(ctx, thread.ID)
	if err != nil || loaded.AgentSession != session {
		t.Fatalf("the thread's session = %q, %v; want %s", loaded.AgentSession, err, session)
	}
}

// A call Claude Code asks about becomes the owner's approval, with the
// change a write would make: approved, Claude Code is allowed the call with
// its input; declined, it is refused.
func TestClaudeCodeAsksTheOwner(t *testing.T) {
	for _, decision := range []string{"accept", "decline"} {
		t.Run(decision, func(t *testing.T) {
			claude := acorntest.NewClaude(t, acorntest.ClaudeScript{Turns: []acorntest.ClaudeTurn{{Steps: []acorntest.ClaudeStep{
				{Tool: &acorntest.ClaudeTool{ID: "call_write", Name: "Write", Input: map[string]any{"file_path": "notes.txt", "content": "noted"}, Output: "noted", Write: "notes.txt", Ask: true}},
				{Say: "Over."},
			}}}})
			k, threadID, dir := openClaude(t, claude, Hooks{})
			defer closeKernel(t, k)
			ctx := context.Background()
			run := sendOwner(t, k, threadID, "Take notes")
			action := waitPendingAction(t, k, run.ID)
			if action.Kind != string(core.PendingActionKindToolApproval) || action.ToolName != "edit" || action.ToolSummary != "notes.txt" {
				t.Fatalf("pending action = %+v", action)
			}
			detail, err := k.Services().PendingAction.Get(ctx, action.ActionID)
			if err != nil {
				t.Fatal(err)
			}
			if diffs := detail.Diffs; len(diffs) != 1 || diffs[0].Path != filepath.Join(dir, "notes.txt") || diffs[0].Old != "" || diffs[0].New != "noted" {
				t.Fatalf("the approval's diffs = %+v", diffs)
			}
			decide(t, k, action.ActionID, decision)
			waitRun(t, k, run.ID, "completed")
			_, statErr := os.Stat(filepath.Join(dir, "notes.txt"))
			answers := claude.Logged(t, "permission")
			messages, err := k.Services().Threads.ListMessages(ctx, threadID, 10)
			if err != nil {
				t.Fatal(err)
			}
			steps := messages[len(messages)-1].Steps
			if decision == "accept" {
				if statErr != nil || len(answers) != 1 || answers[0].Text != "Write:allow" || steps[0].Outcome != api.ToolStepSucceeded {
					t.Fatalf("accepted: file %v, answers %+v, steps %+v", statErr, answers, steps)
				}
				return
			}
			if !errors.Is(statErr, os.ErrNotExist) || len(answers) != 1 || answers[0].Text != "Write:deny:The owner refused this call." || steps[0].Outcome != api.ToolStepFailed {
				t.Fatalf("declined: file %v, answers %+v, steps %+v", statErr, answers, steps)
			}
		})
	}
}

// The product's policy sees a call to a tool of a server mounted into the
// process as that tool once Claude Code reported the server as the one the
// kernel mounted, connected at the mounted address, and a call it allows
// goes ahead without the owner; the call reaches the tool bound to the run.
// A server Claude Code reports from elsewhere proves nothing, and the owner
// is asked.
func TestAPermissionPolicyAllowsProvenCallsToMountedTools(t *testing.T) {
	for name, tc := range map[string]struct {
		source string
		proven bool
	}{
		"proven":      {proven: true},
		"from a user": {source: "user"},
	} {
		t.Run(name, func(t *testing.T) {
			claude := acorntest.NewClaude(t, acorntest.ClaudeScript{MCPSource: tc.source, MCPPending: 2, Turns: []acorntest.ClaudeTurn{{Steps: []acorntest.ClaudeStep{
				{MCP: &acorntest.ClaudeMCPCall{Tool: "echo_context", Args: map[string]any{"msg": "hi"}, Ask: true, SayResult: true}},
			}}}})
			provider := newTestAgentMCPProvider(t)
			policy := &permissionPolicy{allow: func(p core.AgentPermission) bool {
				return p.MCP != nil && p.MCP.Server == "oak" && p.MCP.Tool == "echo_context"
			}}
			k, threadID, _ := openClaude(t, claude, Hooks{AgentMCP: provider, AgentPermissions: policy})
			defer closeKernel(t, k)
			ctx := context.Background()
			run := sendOwner(t, k, threadID, "Echo")
			if !tc.proven {
				action := waitPendingAction(t, k, run.ID)
				if action.ToolSummary != "oak: echo_context" {
					t.Fatalf("the owner was asked about %+v", action)
				}
				decide(t, k, action.ActionID, "accept")
			}
			waitRun(t, k, run.ID, "completed")
			messages, err := k.Services().Threads.ListMessages(ctx, threadID, 10)
			if err != nil {
				t.Fatal(err)
			}
			if reply := messages[len(messages)-1].Content.Text; reply != threadID+"|"+run.ID+"|hi" {
				t.Fatalf("reply = %q", reply)
			}
			policy.mu.Lock()
			seen := policy.seen
			policy.mu.Unlock()
			if len(seen) != 1 || (seen[0].MCP != nil) != tc.proven {
				t.Fatalf("the policy saw %+v", seen)
			}
			events := runEventsOf(t, k, run.ID)
			if allowed := countKind(events, core.EventAgentPermissionAllowed); allowed != map[bool]int{true: 1, false: 0}[tc.proven] {
				t.Fatalf("the run records %s", acorntest.EventKinds(events))
			}
		})
	}
}

// The servers the product mounts are mounted once per process and released
// once it exits: turns in the same process share the mount, and a thread
// whose mount key changes gets a new process with a new mount.
func TestClaudeCodeMountsTheProductsServersPerProcess(t *testing.T) {
	claude := acorntest.NewClaude(t, acorntest.ClaudeScript{Turns: []acorntest.ClaudeTurn{
		{Steps: []acorntest.ClaudeStep{{MCP: &acorntest.ClaudeMCPCall{Tool: "echo_context", Args: map[string]any{"msg": "one"}, SayResult: true}}}},
		{Steps: []acorntest.ClaudeStep{{MCP: &acorntest.ClaudeMCPCall{Tool: "echo_context", Args: map[string]any{"msg": "two"}, SayResult: true}}}},
		{Steps: []acorntest.ClaudeStep{{MCP: &acorntest.ClaudeMCPCall{Tool: "echo_context", Args: map[string]any{"msg": "three"}, SayResult: true}}}},
	}})
	provider := newTestAgentMCPProvider(t)
	k, threadID, _ := openClaude(t, claude, Hooks{AgentMCP: provider})
	var runs []string
	for _, input := range []string{"one", "two", "three"} {
		if input == "three" {
			provider.mu.Lock()
			provider.key = "captain"
			provider.mu.Unlock()
		}
		run := sendOwner(t, k, threadID, input)
		waitRun(t, k, run.ID, "completed")
		runs = append(runs, run.ID)
	}
	calls := claude.Logged(t, "mcp/call")
	if len(calls) != 3 {
		t.Fatalf("MCP calls = %+v", calls)
	}
	for i, call := range calls {
		if want := threadID + "|" + runs[i] + "|" + []string{"one", "two", "three"}[i]; call.Text != want {
			t.Fatalf("call %d = %q, want %q", i+1, call.Text, want)
		}
	}
	if processes := pids(claude.Logged(t, "message")); len(processes) != 2 || calls[0].PID != calls[1].PID || calls[2].PID == calls[1].PID {
		t.Fatalf("the turns ran in processes %v", processes)
	}
	waitFor(t, "the replaced process's mount to be released", func() bool {
		provider.mu.Lock()
		defer provider.mu.Unlock()
		return provider.released == 1
	})
	provider.mu.Lock()
	mounted := provider.seq
	provider.mu.Unlock()
	if mounted != 2 {
		t.Fatalf("mounted %d times, want 2", mounted)
	}
	closeKernel(t, k)
	if active := provider.active.Load(); active != 0 {
		t.Fatalf("%d mounts left after the kernel closed", active)
	}
}

// Claude Code's questions become the owner's questions with its options,
// one at a time; the answers go back by question, an option picked by its
// label and words of the owner's own as they are. A question the owner
// declines refuses the call.
func TestClaudeCodeAsksTheOwnerItsQuestions(t *testing.T) {
	questions := []acorntest.ClaudeQuestion{
		{Question: "Pick a color", Header: "Color", Options: []string{"Red", "Blue"}},
		{Question: "Pick sizes", Header: "Sizes", Options: []string{"S", "M"}, MultiSelect: true},
	}
	for _, decline := range []bool{false, true} {
		t.Run(map[bool]string{false: "answered", true: "declined"}[decline], func(t *testing.T) {
			claude := acorntest.NewClaude(t, acorntest.ClaudeScript{Turns: []acorntest.ClaudeTurn{{Steps: []acorntest.ClaudeStep{{Questions: questions}, {Say: "Thanks."}}}}})
			k, threadID, _ := openClaude(t, claude, Hooks{})
			defer closeKernel(t, k)
			ctx := context.Background()
			run := sendOwner(t, k, threadID, "Ask me")
			first := waitPendingAction(t, k, run.ID)
			if first.Kind != string(core.PendingActionKindOperatorQuestion) || first.Title != "Color" || first.Body != "Pick a color" || !first.AllowFreeform ||
				len(first.Options) != 2 || first.Options[1].Label != "Blue" {
				t.Fatalf("the first question = %+v", first)
			}
			if decline {
				if _, err := k.Services().PendingAction.Decide(ctx, first.ActionID, api.PendingActionDecisionInput{Decision: "decline"}); err != nil {
					t.Fatal(err)
				}
				waitRun(t, k, run.ID, "completed")
				if answers := claude.Logged(t, "permission"); len(answers) != 1 || answers[0].Text != "AskUserQuestion:deny:The owner declined to answer." {
					t.Fatalf("Claude Code heard %+v", answers)
				}
				return
			}
			if _, err := k.Services().PendingAction.Decide(ctx, first.ActionID, api.PendingActionDecisionInput{Decision: "answer", SelectedOptionID: first.Options[1].ID}); err != nil {
				t.Fatal(err)
			}
			var second api.PendingActionSummary
			waitFor(t, "the second question", func() bool {
				second = waitPendingAction(t, k, run.ID)
				return second.ActionID != first.ActionID
			})
			if second.Body != "Pick sizes" {
				t.Fatalf("the second question = %+v", second)
			}
			if _, err := k.Services().PendingAction.Decide(ctx, second.ActionID, api.PendingActionDecisionInput{Decision: "answer", Answer: "S, M"}); err != nil {
				t.Fatal(err)
			}
			waitRun(t, k, run.ID, "completed")
			answers := claude.Logged(t, "permission")
			if len(answers) != 1 || answers[0].Text != "AskUserQuestion:allow" || answers[0].Answers["Pick a color"] != "Blue" || answers[0].Answers["Pick sizes"] != "S, M" {
				t.Fatalf("Claude Code heard %+v", answers)
			}
		})
	}
}

// Claude Code's plan becomes an approval that shows the whole plan, and an
// edit it asks about shows the change it makes to the file.
func TestClaudeCodeShowsItsPlanAndEditsForApproval(t *testing.T) {
	plan := "# Plan\n1. Change the readme's first line.\n2. Check it."
	claude := acorntest.NewClaude(t, acorntest.ClaudeScript{Turns: []acorntest.ClaudeTurn{{Steps: []acorntest.ClaudeStep{
		{Plan: plan},
		{Tool: &acorntest.ClaudeTool{ID: "call_edit", Name: "Edit", Input: map[string]any{"file_path": "README.md", "old_string": "old line", "new_string": "new line"}, Output: "edited", Ask: true}},
	}}}})
	k, threadID, dir := openClaude(t, claude, Hooks{})
	defer closeKernel(t, k)
	ctx := context.Background()
	if err := os.WriteFile(filepath.Join(dir, "README.md"), []byte("# Readme\nold line\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	run := sendOwner(t, k, threadID, "Plan, then change the readme")
	approval := waitPendingAction(t, k, run.ID)
	detail, err := k.Services().PendingAction.Get(ctx, approval.ActionID)
	if err != nil {
		t.Fatal(err)
	}
	if approval.ToolName != "switch_mode" || detail.ToolDetail != plan {
		t.Fatalf("the plan's approval = %+v, detail %q", approval, detail.ToolDetail)
	}
	decide(t, k, approval.ActionID, "accept")
	var edit api.PendingActionSummary
	waitFor(t, "the edit's approval", func() bool {
		edit = waitPendingAction(t, k, run.ID)
		return edit.ActionID != approval.ActionID
	})
	detail, err = k.Services().PendingAction.Get(ctx, edit.ActionID)
	if err != nil {
		t.Fatal(err)
	}
	if diffs := detail.Diffs; edit.ToolName != "edit" || len(diffs) != 1 || diffs[0].Old != "# Readme\nold line\n" || diffs[0].New != "# Readme\nnew line\n" {
		t.Fatalf("the edit's approval = %+v, diffs %+v", edit, detail.Diffs)
	}
	decide(t, k, edit.ActionID, "decline")
	waitRun(t, k, run.ID, "completed")
	if answers := claude.Logged(t, "permission"); len(answers) != 2 || answers[0].Text != "ExitPlanMode:allow" || !strings.HasPrefix(answers[1].Text, "Edit:deny") {
		t.Fatalf("Claude Code heard %+v", answers)
	}
}

// The thread's model, effort and permission mode are set on the process: the mode
// as it starts, then each by a control request before a turn whose settings
// differ from the process's. A value Claude Code does not offer fails the
// turn before the message is sent, and so does an effort the session had with
// another model that the new one does not take.
func TestClaudeCodeTakesTheThreadsSettingsOnItsProcess(t *testing.T) {
	claude := acorntest.NewClaude(t, acorntest.ClaudeScript{Models: []string{"sonnet", "haiku", "nano"}, Efforts: map[string][]string{"nano": {}}, Turns: []acorntest.ClaudeTurn{
		{Steps: []acorntest.ClaudeStep{{Say: "one"}}},
		{Steps: []acorntest.ClaudeStep{{Say: "two"}}},
		{Steps: []acorntest.ClaudeStep{{Say: "three"}}},
	}})
	settings := &agentSettings{}
	settings.set(core.AgentSettings{Model: "sonnet", Effort: "low", Mode: "acceptEdits"})
	k, threadID, _ := openClaude(t, claude, Hooks{AgentSettings: settings})
	defer closeKernel(t, k)
	waitRun(t, k, sendOwner(t, k, threadID, "one").ID, "completed")
	settings.set(core.AgentSettings{Model: "haiku", Mode: "plan"})
	waitRun(t, k, sendOwner(t, k, threadID, "two").ID, "completed")
	settings.set(core.AgentSettings{Model: "haiku", Mode: "plan"})
	waitRun(t, k, sendOwner(t, k, threadID, "three").ID, "completed")
	for _, refused := range []struct {
		settings core.AgentSettings
		want     string
	}{
		{core.AgentSettings{Model: "opus"}, `"opus"`},
		{core.AgentSettings{Effort: "max"}, `runs claude-haiku with the effort "low" when asked for "max"`},
		{core.AgentSettings{Model: "nano", Effort: "low"}, `runs claude-nano with the effort "" when asked for "low"`},
	} {
		settings.set(refused.settings)
		run := sendOwner(t, k, threadID, "four")
		if failure := waitFailed(t, k, run.ID); !strings.Contains(failure, core.ErrAgentSetting.Error()) || !strings.Contains(failure, refused.want) {
			t.Fatalf("settings %+v Claude Code does not offer fail with %q", refused.settings, failure)
		}
	}
	started := claude.Logged(t, "start")
	if len(started) != 1 || !hasArgs(started[0].Args, "--permission-mode", "acceptEdits") {
		t.Fatalf("Claude Code started %+v", started)
	}
	var set []string
	for _, entry := range claude.Log(t) {
		if strings.HasPrefix(entry.Method, "set_") {
			set = append(set, entry.Method+"="+entry.Text)
		}
	}
	if want := []string{"set_model=sonnet", "set_effort=low", "set_model=haiku", "set_permission_mode=plan", "set_effort=max", "set_model=nano", "set_effort=low"}; !slices.Equal(set, want) {
		t.Fatalf("Claude Code was set %v, want %v", set, want)
	}
	if said := claude.Logged(t, "message"); len(said) != 3 {
		t.Fatalf("Claude Code was told %+v", said)
	}
}

// The session is set while its turn runs, on the process at work; between
// turns nothing is set, as the next turn asks for its settings itself, and an
// ACP agent takes none during its turn.
func TestSettlingAnAgentDuringItsTurn(t *testing.T) {
	claude := acorntest.NewClaude(t, acorntest.ClaudeScript{Turns: []acorntest.ClaudeTurn{{Steps: []acorntest.ClaudeStep{{Hold: true}}}}})
	k, threadID, _ := openClaude(t, claude, Hooks{})
	defer closeKernel(t, k)
	ctx := context.Background()
	want := core.AgentSettings{Model: "haiku", Effort: "low", Mode: "plan"}
	if set, err := k.SettleAgent(ctx, threadID, want); set || err != nil {
		t.Fatalf("settling before a turn = %v, %v", set, err)
	}
	run := sendOwner(t, k, threadID, "Hold on")
	waitFor(t, "the turn", func() bool { return len(claude.Logged(t, "message")) == 1 })
	if set, err := k.SettleAgent(ctx, threadID, want); !set || err != nil {
		t.Fatalf("settling during a turn = %v, %v", set, err)
	}
	if set, err := k.SettleAgent(ctx, threadID, core.AgentSettings{Model: "gpt"}); set || !errors.Is(err, core.ErrAgentSetting) {
		t.Fatalf("settling on a model Claude Code does not offer = %v, %v", set, err)
	}
	var log []string
	for _, entry := range claude.Log(t) {
		if entry.Method == "message" || strings.HasPrefix(entry.Method, "set_") {
			log = append(log, entry.Method+"="+entry.Text)
		}
	}
	if want := []string{"message=Hold on", "set_model=haiku", "set_effort=low", "set_permission_mode=plan"}; !slices.Equal(log, want) {
		t.Fatalf("Claude Code was told %v, want %v", log, want)
	}
	if err := k.Services().Runs.InterruptRun(ctx, run.ID); err != nil {
		t.Fatal(err)
	}
	waitFailed(t, k, run.ID)
	if set, err := k.SettleAgent(ctx, threadID, want); set || err != nil {
		t.Fatalf("settling after the turn = %v, %v", set, err)
	}
}

// Stopping a turn asks Claude Code to stop it: the run fails as stopped and
// the process waits for the next turn. A process that does not stop in time
// is killed, and the next turn resumes the session in a new one.
func TestOwnerStopsClaudeCodesTurn(t *testing.T) {
	for name, hold := range map[string]acorntest.ClaudeStep{"stops": {Hold: true}, "killed": {HoldForever: true}} {
		t.Run(name, func(t *testing.T) {
			claude := acorntest.NewClaude(t, acorntest.ClaudeScript{Turns: []acorntest.ClaudeTurn{
				{Steps: []acorntest.ClaudeStep{hold}},
				{Steps: []acorntest.ClaudeStep{{Say: "Back."}}},
			}})
			k, threadID, _ := openClaude(t, claude, Hooks{})
			defer closeKernel(t, k)
			ctx := context.Background()
			run := sendOwner(t, k, threadID, "Hold on")
			waitFor(t, "the call that holds", func() bool {
				messages, err := k.Services().Threads.ListMessages(ctx, threadID, 10)
				return err == nil && len(messages) > 0 && len(messages[len(messages)-1].Steps) == 1
			})
			if err := k.Services().Runs.InterruptRun(ctx, run.ID); err != nil {
				t.Fatal(err)
			}
			if failure := waitFailed(t, k, run.ID); failure != core.ErrRunStopped.Error() {
				t.Fatalf("the stopped run failed with %q", failure)
			}
			messages, err := k.Services().Threads.ListMessages(ctx, threadID, 10)
			if err != nil {
				t.Fatal(err)
			}
			if steps := messages[len(messages)-1].Steps; len(steps) != 1 || steps[0].Outcome != api.ToolStepFailed {
				t.Fatalf("the cut call = %+v", steps)
			}
			next := sendOwner(t, k, threadID, "Go on")
			waitRun(t, k, next.ID, "completed")
			started := claude.Logged(t, "start")
			if len(claude.Logged(t, "interrupt")) != 1 {
				t.Fatalf("Claude Code was asked to stop %d times", len(claude.Logged(t, "interrupt")))
			}
			if hold.Hold && len(started) != 1 {
				t.Fatalf("a process that stopped was replaced: %+v", started)
			}
			if hold.HoldForever && (len(started) != 2 || !slices.Contains(started[1].Args, "--resume")) {
				t.Fatalf("a killed process was followed by %+v", started)
			}
		})
	}
}

// startedCall waits until the thread's latest run made a call.
func startedCall(t *testing.T, k *Kernel, threadID string) {
	t.Helper()
	waitFor(t, "Claude Code's call", func() bool {
		messages, err := k.Services().Threads.ListMessages(context.Background(), threadID, 10)
		return err == nil && len(messages) > 0 && len(messages[len(messages)-1].Steps) > 0
	})
}

// What the owner writes while Claude Code makes a call joins the run: Claude
// Code reads it with the call's result and answers it in the same turn. The
// message waits in the thread until then, and is a source of the run after.
func TestClaudeCodeReadsTheOwnersMessageDuringItsTurn(t *testing.T) {
	claude := acorntest.NewClaude(t, acorntest.ClaudeScript{Turns: []acorntest.ClaudeTurn{{Steps: []acorntest.ClaudeStep{
		{Say: "Let me look."},
		{Tool: &acorntest.ClaudeTool{ID: "toolu_1", Name: "Bash", Input: map[string]any{"command": "weather"}, Output: "sunny, 20", Await: true}},
		{Say: "20 degrees."},
	}}}})
	k, threadID, _ := openClaude(t, claude, Hooks{})
	defer closeKernel(t, k)
	ctx := context.Background()
	run := sendOwner(t, k, threadID, "What is the weather?")
	startedCall(t, k, threadID)
	sent := sendMessage(t, k, threadID, "Only the temperature", sendQueued)
	if sent.Run.ID != run.ID {
		t.Fatalf("the message waits for run %s, want %s", sent.Run.ID, run.ID)
	}
	waitRun(t, k, run.ID, "completed")
	listed := listMessages(t, k, threadID)
	if lines, want := messageLines(listed), []string{"user:What is the weather?", "user:Only the temperature", "assistant:20 degrees."}; !slices.Equal(lines, want) || len(listed.Queued) != 0 {
		t.Fatalf("the thread reads %q with %+v queued, want %q", lines, listed.Queued, want)
	}
	if listed.Items[1].RunID != run.ID {
		t.Fatalf("the message belongs to run %q", listed.Items[1].RunID)
	}
	var order []string
	for _, event := range runEventsOf(t, k, run.ID) {
		switch event.Kind {
		case "tool.call.succeeded", "run.input", "runtime.message":
			order = append(order, event.Kind)
		}
	}
	if want := []string{"runtime.message", "tool.call.succeeded", "run.input", "runtime.message"}; !slices.Equal(order, want) {
		t.Fatalf("the run records %q, want %q", order, want)
	}
	if read := claude.Logged(t, "read"); len(read) != 1 || read[0].Text != "Only the temperature" || len(claude.Logged(t, "message")) != 1 {
		t.Fatalf("Claude Code read %+v", read)
	}
	sources, err := k.store.RunMemorySources(ctx, run.ID)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.ContainsFunc(sources, func(s core.MemorySource) bool { return s.ID == "message:"+listed.Items[1].ID && s.Speaker == "owner" }) {
		t.Fatalf("run sources = %+v", sources)
	}
}

// What the owner writes while Claude Code writes its reply waits for the
// next run, so each reply stands after the message it answers.
func TestAMessageDuringClaudeCodesReplyStartsTheNextRun(t *testing.T) {
	claude := acorntest.NewClaude(t, acorntest.ClaudeScript{Turns: []acorntest.ClaudeTurn{
		{Steps: []acorntest.ClaudeStep{
			{Tool: &acorntest.ClaudeTool{ID: "toolu_1", Name: "Bash", Input: map[string]any{"command": "weather"}, Output: "sunny, 20"}},
			{Pause: 4 * time.Second / 5},
			{Say: "Sunny, 20 degrees."},
		}},
		{Steps: []acorntest.ClaudeStep{{Say: "Cloudy tomorrow."}}},
	}})
	k, threadID, _ := openClaude(t, claude, Hooks{})
	defer closeKernel(t, k)
	first := sendOwner(t, k, threadID, "What is the weather?")
	waitFor(t, "the call to return", func() bool {
		return countKind(runEventsOf(t, k, first.ID), "tool.call.succeeded") == 1
	})
	sendMessage(t, k, threadID, "And tomorrow?", sendQueued)
	waitRun(t, k, first.ID, "completed")
	next := latestRun(t, k, threadID)
	waitRun(t, k, next, "completed")
	if lines, want := messageLines(listMessages(t, k, threadID)), []string{"user:What is the weather?", "assistant:Sunny, 20 degrees.", "user:And tomorrow?", "assistant:Cloudy tomorrow."}; next == first.ID || !slices.Equal(lines, want) {
		t.Fatalf("the thread reads %q, want %q", lines, want)
	}
	if queued := claude.Logged(t, "queued"); len(queued) != 0 {
		t.Fatalf("Claude Code was sent %+v while it wrote its reply", queued)
	}
}

// A message that comes too late for the call it was sent during is answered
// after the reply, in the same run, which keeps both replies.
func TestARunKeepsTheReplyBeforeAMessageClaudeCodeReadsLate(t *testing.T) {
	claude := acorntest.NewClaude(t, acorntest.ClaudeScript{Turns: []acorntest.ClaudeTurn{
		{Steps: []acorntest.ClaudeStep{
			{Tool: &acorntest.ClaudeTool{ID: "toolu_1", Name: "Bash", Input: map[string]any{"command": "weather"}, Output: "sunny, 20", Await: true, Unread: true}},
			{Say: "Sunny, 20 degrees."},
		}},
		{Steps: []acorntest.ClaudeStep{{Say: "Cloudy tomorrow."}}},
	}})
	k, threadID, _ := openClaude(t, claude, Hooks{})
	defer closeKernel(t, k)
	run := sendOwner(t, k, threadID, "What is the weather?")
	startedCall(t, k, threadID)
	sendMessage(t, k, threadID, "And tomorrow?", sendQueued)
	waitRun(t, k, run.ID, "completed")
	if lines, want := messageLines(listMessages(t, k, threadID)), []string{"user:What is the weather?", "user:And tomorrow?", "assistant:Sunny, 20 degrees.\n\nCloudy tomorrow."}; latestRun(t, k, threadID) != run.ID || !slices.Equal(lines, want) {
		t.Fatalf("the thread reads %q, want %q", lines, want)
	}
	if used := countKind(runEventsOf(t, k, run.ID), core.EventAgentUsage); used != 2 {
		t.Fatalf("the run records the use of %d replies", used)
	}
}

// A message Claude Code has not read when the owner stops the run, or when
// its process ends, is not lost: the thread's next run starts on it. A stop
// drops it from Claude Code, which would go on with it otherwise.
func TestAMessageClaudeCodeNeverReadStartsTheNextRun(t *testing.T) {
	for name, steps := range map[string][]acorntest.ClaudeStep{
		"stopped": {{Hold: true}},
		"exited":  {{Tool: &acorntest.ClaudeTool{ID: "toolu_1", Name: "Bash", Input: map[string]any{"command": "weather"}, Await: true, Unread: true}}, {Exit: true}},
	} {
		t.Run(name, func(t *testing.T) {
			claude := acorntest.NewClaude(t, acorntest.ClaudeScript{Turns: []acorntest.ClaudeTurn{{Steps: steps}, {Steps: []acorntest.ClaudeStep{{Say: "Back."}}}}})
			k, threadID, _ := openClaude(t, claude, Hooks{})
			defer closeKernel(t, k)
			ctx := context.Background()
			run := sendOwner(t, k, threadID, "Hold on")
			startedCall(t, k, threadID)
			sendMessage(t, k, threadID, "Go on", sendQueued)
			waitFor(t, "Claude Code to get the message", func() bool { return len(claude.Logged(t, "queued")) == 1 })
			starts := 2
			if name == "stopped" {
				starts = 1
				if queued := listMessages(t, k, threadID).Queued; len(queued) != 1 {
					t.Fatalf("while Claude Code has not read it, the thread holds %+v", queued)
				}
				if err := k.Services().Runs.InterruptRun(ctx, run.ID); err != nil {
					t.Fatal(err)
				}
			}
			waitFailed(t, k, run.ID)
			next := latestRun(t, k, threadID)
			waitRun(t, k, next, "completed")
			lines := messageLines(listMessages(t, k, threadID))
			if next == run.ID || !slices.Equal(lines[len(lines)-2:], []string{"user:Go on", "assistant:Back."}) {
				t.Fatalf("the thread reads %q", lines)
			}
			said := claude.Logged(t, "message")
			if len(said) != 2 || said[1].Text != "Go on" || len(claude.Logged(t, "read")) != 0 || len(claude.Logged(t, "start")) != starts {
				t.Fatalf("Claude Code was sent %+v in %d processes", said, len(claude.Logged(t, "start")))
			}
		})
	}
}

func latestRun(t *testing.T, k *Kernel, threadID string) string {
	t.Helper()
	thread, err := k.Services().Threads.GetThread(context.Background(), threadID)
	if err != nil {
		t.Fatal(err)
	}
	return thread.LatestRunID
}

// Stopping a turn ends its calls to the product's servers at once, so
// Claude Code winds the turn down in time and keeps its process.
func TestStoppingClaudeCodesTurnEndsItsMCPCalls(t *testing.T) {
	claude := acorntest.NewClaude(t, acorntest.ClaudeScript{Turns: []acorntest.ClaudeTurn{
		{Steps: []acorntest.ClaudeStep{{MCP: &acorntest.ClaudeMCPCall{Tool: "wait_run_end"}}, {Hold: true}}},
		{Steps: []acorntest.ClaudeStep{{Say: "Back."}}},
	}})
	provider := newTestAgentMCPProvider(t)
	k, threadID, _ := openClaude(t, claude, Hooks{AgentMCP: provider})
	defer closeKernel(t, k)
	ctx := context.Background()
	run := sendOwner(t, k, threadID, "Wait")
	waitFor(t, "the call that waits", func() bool { return provider.waiting.Load() == 1 })
	stopped := time.Now()
	if err := k.Services().Runs.InterruptRun(ctx, run.ID); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "the call to end with its run", func() bool { return provider.ended.Load() == 1 })
	if took := time.Since(stopped); took > 2*time.Second {
		t.Fatalf("the call ended %s after the stop", took)
	}
	if failure := waitFailed(t, k, run.ID); failure != core.ErrRunStopped.Error() {
		t.Fatalf("the stopped run failed with %q", failure)
	}
	next := sendOwner(t, k, threadID, "Go on")
	waitRun(t, k, next.ID, "completed")
	if started := claude.Logged(t, "start"); len(started) != 1 {
		t.Fatalf("the process that stopped in time was replaced: %+v", started)
	}
}

// A turn fails, saying why on its first line, when Claude Code needs a
// login, is too old, exits in the middle of the turn, asks the kernel for
// what it does not answer, or ends the turn in error.
func TestClaudeCodeTurnFailures(t *testing.T) {
	for name, tc := range map[string]struct {
		script acorntest.ClaudeScript
		want   string
	}{
		"login":   {acorntest.ClaudeScript{NeedsLogin: true}, "agent claude needs a login: run its command line in a terminal and sign in, then send the message again"},
		"old":     {acorntest.ClaudeScript{Version: "2.1.300"}, `agent claude is Claude Code "2.1.300", older than 2.1.351`},
		"exit":    {acorntest.ClaudeScript{Turns: []acorntest.ClaudeTurn{{Steps: []acorntest.ClaudeStep{{Say: "Starting."}, {Exit: true}}}}}, "agent claude exited in the middle of the turn\n\nthe agent exited: exit status 3"},
		"request": {acorntest.ClaudeScript{Request: "elicitation", Turns: []acorntest.ClaudeTurn{{Steps: []acorntest.ClaudeStep{{Say: "never"}}}}}, `agent claude asked the kernel for "elicitation", which it does not answer`},
		"result":  {acorntest.ClaudeScript{Turns: []acorntest.ClaudeTurn{{Steps: []acorntest.ClaudeStep{{Say: "Trying."}}, Fail: "API Error: overloaded"}}}, "agent claude failed the turn: API Error: overloaded"},
		"mcp":     {acorntest.ClaudeScript{MCPStatus: "failed"}, "agent claude could not connect to the MCP server oak: failed"},
	} {
		t.Run(name, func(t *testing.T) {
			claude := acorntest.NewClaude(t, tc.script)
			k, threadID, _ := openClaude(t, claude, Hooks{AgentMCP: newTestAgentMCPProvider(t)})
			defer closeKernel(t, k)
			run := sendOwner(t, k, threadID, "Go")
			if failure := waitFailed(t, k, run.ID); !strings.HasPrefix(failure, tc.want) {
				t.Fatalf("the run failed with %q, want it to start with %q", failure, tc.want)
			}
		})
	}
}

// Closing the kernel stops the run in a turn as it shuts down and closes
// every process, in a turn or idle, releasing their mounts.
func TestKernelCloseStopsClaudeCodesProcesses(t *testing.T) {
	claude := acorntest.NewClaude(t, acorntest.ClaudeScript{Turns: []acorntest.ClaudeTurn{{Steps: []acorntest.ClaudeStep{{Say: "Idle now."}}}}})
	holding := acorntest.NewClaude(t, acorntest.ClaudeScript{Turns: []acorntest.ClaudeTurn{{Steps: []acorntest.ClaudeStep{{Hold: true}}}}})
	provider := newTestAgentMCPProvider(t)
	cfg := serveModel(t, acorntest.NewModel(), claude.Config("claude")+strings.TrimPrefix(holding.Config("holding"), "agents:\n"))
	k := openKernelWithHooks(t, cfg, core.ApprovalRules{}, Hooks{AgentMCP: provider})
	ctx := context.Background()
	idleThread, err := k.Services().Threads.CreateThread(ctx, "idle", t.TempDir(), "claude")
	if err != nil {
		t.Fatal(err)
	}
	waitRun(t, k, sendOwner(t, k, idleThread.ID, "Answer").ID, "completed")
	busyThread, err := k.Services().Threads.CreateThread(ctx, "busy", t.TempDir(), "holding")
	if err != nil {
		t.Fatal(err)
	}
	busy := sendOwner(t, k, busyThread.ID, "Hold")
	waitFor(t, "the call that holds", func() bool {
		messages, err := k.Services().Threads.ListMessages(ctx, busyThread.ID, 10)
		return err == nil && len(messages) > 0 && len(messages[len(messages)-1].Steps) == 1
	})
	if busy, err := k.Busy(ctx); err != nil || !busy {
		t.Fatalf("a kernel with a turn going is busy: %v, %v", busy, err)
	}
	if err := k.Close(); err != nil {
		t.Fatal(err)
	}
	defer k.store.Close()
	run, err := k.store.LoadRun(ctx, busy.ID)
	if err != nil || run.Status != core.RunStatusFailed || run.Error != core.ErrShuttingDown.Error() {
		t.Fatalf("the run in a turn = %+v, %v", run, err)
	}
	for _, started := range append(claude.Logged(t, "start"), holding.Logged(t, "start")...) {
		if err := syscall.Kill(started.PID, 0); !errors.Is(err, syscall.ESRCH) {
			t.Fatalf("Claude Code %d still runs after the kernel closed: %v", started.PID, err)
		}
	}
	if active := provider.active.Load(); active != 0 {
		t.Fatalf("%d mounts left after the kernel closed", active)
	}
}

// A turn Claude Code starts on its own once its background task ends becomes
// a run of the thread on a wake message with the task's summary, and what
// Claude Code says in it is that run's reply.
func TestClaudeCodesOwnTurnBecomesARun(t *testing.T) {
	claude := acorntest.NewClaude(t, acorntest.ClaudeScript{Turns: []acorntest.ClaudeTurn{{
		Steps:      []acorntest.ClaudeStep{{Say: "Started the build."}},
		Background: &acorntest.ClaudeBackground{Delay: 200 * time.Millisecond, Summary: "Background command \"build\" completed (exit code 0)", Steps: []acorntest.ClaudeStep{{Say: "The build passed."}}},
	}}})
	k, threadID, _ := openClaude(t, claude, Hooks{})
	defer closeKernel(t, k)
	ctx := context.Background()
	first := sendOwner(t, k, threadID, "Build in the background")
	waitRun(t, k, first.ID, "completed")
	var own string
	waitFor(t, "the run of Claude Code's own turn", func() bool {
		thread, err := k.Services().Threads.GetThread(ctx, threadID)
		if err != nil {
			t.Fatal(err)
		}
		own = thread.LatestRunID
		return own != first.ID
	})
	waitRun(t, k, own, "completed")
	lines := messageLines(listMessages(t, k, threadID))
	want := []string{"user:Build in the background", "assistant:Started the build.", `wake:Background command "build" completed (exit code 0)`, "assistant:The build passed."}
	if !slices.Equal(lines, want) {
		t.Fatalf("the thread reads %q, want %q", lines, want)
	}
	if said := claude.Logged(t, "message"); len(said) != 1 {
		t.Fatalf("Claude Code was sent %+v", said)
	}
	events := runEventsOf(t, k, own)
	if countKind(events, core.EventAgentProcessStarted) != 0 || countKind(events, core.EventAgentUsage) != 1 {
		t.Fatalf("the run of Claude Code's own turn records %s", acorntest.EventKinds(events))
	}
	if busy, err := k.Busy(ctx); err != nil || busy {
		t.Fatalf("the kernel is busy after the turns: %v, %v", busy, err)
	}
}

// heldSettings holds the turn of the run that reads them until release is
// closed, so that a run is going while Claude Code starts a turn on its own.
type heldSettings struct {
	hold    chan struct{}
	release chan struct{}
	held    chan struct{}
}

func (s *heldSettings) SettingsForTurn(ctx context.Context, turn core.AgentTurn) (core.AgentSettings, error) {
	select {
	case <-s.hold:
		close(s.held)
		<-s.release
	default:
	}
	return core.AgentSettings{}, nil
}

// A turn Claude Code starts on its own while a run of the thread is going
// belongs to that run: the run reads it first and then sends its message,
// and the thread never has two runs going.
func TestClaudeCodesOwnTurnDuringARunBelongsToIt(t *testing.T) {
	claude := acorntest.NewClaude(t, acorntest.ClaudeScript{Turns: []acorntest.ClaudeTurn{
		{Steps: []acorntest.ClaudeStep{{Say: "Started the build."}}, Background: &acorntest.ClaudeBackground{Delay: 300 * time.Millisecond, Summary: "build done", Steps: []acorntest.ClaudeStep{{Say: "The build passed."}}}},
		{Steps: []acorntest.ClaudeStep{{Say: "Deploying."}}},
	}})
	settings := &heldSettings{hold: make(chan struct{}), release: make(chan struct{}), held: make(chan struct{})}
	k, threadID, _ := openClaude(t, claude, Hooks{AgentSettings: settings})
	defer closeKernel(t, k)
	ctx := context.Background()
	first := sendOwner(t, k, threadID, "Build in the background")
	waitRun(t, k, first.ID, "completed")
	close(settings.hold)
	second := sendOwner(t, k, threadID, "Deploy")
	<-settings.held
	waitFor(t, "Claude Code's own turn", func() bool { return len(claude.Logged(t, "background")) == 1 })
	time.Sleep(1500 * time.Millisecond)
	close(settings.release)
	waitRun(t, k, second.ID, "completed")
	thread, err := k.Services().Threads.GetThread(ctx, threadID)
	if err != nil || thread.LatestRunID != second.ID {
		t.Fatalf("the thread's latest run = %+v, %v; want %s", thread, err, second.ID)
	}
	messages, err := k.Services().Threads.ListMessages(ctx, threadID, 10)
	if err != nil {
		t.Fatal(err)
	}
	reply := messages[len(messages)-1]
	if reply.RunID != second.ID || reply.Content.Text != "Deploying." {
		t.Fatalf("the reply = %+v", reply)
	}
	events := runEventsOf(t, k, second.ID)
	var said []string
	for _, event := range events {
		if event.Kind == "runtime.message" {
			said = append(said, eventJSON(t, event))
		}
	}
	if !strings.Contains(strings.Join(said, "\n"), "The build passed.") {
		t.Fatalf("the run did not read Claude Code's own turn: %s", acorntest.EventKinds(events))
	}
}

// What Claude Code's replies used is recorded on the run, and the owner's
// rate limits as they change.
func TestClaudeCodeReportsUsageAndLimits(t *testing.T) {
	claude := acorntest.NewClaude(t, acorntest.ClaudeScript{Turns: []acorntest.ClaudeTurn{{Steps: []acorntest.ClaudeStep{
		{Limits: []float64{0.5, 0.3}}, {Say: "One."}, {Limits: []float64{0.5, 0.3}}, {Limits: []float64{0.6, 0.3}}, {Say: "Two."},
	}}}})
	k, threadID, _ := openClaude(t, claude, Hooks{})
	defer closeKernel(t, k)
	run := sendOwner(t, k, threadID, "Go")
	waitRun(t, k, run.ID, "completed")
	events := runEventsOf(t, k, run.ID)
	var limits []string
	for _, event := range events {
		if event.Kind == core.EventAgentRateLimits {
			limits = append(limits, eventJSON(t, event))
		}
	}
	if len(limits) != 2 || !strings.Contains(limits[0], `"utilization":0.5`) || !strings.Contains(limits[1], `"utilization":0.6`) || !strings.Contains(limits[0], `"name":"seven_day"`) {
		t.Fatalf("the run records limits %v", limits)
	}
	if i := slices.IndexFunc(events, func(e core.EventRecord) bool { return e.Kind == core.EventAgentUsage }); i < 0 || !strings.Contains(eventJSON(t, events[i]), `"cost_usd":0.01`) {
		t.Fatalf("the run records usage %s", acorntest.EventKinds(events))
	}
}

// The thread's usage is what its agent said last: how full its session is as
// each model call starts, of a window known once a turn ended and kept by the
// next process, and the cost of the session so far, counted once. The limits
// belong to the login, so a thread of another agent of the same program shows
// the latest too, and an agent of another program does not.
func TestAThreadShowsWhatItsAgentUsed(t *testing.T) {
	claude := acorntest.NewClaude(t, acorntest.ClaudeScript{Turns: []acorntest.ClaudeTurn{
		{Steps: []acorntest.ClaudeStep{{Limits: []float64{0.5, 0.3}}, {Context: 20_000}, {Tool: &acorntest.ClaudeTool{ID: "toolu_1", Name: "Bash", Input: map[string]any{"command": "look"}, Output: "ok", Await: true}}, {Context: 30_000}, {Say: "One."}}},
		{Steps: []acorntest.ClaudeStep{{Context: 50_000}, {Limits: []float64{0.7, 0.4}}, {Tool: &acorntest.ClaudeTool{ID: "toolu_2", Name: "Bash", Input: map[string]any{"command": "look"}, Output: "ok", Await: true}}, {Say: "Two."}}},
	}})
	other := acorntest.NewAgent(t, acorntest.AgentScript{Turns: []acorntest.AgentTurn{{Steps: []acorntest.AgentStep{{Say: "Hi."}}}}})
	command := strings.TrimPrefix(claude.Config("reviewer"), "agents:\n")
	cfg := serveModel(t, acorntest.NewModel(), claude.Config("claude")+command+strings.TrimPrefix(other.Config("fake"), "agents:\n"))
	ctx := context.Background()
	open := func(k *Kernel, agent string) string {
		t.Helper()
		thread, err := k.Services().Threads.CreateThread(ctx, agent, t.TempDir(), agent)
		if err != nil {
			t.Fatal(err)
		}
		return thread.ID
	}
	usage := func(k *Kernel, threadID string) api.AgentUsage {
		t.Helper()
		used, err := k.Services().Threads.AgentUsage(ctx, threadID)
		if err != nil {
			t.Fatal(err)
		}
		return used
	}
	k := openKernel(t, cfg, core.ApprovalRules{})
	thread := open(k, "claude")
	if used := usage(k, thread); used.Context != nil || used.CostUSD != 0 || used.Limits != nil {
		t.Fatalf("a new thread used %+v", used)
	}
	first := sendOwner(t, k, thread, "Go")
	startedCall(t, k, thread)
	if used := usage(k, thread); used.Context == nil || *used.Context != (core.AgentContext{Used: 20_000, Model: "claude-fake"}) || used.CostUSD != 0 {
		t.Fatalf("during the first turn the thread used %+v, context %+v", used, used.Context)
	}
	sendMessage(t, k, thread, "On", sendQueued)
	waitRun(t, k, first.ID, "completed")
	if used := usage(k, thread); *used.Context != (core.AgentContext{Used: 30_000, Window: acorntest.ClaudeContextWindow, Model: "claude-fake"}) || used.CostUSD != 0.01 {
		t.Fatalf("after the first turn the thread used %+v, context %+v", used, used.Context)
	}
	closeKernel(t, k)

	// A new process resumes the session: it knows no window before its first
	// turn ends, and its cost goes on from the session's.
	k = reopen(t, cfg, core.ApprovalRules{})
	defer closeKernel(t, k)
	second := sendOwner(t, k, thread, "Go on")
	waitFor(t, "the second turn's context", func() bool { return usage(k, thread).Context.Used == 50_000 })
	if used := usage(k, thread); used.Context.Window != acorntest.ClaudeContextWindow {
		t.Fatalf("during the second turn the thread used %+v", used.Context)
	}
	sendMessage(t, k, thread, "On", sendQueued)
	waitRun(t, k, second.ID, "completed")
	used := usage(k, thread)
	if used.CostUSD != 0.02 || used.Limits == nil || len(used.Limits.Windows) != 2 || used.Limits.Windows[0].Utilization != 0.7 || used.LimitsAt.IsZero() {
		t.Fatalf("after the second turn the thread used %+v, limits %+v", used, used.Limits)
	}
	if reviewer := usage(k, open(k, "reviewer")); reviewer.Context != nil || reviewer.CostUSD != 0 || reviewer.Limits == nil || !reviewer.LimitsAt.Equal(used.LimitsAt) {
		t.Fatalf("a thread of the same program used %+v", reviewer)
	}
	fake := open(k, "fake")
	waitRun(t, k, sendOwner(t, k, fake, "hello").ID, "completed")
	if used := usage(k, fake); used.Context == nil || *used.Context != (core.AgentContext{Used: 100, Window: 1000}) || used.Limits != nil {
		t.Fatalf("a thread of another program used %+v, context %+v", used, used.Context)
	}
}

// A thread that Claude Code gets back from another agent goes on in a session
// of its own, whose cost adds to that of the one before.
func TestAThreadCostsBothSessionsAroundAnotherAgent(t *testing.T) {
	claude := acorntest.NewClaude(t, acorntest.ClaudeScript{Turns: []acorntest.ClaudeTurn{{Steps: []acorntest.ClaudeStep{{Say: "One."}}}, {Steps: []acorntest.ClaudeStep{{Say: "Two."}}}}})
	other := acorntest.NewAgent(t, acorntest.AgentScript{Turns: []acorntest.AgentTurn{{Steps: []acorntest.AgentStep{{Say: "Hi."}}}}})
	k := openKernel(t, serveModel(t, acorntest.NewModel(), claude.Config("claude")+strings.TrimPrefix(other.Config("fake"), "agents:\n")), core.ApprovalRules{})
	defer closeKernel(t, k)
	ctx, threads := context.Background(), k.Services().Threads
	thread, err := threads.CreateThread(ctx, "chat", t.TempDir(), "claude")
	if err != nil {
		t.Fatal(err)
	}
	for _, agent := range []string{"claude", "fake", "claude"} {
		if _, err := threads.SetThreadAgent(ctx, thread.ID, agent); err != nil {
			t.Fatal(err)
		}
		waitRun(t, k, sendOwner(t, k, thread.ID, "Go").ID, "completed")
	}
	if started := claude.Logged(t, "start"); len(started) != 2 {
		t.Fatalf("Claude Code started %+v", started)
	}
	if used, err := threads.AgentUsage(ctx, thread.ID); err != nil || used.CostUSD != 0.02 {
		t.Fatalf("the thread used %+v, %v; want $0.02", used, err)
	}
}

// The kernel reads the models Claude Code offers with the effort each takes
// from its handshake, and the ones the owner's settings choose, in a process it
// starts without a session and closes; the permission modes are Claude Code's,
// and a new session has default.
func TestKernelReadsClaudeCodesOptions(t *testing.T) {
	claude := acorntest.NewClaude(t, acorntest.ClaudeScript{
		Models: []string{"default", "sonnet", "opus"}, Running: "sonnet", Efforts: map[string][]string{"sonnet": {"high", "max"}, "opus": {}},
	})
	k, _, dir := openClaude(t, claude, Hooks{})
	defer closeKernel(t, k)
	options, err := k.AgentOptions(context.Background(), "claude", dir)
	if err != nil {
		t.Fatal(err)
	}
	var models, modes []string
	for _, v := range options.Model.Values {
		levels := ""
		if v.Effort != nil {
			for _, level := range v.Effort.Values {
				levels += " " + level.ID
			}
			levels += " now " + v.Effort.Current
		}
		models = append(models, v.ID+levels)
		if v.Resolved != "claude-"+v.ID {
			t.Fatalf("the model %s stands for %q", v.ID, v.Resolved)
		}
	}
	for _, v := range options.Mode.Values {
		modes = append(modes, v.ID)
	}
	if !slices.Equal(models, []string{"default low medium high now high", "sonnet high max now high", "opus"}) || options.Model.Current != "sonnet" {
		t.Fatalf("models = %v, current %q", models, options.Model.Current)
	}
	if !slices.Equal(modes, []string{"default", "acceptEdits", "plan", "auto", "dontAsk", "bypassPermissions"}) || options.Mode.Current != "default" {
		t.Fatalf("modes = %v, current %q", modes, options.Mode.Current)
	}
	started := claude.Logged(t, "start")
	if len(started) != 1 || len(claude.Logged(t, "message")) != 0 {
		t.Fatalf("reading the options started %+v", started)
	}
	waitFor(t, "the process that read the options to exit", func() bool { return syscall.Kill(started[0].PID, 0) != nil })
}

// The scripted Claude Code starts from a launcher script by one path, and
// answers for its version and login as Claude Code does.
func TestScriptedClaudeCodeStartsFromItsLauncher(t *testing.T) {
	claude := acorntest.NewClaude(t, acorntest.ClaudeScript{Version: "2.1.400"})
	path := claude.Executable(t)
	version, err := exec.Command(path, "--version").Output()
	if err != nil || strings.TrimSpace(string(version)) != "2.1.400 (Claude Code)" {
		t.Fatalf("--version = %q, %v", version, err)
	}
	status, err := exec.Command(path, "auth", "status", "--json").Output()
	if err != nil || !strings.Contains(string(status), `"loggedIn":true`) {
		t.Fatalf("auth status = %q, %v", status, err)
	}
}
