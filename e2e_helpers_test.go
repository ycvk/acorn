package acorn

import (
	"context"
	"errors"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/ycvk/acorn/acorntest"
	"github.com/ycvk/acorn/api"
	"github.com/ycvk/acorn/config"
	"github.com/ycvk/acorn/core"
)

// serveModel serves model for the test and returns a config that points at
// it, with extra top-level YAML.
func serveModel(t *testing.T, model *acorntest.Model, extra string) *config.Config {
	t.Helper()
	server := httptest.NewServer(model)
	t.Cleanup(server.Close)
	return loadConfig(t, acorntest.WriteConfig(t, server.URL, extra))
}

// sendOwner sends input as the owner's message in a thread with no run going
// and returns the run it starts.
func sendOwner(t *testing.T, k *Kernel, threadID, input string) *api.Run {
	t.Helper()
	sent, err := k.Services().Runs.SendMessage(context.Background(), threadID, input, nil, core.NewActionID())
	if err != nil {
		t.Fatalf("send %q: %v", input, err)
	}
	if sent.Queued != nil {
		t.Fatalf("message %q waits for run %s", input, sent.Run.ID)
	}
	return &sent.Run
}

// newThread creates a thread, in workDir when it is set.
func newThread(t *testing.T, k *Kernel, title, workDir string) string {
	t.Helper()
	thread, err := k.Services().Threads.CreateThread(context.Background(), title, workDir, "")
	if err != nil {
		t.Fatalf("create thread: %v", err)
	}
	return thread.ID
}

func waitRun(t *testing.T, k *Kernel, runID, want string) {
	t.Helper()
	acorntest.WaitRun(t, k.Services().Runs, k.store, runID, want)
}

// decide decides a pending action the way the owner does.
func decide(t *testing.T, k *Kernel, actionID, decision string) {
	t.Helper()
	input := api.PendingActionDecisionInput{Decision: decision, SelectedOptionID: decision}
	if _, err := k.Services().PendingAction.Decide(context.Background(), actionID, input); err != nil {
		t.Fatalf("decide %s: %v", actionID, err)
	}
}

