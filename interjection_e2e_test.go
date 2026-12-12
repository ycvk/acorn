package acorn

import (
	"context"
	"slices"
	"testing"

	"github.com/ycvk/acorn/acorntest"
	"github.com/ycvk/acorn/api"
	"github.com/ycvk/acorn/core"
)

// TestOwnerMessagesReachTheRunningRun has the owner write while the agent
// works. The message waits, the run takes it before its next model call, and
// the model sees it after the tool result. A message sent while the agent
// writes its last reply waits for that run to end; the run that then starts
// on it is named by the first run's terminal event and sees the reply before
// the message.
func TestOwnerMessagesReachTheRunningRun(t *testing.T) {
	provider := acorntest.NewModel(
		acorntest.Call("look", "shell", map[string]any{"command": "printf sunny"}),
		acorntest.Answer("上海今天晴，18 到 24 度。"),
		acorntest.Answer("明天多云，16 到 21 度。"),
	)
	releaseWork, releaseReply := provider.Hold(0), provider.Hold(1)
	defer releaseReply()
	defer releaseWork()
	cfg := serveModel(t, provider, "")
	ctx := context.Background()
	c := openKernel(t, cfg, core.ApprovalRules{})
	defer closeKernel(t, c)
	thread := newThread(t, c, "天气", "")

	started := sendMessage(t, c, thread, "查一下上海天气", sendStarted)
	waitRequests(t, provider, 1)

	waiting := sendMessage(t, c, thread, "只要气温就行", sendQueued)
	if waiting.Run.ID != started.Run.ID || waiting.Run.Status != "running" || waiting.Queued == nil || waiting.Queued.Text != "只要气温就行" {
		t.Fatalf("waiting message = %+v, want it queued for run %s", waiting, started.Run.ID)
	}
	listed := listMessages(t, c, thread)
	if got := messageLines(listed); !slices.Equal(got, []string{"user:查一下上海天气"}) || len(listed.Queued) != 1 || listed.Queued[0].ID != waiting.Queued.ID {
		t.Fatalf("while it waits: messages = %v, queued = %+v", got, listed.Queued)
	}

	releaseWork()
	waitRequests(t, provider, 2)
	messages := acorntest.Messages(provider.Request(1))
	tool := slices.IndexFunc(messages, func(m map[string]any) bool { return m["role"] == "tool" })
	owner := slices.IndexFunc(messages, func(m map[string]any) bool {
		return m["role"] == "user" && acorntest.ContentText(m["content"]) == "只要气温就行"
	})
	if tool < 0 || owner < tool {
		t.Fatalf("the model call after the tool result sends the owner's message at %d, tool result at %d", owner, tool)
	}

	late := sendMessage(t, c, thread, "那明天呢", sendQueued)
	if late.Run.ID != started.Run.ID || late.Queued == nil {
		t.Fatalf("late message = %+v", late)
	}
	releaseReply()
	waitRun(t, c, started.Run.ID, "completed")

	var next string
	var taken []string
	for _, event := range runEvents(t, c, started.Run.ID) {
		switch data := event.Data.(type) {
		case api.RunInputData:
			taken = append(taken, data.QueuedID+":"+data.Text)
		case api.RunCompletedData:
			next = data.NextRunID
		}
	}
	if !slices.Equal(taken, []string{waiting.Queued.ID + ":只要气温就行"}) || next == "" {
		t.Fatalf("run events: taken = %v, next run = %q", taken, next)
	}
	waitRun(t, c, next, "completed")
	if got := lastOwnerInput(provider.Request(2)); got != "那明天呢" {
		t.Fatalf("the next run's input = %q", got)
	}

	listed = listMessages(t, c, thread)
	want := []string{"user:查一下上海天气", "user:只要气温就行", "assistant:上海今天晴，18 到 24 度。", "user:那明天呢", "assistant:明天多云，16 到 21 度。"}
	if got := messageLines(listed); !slices.Equal(got, want) || len(listed.Queued) != 0 {
		t.Fatalf("messages = %v, queued = %+v", got, listed.Queued)
	}
	if listed.Items[1].RunID != started.Run.ID || listed.Items[3].RunID != next {
		t.Fatalf("message runs = %s, %s; want %s, %s", listed.Items[1].RunID, listed.Items[3].RunID, started.Run.ID, next)
	}
	// What the owner said mid-run is a source of the run that took it.
	sources, err := c.store.RunMemorySources(ctx, started.Run.ID)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.ContainsFunc(sources, func(s core.MemorySource) bool { return s.ID == "message:"+listed.Items[1].ID && s.Speaker == "owner" }) {
		t.Fatalf("run sources = %+v", sources)
	}
}

// An interface sends a message again under its client id when it did not get
// the answer to the first send. The thread keeps one copy and the answer names
// the run the first send went to.
func TestAMessageSentAgainUnderItsClientIDIsKeptOnce(t *testing.T) {
	provider := acorntest.NewModel(acorntest.Answer("上海今天晴。"))
	c := openKernel(t, serveModel(t, provider, ""), core.ApprovalRules{})
	defer closeKernel(t, c)
	thread := newThread(t, c, "天气", "")
	first := sendMessageAs(t, c, thread, "draft-1", "查一下上海天气", nil, sendStarted)
	waitRequests(t, provider, 1)
	again := sendMessageAs(t, c, thread, "draft-1", "查一下上海天气", nil, sendRepeated)
	if again.Run.ID != first.Run.ID {
		t.Fatalf("sent again = %+v, want run %s", again, first.Run.ID)
	}
	listed := listMessages(t, c, thread)
	var owner int
	for _, line := range messageLines(listed) {
		if line == "user:查一下上海天气" {
			owner++
		}
	}
	if owner != 1 || len(listed.Queued) != 0 {
		t.Fatalf("messages = %v, queued = %+v", messageLines(listed), listed.Queued)
	}
}
