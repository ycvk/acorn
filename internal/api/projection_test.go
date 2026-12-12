package api

import (
	"errors"
	"strings"
	"testing"

	"github.com/ycvk/acorn/internal/core"
)

// Every pending action kind reaches the interface as <kind>.pending and
// <kind>.decided live events.
func TestEveryPendingActionKindHasLiveEvents(t *testing.T) {
	for _, kind := range []core.PendingActionKind{core.PendingActionKindElicitation, core.PendingActionKindOperatorQuestion, core.PendingActionKindToolApproval} {
		for _, suffix := range []string{".pending", ".decided"} {
			if !(RuntimeEvents{}).Live(string(kind) + suffix) {
				t.Fatalf("pending action kind %q has no live %s event", kind, suffix)
			}
		}
	}
}

func TestProjectToolApprovalEvents(t *testing.T) {
	pending, err := ProjectRunEvent(core.EventRecord{RunID: "run_1", Sequence: 3, Kind: "tool_approval.pending", Payload: map[string]any{
		"action_id": "action_00000000000000a1", "tool_name": "browser", "arguments": `{"url":"https://example.com"}`,
	}}, RuntimeEvents{})
	if err != nil {
		t.Fatalf("project pending: %v", err)
	}
	if got := pending.Data.(ToolApprovalData); got.ActionID != "action_00000000000000a1" || got.ToolName != "browser" || got.Arguments != `{"url":"https://example.com"}` {
		t.Fatalf("pending data = %+v", got)
	}
	decided, err := ProjectRunEvent(core.EventRecord{RunID: "run_1", Sequence: 4, Kind: "tool_approval.decided", Payload: map[string]any{
		"action_id": "action_00000000000000a1", "decision": "decline",
	}}, RuntimeEvents{})
	if err != nil {
		t.Fatalf("project decided: %v", err)
	}
	if got := decided.Data.(ToolApprovalData); got.ActionID != "action_00000000000000a1" || got.Decision != "decline" {
		t.Fatalf("decided data = %+v", got)
	}
}

func TestProjectSubRunUpdatedEvent(t *testing.T) {
	long := strings.Repeat("要点", 400)
	updated, err := ProjectRunEvent(core.EventRecord{RunID: "run_1", Sequence: 7, Kind: core.EventSubRunUpdated, Payload: map[string]any{
		"task": float64(2), "attempt": float64(1), "state": "reported", "objective": "读 B:\n https://example.com/b", "summary": long,
	}}, RuntimeEvents{})
	if err != nil {
		t.Fatalf("project sub_run.updated: %v", err)
	}
	got := updated.Data.(SubRunData)
	if got.Task != 2 || got.Attempt != 1 || got.State != "reported" || got.Objective != "读 B: https://example.com/b" || got.Summary != Clip(long, subRunSummaryRunes) || got.Error != "" {
		t.Fatalf("sub-run = %+v", got)
	}
	for _, payload := range []map[string]any{
		{"attempt": float64(1), "state": "running", "objective": "x"},
		{"task": float64(1), "attempt": float64(1), "state": "redo", "objective": "x"},
		{"task": 1.5, "attempt": float64(1), "state": "running", "objective": "x"},
	} {
		if _, err := ProjectRunEvent(core.EventRecord{RunID: "run_1", Sequence: 8, Kind: core.EventSubRunUpdated, Payload: payload}, RuntimeEvents{}); !errors.Is(err, ErrClientProjectionFailed) {
			t.Fatalf("payload %v err = %v", payload, err)
		}
	}
}
