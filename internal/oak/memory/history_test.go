package memory

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/ycvk/acorn/internal/core"
	"github.com/ycvk/acorn/internal/history"
	"github.com/ycvk/acorn/internal/oak/domain"
	"github.com/ycvk/acorn/internal/oak/store"
)

// modelSummary is a summary as the model writes it, critical holding the
// critical context.
func modelSummary(critical string) string {
	return `## Goal
(none)

## Constraints and preferences
(none)

## Progress
### Done
(none)
### In progress
(none)
### Blocked
(none)

## Key decisions
(none)

## Next steps
(none)

## Critical context
` + critical
}

// testThreads loads thread history with e writing the summaries.
func testThreads(t *testing.T, e *Engine, db *store.Store) *history.Threads {
	t.Helper()
	threads, err := history.New(history.Config{Store: db, Count: e.cfg.Count, Clock: e.cfg.Clock, Summarize: e.SummarizeThread})
	if err != nil {
		t.Fatal(err)
	}
	return threads
}

func TestHistoryLeavesOutForgottenMessages(t *testing.T) {
	e, db := testEngine(t, &protocolModel{}, 0)
	threads := testThreads(t, e, db)
	ctx := context.Background()
	if _, err := db.CreateSession(ctx, "history", "history"); err != nil {
		t.Fatal(err)
	}
	var last int64
	for i := range 20 {
		m, err := db.AppendSessionMessage(ctx, "history", i+1, "user", fmt.Sprintf("第%d条：请保留完整上下文。", i), "")
		if err != nil {
			t.Fatal(err)
		}
		last = m.ID
	}
	got, err := threads.History(ctx, "", "history", 0, last, 8192)
	if err != nil {
		t.Fatal(err)
	}
	request, err := db.RegisterMemorySource(ctx, core.MemorySource{ID: "forget-history", Kind: "request", ObjectID: "forget-history", Version: "1", Speaker: "owner", Body: "忘记第0条", RecordedAt: e.cfg.Clock()})
	if err != nil {
		t.Fatal(err)
	}
	if _, err = db.ForgetMemory(ctx, domain.MemoryForget{SourceIDs: got.SourceIDs[:1], RequestSourceID: request.ID, Reason: "owner request", Now: e.cfg.Clock()}); err != nil {
		t.Fatal(err)
	}
	visible, err := threads.History(ctx, "", "history", 0, last, 8192)
	if err != nil {
		t.Fatal(err)
	}
	if len(visible.Messages) != 19 || strings.Contains(fmt.Sprint(visible.Messages), "第0条") {
		t.Fatalf("excluded history=%+v", visible)
	}
}

func TestForgettingAFileCallTakesItOutOfTheRebuiltSummary(t *testing.T) {
	ctx := context.Background()
	padding := strings.Repeat("背景材料", 1250)
	e, db := testEngine(t, &protocolModel{}, 0)
	threads := testThreads(t, e, db)
	if _, err := db.CreateSession(ctx, "files-thread", "files"); err != nil {
		t.Fatal(err)
	}
	var ids []int64
	for turn, content := range []string{"把 epub 发给我，再读一下摘要。" + padding, "接着说"} {
		msg, err := db.AppendSessionMessage(ctx, "files-thread", turn+1, "user", content, "")
		if err != nil {
			t.Fatal(err)
		}
		ids = append(ids, msg.ID)
	}
	if err := db.CreateRun(ctx, core.RunCreateParams{RunID: "run-1", SessionID: "files-thread", TurnIndex: 1, Input: "input"}); err != nil {
		t.Fatal(err)
	}
	for i, call := range []struct{ tool, arguments, output string }{
		{"send_file", `{"path":"/home/agent/out/digest.epub"}`, `{"file_id":"f1","name":"digest.epub"}`},
		{"files", `{"action":"read","path":"notes/rss-digest.md"}`, `{"path":"/home/agent/notes/rss-digest.md","content":"digest"}`},
	} {
		id := fmt.Sprintf("run-1-call-%d", i)
		if _, err := db.AppendEvent(ctx, "run-1", "tool.call.started", map[string]any{"tool_call_id": id, "tool_name": call.tool, "arguments": call.arguments}); err != nil {
			t.Fatal(err)
		}
		if _, err := db.AppendEvent(ctx, "run-1", "tool.call.succeeded", map[string]any{"tool_call_id": id, "tool_name": call.tool, "output": call.output}); err != nil {
			t.Fatal(err)
		}
	}
	if _, _, err := db.FinishRun(ctx, core.RunEnd{RunID: "run-1", Status: core.RunStatusSucceeded, Event: "run.completed"}); err != nil {
		t.Fatal(err)
	}
	got, err := threads.History(ctx, "", "files-thread", 0, ids[1], 3000)
	if err != nil || got.Summary == nil || !strings.HasSuffix(got.Summary.Content, "\n\n## Files read\n- /home/agent/out/digest.epub\n- notes/rss-digest.md\n\n## Files changed\n(none)") {
		t.Fatalf("history=%+v err=%v", got.Summary, err)
	}
	calls, err := db.ThreadToolCalls(ctx, "files-thread", ids[0], []string{"files", "send_file"})
	if err != nil || len(calls) != 2 {
		t.Fatalf("calls=%+v err=%v", calls, err)
	}
	request, err := db.RegisterMemorySource(ctx, core.MemorySource{ID: "forget-epub", Kind: "request", ObjectID: "forget-epub", Version: "1", Speaker: "owner", Body: "忘掉发过的 epub", RecordedAt: e.cfg.Clock()})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.ForgetMemory(ctx, domain.MemoryForget{SourceIDs: []string{calls[0].SourceID}, RequestSourceID: request.ID, Reason: "owner request", Now: e.cfg.Clock()}); err != nil {
		t.Fatal(err)
	}
	if hidden, err := db.LoadThreadSummary(ctx, "files-thread"); err != nil || hidden != nil {
		t.Fatalf("summary after forget=%+v err=%v", hidden, err)
	}
	rebuilt, err := threads.History(ctx, "", "files-thread", 0, ids[1], 3000)
	if err != nil || rebuilt.Summary == nil {
		t.Fatalf("rebuilt=%+v err=%v", rebuilt, err)
	}
	if want := "\n\n## Files read\n- notes/rss-digest.md\n\n## Files changed\n(none)"; !strings.HasSuffix(rebuilt.Summary.Content, want) || slices.Contains(rebuilt.Summary.SourceIDs, calls[0].SourceID) {
		t.Fatalf("rebuilt summary=%+v", rebuilt.Summary)
	}
}
