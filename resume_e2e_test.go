package acorn

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/ycvk/acorn/acorntest"
	"github.com/ycvk/acorn/api"
	"github.com/ycvk/acorn/config"
	"github.com/ycvk/acorn/core"
	"github.com/ycvk/acorn/local"
)

// sleepCall is a model reply calling shell with a command that keeps the run
// waiting in the tool.
func sleepCall(callID string) string {
	return acorntest.Call(callID, "shell", map[string]any{"command": "sleep 30", "wait_seconds": 600})
}

// waitInShell waits for threadID's run to wait in a shell command.
func waitInShell(t *testing.T, k *Kernel, threadID string) {
	t.Helper()
	deadline := time.Now().Add(15 * time.Second)
	for {
		jobs, err := k.Local().Jobs(context.Background(), threadID)
		if err != nil {
			t.Fatal(err)
		}
		if len(jobs) > 0 && jobs[0].State == local.JobRunning {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("no command running in thread %s; jobs %+v", threadID, jobs)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// cutWhileInShell waits for threadID's run to wait in a shell command, then
// closes the kernel, which cuts the run off.
func cutWhileInShell(t *testing.T, k *Kernel, threadID string) {
	t.Helper()
	waitInShell(t, k, threadID)
	closeKernel(t, k)
}

// reopen opens a kernel on cfg and continues the runs the last one cut off.
func reopen(t *testing.T, cfg *config.Config, rules core.ApprovalRules) *Kernel {
	t.Helper()
	k := openKernel(t, cfg, rules)
	if err := k.Services().Runs.ResumeCutRuns(context.Background()); err != nil {
		closeKernel(t, k)
		t.Fatalf("resume cut runs: %v", err)
	}
	return k
}

// waitNewRun waits for a run in threadID other than previousRunID to finish
// and returns it.
func waitNewRun(t *testing.T, k *Kernel, threadID, previousRunID string) *core.RunRecord {
	t.Helper()
	deadline := time.Now().Add(15 * time.Second)
	for {
		run, err := k.store.LoadLatestRunForSession(context.Background(), threadID)
		if err != nil {
			t.Fatalf("latest run: %v", err)
		}
		if run != nil && run.RunID != previousRunID && (run.Status == core.RunStatusSucceeded || run.Status == core.RunStatusFailed) {
			if run.Status == core.RunStatusFailed {
				events, err := k.store.LoadEvents(context.Background(), run.RunID)
				t.Fatalf("run failed: %s (%v)", acorntest.EventKinds(events), err)
			}
			return run
		}
		if time.Now().After(deadline) {
			t.Fatalf("no new finished run in thread %s (latest %+v)", threadID, run)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// toolResult finds the tool message answering callID in a model request.
func toolResult(t *testing.T, request map[string]any, callID string) string {
	t.Helper()
	result, ok := acorntest.ToolResult(request, callID)
	if !ok {
		t.Fatalf("no tool result for %s in request", callID)
	}
	return result
}

func decodeJSON(t *testing.T, text string, into any) {
	t.Helper()
	if err := json.Unmarshal([]byte(text), into); err != nil {
		t.Fatalf("decode %s: %v", text, err)
	}
}

// A run cut off while it waits in a command is continued by a new run once
// the kernel opens again. The new run is told what happened and finds the
// command stopped in the job records.
func TestARunCutOffAsAcornQuitIsContinued(t *testing.T) {
	ctx := context.Background()
	model := acorntest.NewModel(sleepCall("sleep"))
	cfg := serveModel(t, model, "")
	first := openKernel(t, cfg, core.ApprovalRules{})
	thread := newThread(t, first, "整理", "")
	cut := sendOwner(t, first, thread, "把下载目录整理一下")
	cutWhileInShell(t, first, thread)

	model.Add(
		acorntest.Call("jobs", "job", map[string]any{"action": "list"}),
		acorntest.Answer("上次停在 sleep 上，已经接着做完了。"),
	)
	second := reopen(t, cfg, core.ApprovalRules{})
	defer closeKernel(t, second)
	resumed := waitNewRun(t, second, thread, cut.ID)
	record, err := second.store.LoadRun(ctx, cut.ID)
	if err != nil || record.Status != core.RunStatusFailed || record.Error != core.ErrShuttingDown.Error() {
		t.Fatalf("cut run = %+v, %v", record, err)
	}
	if text := acorntest.Text(model.Request(1)); !strings.Contains(text, api.ResumeInput) || !strings.Contains(text, "把下载目录整理一下") {
		t.Fatalf("the continuing run's input:\n%s", text)
	}
	var listed struct {
		Jobs []struct {
			Command string `json:"command"`
			State   string `json:"state"`
			Note    string `json:"note"`
		} `json:"jobs"`
	}
	decodeJSON(t, toolResult(t, model.Request(2), "jobs"), &listed)
	if len(listed.Jobs) != 1 || listed.Jobs[0].Command != "sleep 30" || listed.Jobs[0].State != local.JobStopped || listed.Jobs[0].Note != "stopped when the app quit" {
		t.Fatalf("jobs the continuing run read = %+v", listed.Jobs)
	}
	runs, err := second.store.LatestStartedRuns(ctx, thread, 5)
	if err != nil || len(runs) != 2 || runs[0].RunID != resumed.RunID || runs[0].Role != core.MessageRoleWake {
		t.Fatalf("thread runs = %+v, %v", runs, err)
	}
}

// Runs continue cut-off work twice in a row at most; then the thread waits
// for the owner. The sweep that resumes decided runs starts none of them.
func TestCutOffWorkIsContinuedTwiceAtMost(t *testing.T) {
	ctx := context.Background()
	model := acorntest.NewModel(sleepCall("owner"), sleepCall("first"), sleepCall("second"))
	cfg := serveModel(t, model, "")
	k := openKernel(t, cfg, core.ApprovalRules{})
	thread := newThread(t, k, "备份", "")
	sendOwner(t, k, thread, "把照片备份到移动硬盘")
	cutWhileInShell(t, k, thread)
	for range 2 {
		k = reopen(t, cfg, core.ApprovalRules{})
		cutWhileInShell(t, k, thread)
	}
	if n := len(model.Requests()); n != 3 {
		t.Fatalf("model requests = %d, want one per run", n)
	}

	k = reopen(t, cfg, core.ApprovalRules{})
	defer closeKernel(t, k)
	if err := k.ContinueRuns(ctx); err != nil {
		t.Fatal(err)
	}
	runs, err := k.store.LatestStartedRuns(ctx, thread, 5)
	if err != nil || len(runs) != 3 {
		t.Fatalf("thread runs = %+v, %v; want the owner's and two continuing it", runs, err)
	}
	for i, run := range runs {
		if run.Status != core.RunStatusFailed || run.Error != core.ErrShuttingDown.Error() {
			t.Fatalf("run %d = %+v, want cut off", i, run)
		}
		if want := i < 2; (run.Role == core.MessageRoleWake && strings.HasPrefix(run.Input, "[resume]")) != want {
			t.Fatalf("run %d = %+v", i, run)
		}
	}
	time.Sleep(100 * time.Millisecond)
	if n := len(model.Requests()); n != 3 {
		t.Fatalf("model requests = %d after the third start, want no run", n)
	}
}

// A run waiting for the owner's approval is no cut-off run: the kernel
// opening again starts nothing in its thread, and the owner's approval
// resumes it.
func TestARunWaitingForApprovalIsNotContinued(t *testing.T) {
	cfg := serveModel(t, acorntest.NewModel(shellTrue("call_1"), acorntest.Answer("done")), "")
	runID, actionID := startApprovalRun(t, cfg)

	ctx := context.Background()
	k := reopen(t, cfg, approveShell)
	defer closeKernel(t, k)
	record, err := k.store.LoadRun(ctx, runID)
	if err != nil {
		t.Fatal(err)
	}
	if latest, err := k.store.LoadLatestRunForSession(ctx, record.SessionID); err != nil || latest.RunID != runID {
		t.Fatalf("latest run = %+v, %v; want the run waiting for approval", latest, err)
	}
	decide(t, k, actionID, "accept")
	waitRun(t, k, runID, "completed")
	if runs, err := k.store.LatestStartedRuns(ctx, record.SessionID, 5); err != nil || len(runs) != 1 {
		t.Fatalf("thread runs = %+v, %v", runs, err)
	}
}

// An agent's thread the app cut off goes on in the agent's session, which
// holds only what the agent got. A turn cut off before its message reached
// the agent is continued with that message, and so are the runs that
// continue it while they are cut off the same way; a turn cut off once the
// agent had its message leaves the request to the session, so the agent is
// not asked to do it again, and is told that the owner refused none of the
// calls the quit cut short or declined.
func TestACutAgentTurnIsContinuedWithWhatTheAgentNeverGot(t *testing.T) {
	const message = "把 notes.txt 写好"
	ctx := context.Background()
	start := func(t *testing.T, script acorntest.AgentScript) (*acorntest.Agent, *config.Config, *Kernel, string, *api.Run) {
		agent := acorntest.NewAgent(t, script)
		cfg := serveModel(t, acorntest.NewModel(), agent.Config("fake"))
		k := openKernel(t, cfg, core.ApprovalRules{})
		thread, err := k.Services().Threads.CreateThread(ctx, "agent", t.TempDir(), "fake")
		if err != nil {
			t.Fatal(err)
		}
		return agent, cfg, k, thread.ID, sendOwner(t, k, thread.ID, message)
	}
	stalled := func(t *testing.T, agent *acorntest.Agent, n int) {
		waitFor(t, "the agent to stall", func() bool { return len(agent.Logged(t, "stall")) == n })
	}

	t.Run("before the agent got the message", func(t *testing.T) {
		agent, cfg, k, thread, cut := start(t, acorntest.AgentScript{StallOpens: 1, Turns: []acorntest.AgentTurn{
			{Steps: []acorntest.AgentStep{{Say: "写好了"}}},
		}})
		stalled(t, agent, 1)
		closeKernel(t, k)

		k = reopen(t, cfg, core.ApprovalRules{})
		defer closeKernel(t, k)
		resumed := waitNewRun(t, k, thread, cut.ID)
		want := api.ResumeUnsentInput + message
		if resumed.Input != want {
			t.Fatalf("the continuing run's input:\n%s", resumed.Input)
		}
		if prompts := agent.Logged(t, "session/prompt"); len(prompts) != 1 || prompts[0].Text != want {
			t.Fatalf("prompts = %+v", prompts)
		}
	})

	t.Run("the run that continues it is cut off the same way", func(t *testing.T) {
		agent, cfg, k, thread, cut := start(t, acorntest.AgentScript{StallOpens: 2, Turns: []acorntest.AgentTurn{
			{Steps: []acorntest.AgentStep{{Say: "写好了"}}},
		}})
		stalled(t, agent, 1)
		closeKernel(t, k)
		k = reopen(t, cfg, core.ApprovalRules{})
		stalled(t, agent, 2)
		first, err := k.store.LoadLatestRunForSession(ctx, thread)
		if err != nil || first.RunID == cut.ID {
			t.Fatalf("the first continuing run = %+v, %v", first, err)
		}
		closeKernel(t, k)

		k = reopen(t, cfg, core.ApprovalRules{})
		defer closeKernel(t, k)
		second := waitNewRun(t, k, thread, first.RunID)
		want := api.ResumeUnsentInput + message
		if first.Input != want || second.Input != want {
			t.Fatalf("the continuing runs' inputs:\n%s\n%s", first.Input, second.Input)
		}
		if prompts := agent.Logged(t, "session/prompt"); len(prompts) != 1 || prompts[0].Text != want {
			t.Fatalf("prompts = %+v", prompts)
		}
	})

	t.Run("the files sent with the message come along", func(t *testing.T) {
		agent := acorntest.NewAgent(t, acorntest.AgentScript{StallOpens: 2, Images: true, Turns: []acorntest.AgentTurn{
			{Steps: []acorntest.AgentStep{{Say: "写好了"}}},
		}})
		cfg := serveModel(t, acorntest.NewModel(), agent.Config("fake"))
		k := openKernel(t, cfg, core.ApprovalRules{})
		thread, err := k.Services().Threads.CreateThread(ctx, "agent", t.TempDir(), "fake")
		if err != nil {
			t.Fatal(err)
		}
		photo := mustUpload(t, k, thread.ID, "photo.png", testPNG)
		cut := sendMessageAs(t, k, thread.ID, core.NewActionID(), message, []string{photo.ID}, sendStarted).Run
		stalled(t, agent, 1)
		closeKernel(t, k)
		k = reopen(t, cfg, core.ApprovalRules{})
		stalled(t, agent, 2)
		first, err := k.store.LoadLatestRunForSession(ctx, thread.ID)
		if err != nil || first.RunID == cut.ID {
			t.Fatalf("the first continuing run = %+v, %v", first, err)
		}
		closeKernel(t, k)

		k = reopen(t, cfg, core.ApprovalRules{})
		defer closeKernel(t, k)
		waitNewRun(t, k, thread.ID, first.RunID)
		want := api.ResumeUnsentInput + message + "\n\n[Files the owner sent with this message]\n- photo.png"
		if prompts := agent.Logged(t, "session/prompt"); len(prompts) != 1 || !strings.HasPrefix(prompts[0].Text, want) || !slices.Equal(prompts[0].Images, []string{"image/png"}) {
			t.Fatalf("prompts = %+v", prompts)
		}
	})

	t.Run("while settling a new session", func(t *testing.T) {
		agent := acorntest.NewAgent(t, acorntest.AgentScript{
			Models:            []string{"default", "haiku"},
			StallSettle:       1,
			PersistOnActivity: true,
			Turns:             []acorntest.AgentTurn{{Steps: []acorntest.AgentStep{{Say: "写好了"}}}},
		})
		cfg := serveModel(t, acorntest.NewModel(), agent.Config("fake"))
		settings := &agentSettings{settings: core.AgentSettings{Model: "haiku"}}
		k := openKernelWithHooks(t, cfg, core.ApprovalRules{}, Hooks{AgentSettings: settings})
		thread, err := k.Services().Threads.CreateThread(ctx, "agent", t.TempDir(), "fake")
		if err != nil {
			t.Fatal(err)
		}
		cut := sendOwner(t, k, thread.ID, message)
		stalled(t, agent, 1)
		closeKernel(t, k)

		k = openKernelWithHooks(t, cfg, core.ApprovalRules{}, Hooks{AgentSettings: settings})
		if err := k.Services().Runs.ResumeCutRuns(ctx); err != nil {
			t.Fatal(err)
		}
		defer closeKernel(t, k)
		resumed := waitNewRun(t, k, thread.ID, cut.ID)
		want := api.ResumeUnsentInput + message
		if resumed.Input != want {
			t.Fatalf("the continuing run's input:\n%s", resumed.Input)
		}
		if prompts := agent.Logged(t, "session/prompt"); len(prompts) != 1 || prompts[0].Text != want {
			t.Fatalf("prompts = %+v", prompts)
		}
		if resumedSessions := agent.Logged(t, "session/resume"); len(resumedSessions) != 0 {
			t.Fatalf("tried to resume an unwritten session: %+v", resumedSessions)
		}
	})

	t.Run("before a new session answered", func(t *testing.T) {
		agent, cfg, k, thread, cut := start(t, acorntest.AgentScript{
			StallPrompts:      1,
			PersistOnActivity: true,
			Turns: []acorntest.AgentTurn{
				{Steps: []acorntest.AgentStep{{Say: "写好了"}}},
			},
		})
		waitFor(t, "the agent to get the prompt", func() bool { return len(agent.Logged(t, "session/prompt")) == 1 })
		closeKernel(t, k)

		k = reopen(t, cfg, core.ApprovalRules{})
		defer closeKernel(t, k)
		resumed := waitNewRun(t, k, thread, cut.ID)
		want := api.ResumeUnsentInput + message
		if resumed.Input != want {
			t.Fatalf("the continuing run's input:\n%s", resumed.Input)
		}
		if prompts := agent.Logged(t, "session/prompt"); len(prompts) != 2 || prompts[1].Text != want || prompts[1].Session == prompts[0].Session {
			t.Fatalf("prompts = %+v", prompts)
		}
		if resumedSessions := agent.Logged(t, "session/resume"); len(resumedSessions) != 0 {
			t.Fatalf("tried to resume an unwritten session: %+v", resumedSessions)
		}
	})

	t.Run("after the agent got the message", func(t *testing.T) {
		agent, cfg, k, thread, cut := start(t, acorntest.AgentScript{
			PersistOnActivity: true,
			Turns: []acorntest.AgentTurn{
				{Steps: []acorntest.AgentStep{{Say: "开始写 notes.txt"}, {WaitCancel: true}}},
				{Steps: []acorntest.AgentStep{{Say: "接着做完了"}}},
			},
		})
		waitFor(t, "the agent to start answering", func() bool {
			events, err := k.store.LoadEvents(ctx, cut.ID)
			return err == nil && countKind(events, core.EventAgentPrompted) == 1
		})
		closeKernel(t, k)

		k = reopen(t, cfg, core.ApprovalRules{})
		defer closeKernel(t, k)
		resumed := waitNewRun(t, k, thread, cut.ID)
		if resumed.Input != api.ResumeInput {
			t.Fatalf("the continuing run's input:\n%s", resumed.Input)
		}
		prompts := agent.Logged(t, "session/prompt")
		if len(prompts) != 2 || prompts[0].Text != message || prompts[1].Text != api.ResumeInput || prompts[1].Session != prompts[0].Session {
			t.Fatalf("prompts = %+v", prompts)
		}
	})

	t.Run("after a resumed session got the second message", func(t *testing.T) {
		agent, cfg, k, thread, first := start(t, acorntest.AgentScript{
			PersistOnActivity: true,
			Turns: []acorntest.AgentTurn{
				{Steps: []acorntest.AgentStep{{Say: "好的"}}},
				{Steps: []acorntest.AgentStep{{WaitCancel: true}}},
				{Steps: []acorntest.AgentStep{{Say: "接着做完了"}}},
			},
		})
		waitRun(t, k, first.ID, "completed")
		cut := sendOwner(t, k, thread, "再写第二份")
		waitFor(t, "the agent to get the second prompt", func() bool { return len(agent.Logged(t, "session/prompt")) == 2 })
		closeKernel(t, k)

		k = reopen(t, cfg, core.ApprovalRules{})
		defer closeKernel(t, k)
		resumed := waitNewRun(t, k, thread, cut.ID)
		if resumed.Input != api.ResumeInput {
			t.Fatalf("the continuing run's input:\n%s", resumed.Input)
		}
		prompts := agent.Logged(t, "session/prompt")
		if len(prompts) != 3 || prompts[1].Text != "再写第二份" || prompts[2].Text != api.ResumeInput || prompts[2].Session != prompts[0].Session {
			t.Fatalf("prompts = %+v", prompts)
		}
	})

	t.Run("while a call waited for the owner", func(t *testing.T) {
		agent, cfg, k, thread, cut := start(t, acorntest.AgentScript{Turns: []acorntest.AgentTurn{
			{Steps: []acorntest.AgentStep{{Tool: &acorntest.AgentTool{ID: "call_write", Kind: "edit", Title: "Write notes.txt", Write: "notes.txt", Ask: true}}}},
			{Steps: []acorntest.AgentStep{{Say: "接着做完了"}}},
		}})
		waitPendingAction(t, k, cut.ID)
		closeKernel(t, k)

		k = reopen(t, cfg, core.ApprovalRules{})
		defer closeKernel(t, k)
		waitNewRun(t, k, thread, cut.ID)
		prompts := agent.Logged(t, "session/prompt")
		if len(prompts) != 2 || !strings.Contains(prompts[1].Text, "the owner refused none of them") {
			t.Fatalf("the agent is not told the owner never refused the declined call: %+v", prompts)
		}
	})
}
