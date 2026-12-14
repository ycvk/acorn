package acorn

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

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

// The agent's thread takes text only.
func TestAgentThreadRefusesFiles(t *testing.T) {
	agent := acorntest.NewAgent(t, acorntest.AgentScript{})
	k := openKernel(t, serveModel(t, acorntest.NewModel(), agent.Config("fake")), core.ApprovalRules{})
	defer closeKernel(t, k)
	thread, err := k.Services().Threads.CreateThread(context.Background(), "agent", t.TempDir(), "fake")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := k.Services().Runs.SendMessage(context.Background(), thread.ID, "see this", []string{"file_1"}, core.NewActionID()); !errors.Is(err, api.ErrInvalidRequest) {
		t.Fatalf("a message with files to an agent's thread: %v", err)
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
		})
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