// waitNoCheckpoint waits for a finished run's checkpoint to be gone. The run
// is marked finished first and its checkpoint deleted right after, so the
// status can be read before the checkpoint goes.
func waitNoCheckpoint(t *testing.T, k *Kernel, runID string) {
	t.Helper()
	deadline := time.Now().Add(15 * time.Second)
	for {
		_, present, err := k.store.LoadCheckpoint(context.Background(), runID)
		if err != nil {
			t.Fatalf("load checkpoint of %s: %v", runID, err)
		}
		if !present {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("checkpoint of finished run %s is still present", runID)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// waitRequests waits for the model to have had n requests.
func waitRequests(t *testing.T, model *acorntest.Model, n int) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for len(model.Requests()) < n {
		if time.Now().After(deadline) {
			t.Fatalf("model requests = %d, want %d", len(model.Requests()), n)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// approveShell are the rules of a test whose shell calls wait for the owner.
var approveShell = core.ApprovalRules{Require: []string{"shell"}}

// startApprovalRun drives a run to the tool approval with a first kernel,
// closes it, and returns the run and its pending action.
func startApprovalRun(t *testing.T, cfg *config.Config) (runID, actionID string) {
	t.Helper()
	ctx := context.Background()
	first := openKernel(t, cfg, approveShell)
	run := sendOwner(t, first, newThread(t, first, "approval", ""), "run true")
	waitRun(t, first, run.ID, "interrupted")
	actions, err := first.Services().PendingAction.List(ctx, 10)
	if err != nil || len(actions) != 1 || actions[0].Kind != "tool_approval" || actions[0].RunID != run.ID {
		t.Fatalf("pending actions = %+v, %v", actions, err)
	}
	closeKernel(t, first)
	return run.ID, actions[0].ActionID
}

// shellTrue is a reply calling shell with a command that succeeds.
func shellTrue(callID string) string {
	return acorntest.Call(callID, "shell", map[string]any{"command": "true"})
}

// sendOutcome is where an owner message went: a run started on it, it waits
// for the thread's run, or it was sent before under its client id and went
// to a run then.
type sendOutcome string

const (
	sendStarted  sendOutcome = "started"
	sendQueued   sendOutcome = "queued"
	sendRepeated sendOutcome = "repeated"
)

// sendMessageAs sends the owner's message with files under clientID and
// checks where it went.
func sendMessageAs(t *testing.T, k *Kernel, threadID, clientID, input string, fileIDs []string, want sendOutcome) *api.SentMessage {
	t.Helper()
	sent, err := k.Services().Runs.SendMessage(context.Background(), threadID, input, fileIDs, clientID)
	if err != nil {
		t.Fatalf("send %q in %s: %v", input, threadID, err)
	}
	got := sendStarted
	switch {
	case sent.Queued != nil:
		got = sendQueued
	case sent.Repeat:
		got = sendRepeated
	}
	if got != want {
		t.Fatalf("send %q in %s: %s, want %s (%+v)", input, threadID, got, want, sent)
	}
	return sent
}

// sendMessage sends the owner's message under a new client id and checks
// where it went.
func sendMessage(t *testing.T, k *Kernel, threadID, input string, want sendOutcome) *api.SentMessage {
	t.Helper()
	return sendMessageAs(t, k, threadID, core.NewActionID(), input, nil, want)
}

// threadMessages is a thread's messages and the owner messages that wait
// for its run.
type threadMessages struct {
	Items  []api.Message
	Queued []api.QueuedMessage
}

// listMessages reads a thread the way the thread service lists it.
func listMessages(t *testing.T, k *Kernel, threadID string) threadMessages {
	t.Helper()
	ctx := context.Background()
	items, err := k.Services().Threads.ListMessages(ctx, threadID, 100)
	if err != nil {
		t.Fatalf("messages of %s: %v", threadID, err)
	}
	queued, err := k.Services().Threads.QueuedMessages(ctx, threadID)
	if err != nil {
		t.Fatalf("queued messages of %s: %v", threadID, err)
	}
	return threadMessages{Items: items, Queued: queued}
}

func messageLines(listed threadMessages) []string {
	lines := make([]string, len(listed.Items))
	for i, item := range listed.Items {
		lines[i] = item.Role + ":" + item.Content.Text
	}
	return lines
}

// runEvents reads the events of a run its detail shows.
func runEvents(t *testing.T, k *Kernel, runID string) []api.RunEvent {
	t.Helper()
	detail, err := k.Services().Events.LoadRunEventsForDetail(context.Background(), runID)
	if err != nil {
		t.Fatalf("events of run %s: %v", runID, err)
	}
	return detail.Events
}

// lastOwnerInput is the last user message of a model request.
func lastOwnerInput(request map[string]any) string {
	messages := acorntest.Messages(request)
	for i := len(messages) - 1; i >= 0; i-- {
		if messages[i]["role"] == "user" {
			return acorntest.ContentText(messages[i]["content"])
		}
	}
	return ""
}

// wantErr fails unless err is target.
func wantErr(t *testing.T, what string, err, target error) {
	t.Helper()
	if !errors.Is(err, target) {
		t.Fatalf("%s: err = %v, want %v", what, err, target)
	}
}

// deleteThread deletes a thread the way the owner does.
func deleteThread(t *testing.T, k *Kernel, threadID string) {
	t.Helper()
	if err := k.Services().Threads.DeleteThread(context.Background(), threadID); err != nil {
		t.Fatalf("delete thread %s: %v", threadID, err)
	}
}

// requestImageURLs lists the image URLs a chat completions request sends.
func requestImageURLs(request map[string]any) []string {
	var urls []string
	for _, msg := range acorntest.Messages(request) {
		parts, _ := msg["content"].([]any)
		for _, raw := range parts {
			part, _ := raw.(map[string]any)
			if image, ok := part["image_url"].(map[string]any); ok {
				urls = append(urls, image["url"].(string))
			}
		}
	}
	return urls
}
