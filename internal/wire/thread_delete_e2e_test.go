package wire

import (
	"context"
	"net/http/httptest"
	"slices"
	"strconv"
	"testing"
	"time"

	"github.com/ycvk/acorn/internal/core"
	"github.com/ycvk/acorn/internal/oak/domain"
)

// ownerSaid writes a finished turn in a thread and a fact drawn from what the
// owner said in it.
func ownerSaid(t *testing.T, c *Container, threadID, runID, said, fact string) domain.MemoryRecord {
	t.Helper()
	ctx := context.Background()
	if _, err := c.store.CreateSession(ctx, threadID, said); err != nil {
		t.Fatal(err)
	}
	if err := c.store.CreateRun(ctx, core.RunCreateParams{RunID: runID, SessionID: threadID, TurnIndex: 1, Input: said}); err != nil {
		t.Fatal(err)
	}
	message, err := c.store.AppendSessionMessage(ctx, threadID, 1, "user", said, runID)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := c.store.FinishRun(ctx, core.RunEnd{RunID: runID, Status: core.RunStatusSucceeded, Output: "记住了", Error: "", Event: "run.completed"}); err != nil {
		t.Fatal(err)
	}
	records, err := c.store.CommitMemory(ctx, domain.MemoryMutation{Now: time.Now(), Changes: []domain.MemoryChange{{Draft: domain.MemoryDraft{Kind: "fact", Content: fact, Evidence: []domain.MemoryEvidence{{SourceID: "message:" + strconv.FormatInt(message.ID, 10), Quote: said, Relation: "supports"}}}, Reason: "owner statement"}}})
	if err != nil {
		t.Fatal(err)
	}
	return records[0]
}

func TestDeletingAThreadForgetsIt(t *testing.T) {
	server := httptest.NewServer(&fakeOpenAI{})
	defer server.Close()
	c, err := NewContainer(context.Background(), writeTestConfig(t, server.URL, ""), Options{})
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	services := c.Services()
	ctx := context.Background()

	gone := ownerSaid(t, c, "session-tea", "run-tea", "我只喝乌龙茶", "只喝乌龙茶")
	kept := ownerSaid(t, c, "session-run", "run-run", "我每周跑三次步", "每周跑三次步")

	if err := services.Threads.DeleteThread(ctx, "session-tea"); err != nil {
		t.Fatalf("delete thread: %v", err)
	}

	_, err = services.Threads.GetThread(ctx, "session-tea")
	wantErr(t, "read the deleted thread", err, core.ErrSessionNotFound)
	list, err := services.Memories.List(ctx, "", "", 50)
	if err != nil {
		t.Fatal(err)
	}
	if got := memoryIDs(list); !slices.Equal(got, []string{kept.ID}) {
		t.Fatalf("memories after deleting the thread = %v, want only %s (forgot %s)", got, kept.ID, gone.ID)
	}
	wantMemoryGone(t, c, gone.ID)
	if _, err := c.store.LoadRun(context.Background(), "run-tea"); err == nil {
		t.Fatal("the deleted thread's run is still stored")
	}
	exclusion, err := c.store.MemoryExclusions(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(exclusion.RecordIDs, gone.ID) || slices.Contains(exclusion.RecordIDs, kept.ID) {
		t.Fatalf("excluded records = %v", exclusion.RecordIDs)
	}
	wantErr(t, "delete the thread again", services.Threads.DeleteThread(ctx, "session-tea"), core.ErrSessionNotFound)
}
