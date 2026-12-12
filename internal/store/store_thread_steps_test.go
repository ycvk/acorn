package store

import (
	"context"
	"path/filepath"
	"slices"
	"testing"

	"github.com/ycvk/acorn/internal/core"
)

func TestLatestRepliesAndStepEvents(t *testing.T) {
	ctx := context.Background()
	store, err := Open(filepath.Join(t.TempDir(), "state"))
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })

	for _, id := range []string{"session_a", "session_b", "session_empty"} {
		if _, err := store.CreateSession(ctx, id, id); err != nil {
			t.Fatalf("create %s: %v", id, err)
		}
	}
	if err := store.CreateRun(ctx, core.RunCreateParams{RunID: "run_a", SessionID: "session_a", TurnIndex: 1, Input: "find it"}); err != nil {
		t.Fatalf("create run: %v", err)
	}
	for _, m := range []struct{ session, role, content, run string }{
		{"session_a", "user", "find it", "run_a"},
		{"session_a", "assistant", "found it", "run_a"},
		{"session_a", "wake", "[night 2026-10-11] night reflection", ""},
		{"session_b", "user", "only a question", ""},
		{"session_b", "assistant", "", ""},
	} {
		if _, err := store.AppendSessionMessage(ctx, m.session, 1, m.role, m.content, m.run); err != nil {
			t.Fatalf("append message: %v", err)
		}
	}

	replies, err := store.LoadLatestRepliesForSessions(ctx, []string{"session_a", "session_b", "session_empty", "session_a", " "})
	if err != nil {
		t.Fatalf("latest replies: %v", err)
	}
	if len(replies) != 2 || replies["session_a"].Content != "found it" || replies["session_a"].Role != "assistant" || replies["session_b"].Content != "only a question" {
		t.Fatalf("replies = %+v", replies)
	}

	for _, e := range []struct {
		kind    string
		payload map[string]any
	}{
		{"tool.call.started", map[string]any{"tool_call_id": "call_1", "tool_name": "web_search", "arguments": `{"query":"go 1.28"}`}},
		{"assistant.delta", map[string]any{"assistant_delta": map[string]any{"delta": "x"}}},
		{"tool.call.succeeded", map[string]any{"tool_call_id": "call_1", "tool_name": "web_search", "output": "results"}},
		{"model.usage", map[string]any{"total_tokens": 10}},
		{core.EventPlanUpdated, map[string]any{"steps": []any{map[string]any{"label": "找", "status": "done"}, map[string]any{"label": "答", "status": "running"}}}},
		{"tool_approval.pending", map[string]any{"action_id": "action_1", "tool_name": "shell"}},
		{"run.interrupted", map[string]any{}},
		{"tool_approval.decided", map[string]any{"action_id": "action_1", "decision": "accept"}},
		{"run.failed", map[string]any{"error": "the model failed"}},
	} {
		if _, err := store.AppendEvent(ctx, "run_a", e.kind, e.payload); err != nil {
			t.Fatalf("append %s: %v", e.kind, err)
		}
	}
	events, err := store.LoadStepEvents(ctx, []string{"run_a", "run_missing"})
	if err != nil {
		t.Fatalf("step events: %v", err)
	}
	var kinds []string
	for _, event := range events["run_a"] {
		kinds = append(kinds, event.Kind)
	}
	want := []string{"tool.call.started", "tool.call.succeeded", core.EventPlanUpdated, "tool_approval.pending", "tool_approval.decided", "run.failed"}
	if len(events) != 1 || !slices.Equal(kinds, want) || events["run_a"][0].RunID != "run_a" {
		t.Fatalf("events = %+v", events)
	}
}
