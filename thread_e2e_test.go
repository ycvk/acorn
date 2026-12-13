package acorn

import (
	"context"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/ycvk/acorn/acorntest"
	"github.com/ycvk/acorn/api"
	"github.com/ycvk/acorn/core"
)

// The owner writes and the agent answers after a command; the thread lists
// the owner's message and the reply, which carries the command as a step
// with how it went.
func TestTheReplyCarriesItsToolSteps(t *testing.T) {
	model := acorntest.NewModel(
		acorntest.Call("look", "shell", map[string]any{"command": "printf ok"}),
		acorntest.Call("broken", "files", map[string]any{"action": "read", "path": "missing.css"}),
		acorntest.Answer("看完了。"),
	)
	k := openKernel(t, serveModel(t, model, ""), core.ApprovalRules{})
	defer closeKernel(t, k)
	thread := newThread(t, k, "登录页", "")
	run := sendOwner(t, k, thread, "看看登录页")
	waitRun(t, k, run.ID, "completed")

	listed := listMessages(t, k, thread)
	if got := messageLines(listed); !slices.Equal(got, []string{"user:看看登录页", "assistant:看完了。"}) {
		t.Fatalf("messages = %v", got)
	}
	reply := listed.Items[1]
	var steps []string
	for _, step := range reply.Steps {
		steps = append(steps, step.CallID+" "+step.ToolName+" "+step.Outcome)
	}
	if want := []string{"look shell " + api.ToolStepSucceeded, "broken files " + api.ToolStepFailed}; reply.RunID != run.ID || !slices.Equal(steps, want) {
		t.Fatalf("reply of run %s = steps %v, want %v of run %s", reply.RunID, steps, want, run.ID)
	}
	if result, ok := acorntest.ToolResult(model.Request(1), "look"); !ok || !strings.Contains(result, "ok") {
		t.Fatalf("the model saw no result of the command: %q", result)
	}
}

// ownerTurn writes a finished turn in a thread and returns the source of
// the owner's message.
func ownerTurn(t *testing.T, k *Kernel, threadID, runID, said string) string {
	t.Helper()
	ctx := context.Background()
	if _, err := k.store.CreateSession(ctx, threadID, said); err != nil {
		t.Fatal(err)
	}
	if err := k.store.CreateRun(ctx, core.RunCreateParams{RunID: runID, SessionID: threadID, TurnIndex: 1, Input: said}); err != nil {
		t.Fatal(err)
	}
	message, err := k.store.AppendSessionMessage(ctx, threadID, 1, "user", said, runID)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := k.store.FinishRun(ctx, core.RunEnd{RunID: runID, Status: core.RunStatusSucceeded, Output: "记住了", Event: "run.completed"}); err != nil {
		t.Fatal(err)
	}
	return "message:" + strconv.FormatInt(message.ID, 10)
}

// Deleting a thread takes its runs away and forgets what the owner said in
// it, through the product's forgetting; the other threads stay.
func TestDeletingAThreadForgetsItsSources(t *testing.T) {
	k := openKernel(t, loadConfig(t, acorntest.WriteConfig(t, "http://127.0.0.1:1", "")), core.ApprovalRules{})
	defer closeKernel(t, k)
	ctx := context.Background()
	gone := ownerTurn(t, k, "session-tea", "run-tea", "我只喝乌龙茶")
	kept := ownerTurn(t, k, "session-run", "run-run", "我每周跑三次步")

	deleteThread(t, k, "session-tea")
	_, err := k.Services().Threads.GetThread(ctx, "session-tea")
	wantErr(t, "read the deleted thread", err, core.ErrSessionNotFound)
	if _, err := k.store.LoadRun(ctx, "run-tea"); err == nil {
		t.Fatal("the deleted thread's run is still stored")
	}
	exclusion, err := k.store.MemoryExclusions(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(exclusion.SourceIDs, gone) || slices.Contains(exclusion.SourceIDs, kept) {
		t.Fatalf("excluded sources = %v, want %s and not %s", exclusion.SourceIDs, gone, kept)
	}
	if _, err := k.Services().Threads.GetThread(ctx, "session-run"); err != nil {
		t.Fatalf("the other thread: %v", err)
	}
	wantErr(t, "delete the thread again", k.Services().Threads.DeleteThread(ctx, "session-tea"), core.ErrSessionNotFound)
}
