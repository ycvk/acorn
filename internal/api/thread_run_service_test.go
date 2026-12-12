package api

import (
	"errors"
	"testing"
	"time"

	"github.com/ycvk/acorn/internal/core"
)

func TestThreadMessageAndRunServices(t *testing.T) {
	fixture := &hotPathFixture{
		thread: Thread{
			ID:        "thread_1",
			Title:     "Inspect repo",
			CreatedAt: time.Date(2026, 5, 2, 10, 0, 0, 0, time.UTC),
			UpdatedAt: time.Date(2026, 5, 2, 10, 1, 0, 0, time.UTC),
			State:     "new",
		},
		message: Message{
			ID:       "7",
			ThreadID: "thread_1",
			Role:     "user",
			Content: MessageContent{
				Type: "text",
				Text: "look around",
			},
			CreatedAt: time.Date(2026, 5, 2, 10, 2, 0, 0, time.UTC),
		},
		run: Run{
			ID:        "run_1",
			ThreadID:  "thread_1",
			Status:    "running",
			CreatedAt: time.Date(2026, 5, 2, 10, 3, 0, 0, time.UTC),
		},
	}
	threads, runs, _ := newClientHotPathServices(fixture)
	ctx := t.Context()

	listed, err := threads.ListThreads(ctx, 100)
	if err != nil || len(listed) != 1 || listed[0].ID != "thread_1" {
		t.Fatalf("threads = %#v, %v", listed, err)
	}

	thread, err := threads.CreateThread(ctx, " Inspect repo ", "")
	if err != nil || thread.ID != "thread_1" || thread.Title != "Inspect repo" || thread.State != "new" {
		t.Fatalf("created thread = %#v, %v", thread, err)
	}
	if fixture.createThreadTitle != "Inspect repo" {
		t.Fatalf("create thread title = %q, want trimmed title", fixture.createThreadTitle)
	}
	if _, err := threads.GetThread(ctx, "thread_1"); err != nil {
		t.Fatal(err)
	}
	if _, err := threads.UpdateThread(ctx, "thread_1", " New title "); err != nil {
		t.Fatal(err)
	}
	if fixture.updateThreadID != "thread_1" || fixture.updateThreadTitle != "New title" {
		t.Fatalf("unexpected update: id=%q title=%q", fixture.updateThreadID, fixture.updateThreadTitle)
	}

	if err := threads.DeleteThread(ctx, "thread_1"); !errors.Is(err, core.ErrThreadBusy) || fixture.deleteThreadID != "" {
		t.Fatalf("delete a thread with a running run: err = %v deleted=%q", err, fixture.deleteThreadID)
	}
	fixture.run.Status = "completed"
	err = threads.DeleteThread(ctx, "thread_1")
	fixture.run.Status = "running"
	if err != nil || fixture.deleteThreadID != "thread_1" {
		t.Fatalf("delete thread: err = %v deleted=%q", err, fixture.deleteThreadID)
	}

	messages, err := threads.ListMessages(ctx, "thread_1", 100)
	if err != nil || len(messages) != 1 || messages[0].ID != "7" {
		t.Fatalf("messages = %#v, %v", messages, err)
	}

	for _, refused := range []struct{ input, clientID string }{{" ", "c1"}, {"hi", ""}, {"hi", "c 1"}} {
		if _, err := runs.SendMessage(ctx, "thread_1", refused.input, nil, refused.clientID); !errors.Is(err, ErrInvalidRequest) {
			t.Fatalf("send %q under %q err = %v", refused.input, refused.clientID, err)
		}
	}
	sent, err := runs.SendMessage(ctx, "thread_1", " look around ", nil, "c1")
	if err != nil || sent.Run.ID != "run_1" || sent.Run.ThreadID != "thread_1" || sent.Run.Status != "running" || sent.Queued != nil || sent.Repeat {
		t.Fatalf("sent = %#v, %v", sent, err)
	}
	if fixture.createRunThreadID != "thread_1" || fixture.createMessageThreadID != "thread_1" || fixture.createMessageContent != "look around" {
		t.Fatalf("unexpected send: thread=%q message thread=%q content=%q", fixture.createRunThreadID, fixture.createMessageThreadID, fixture.createMessageContent)
	}
	if _, err := runs.GetRun(ctx, "run_1"); err != nil {
		t.Fatal(err)
	}
}
