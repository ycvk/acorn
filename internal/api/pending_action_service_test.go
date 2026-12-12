package api

import (
	"errors"
	"testing"
	"time"

	"github.com/ycvk/acorn/internal/core"
)

func TestDecidePendingAction(t *testing.T) {
	fixture := &pendingActionFixture{
		record: core.PendingActionRecord{
			ActionID: "action_1",
			RunID:    "run_1",
			Status:   core.PendingActionStatusPending,
		},
	}
	decided, err := newPendingActionTestService(fixture).Decide(t.Context(), "action_1", PendingActionDecisionInput{Decision: " accept "})
	if err != nil {
		t.Fatal(err)
	}
	if fixture.actionID != "action_1" || fixture.decision.Decision != "accept" {
		t.Fatalf("unexpected decide call: action=%q decision=%#v", fixture.actionID, fixture.decision)
	}
	if decided.ActionID != "action_1" || decided.RunID != "run_1" || decided.Status != core.PendingActionStatusApproved || decided.DecisionJSON != `{"action":"accept"}` {
		t.Fatalf("decided = %#v", decided)
	}
}

func TestPendingActionListAndDetail(t *testing.T) {
	summary := PendingActionSummary{
		ActionID: "action_1",
		RunID:    "run_1",
		ThreadID: "thread_1",
		Kind:     "elicitation",
		Status:   "pending",
		Title:    "Approval required",
		Body:     "Allow Acorn to continue?",
		Options: []PendingActionOption{
			{ID: "accept", Label: "Accept"},
			{ID: "decline", Label: "Decline"},
		},
		CreatedAt: time.Date(2026, 5, 15, 10, 0, 0, 0, time.UTC),
	}
	fixture := &pendingActionFixture{
		summaries: []PendingActionSummary{summary},
		detail: &PendingActionDetail{
			PendingActionSummary: summary,
			Payload:              map[string]any{"message": "Allow Acorn to continue?"},
			Reason:               "needs owner approval",
			Rule:                 "approval.require",
		},
	}
	actions := newPendingActionTestService(fixture)

	listed, err := actions.List(t.Context(), 5)
	if err != nil || fixture.listLimit != 5 || len(listed) != 1 || listed[0].ActionID != "action_1" {
		t.Fatalf("list limit %d = %#v, %v", fixture.listLimit, listed, err)
	}
	detail, err := actions.Get(t.Context(), "action_1")
	if err != nil || detail.ActionID != "action_1" || detail.Payload["message"] != "Allow Acorn to continue?" || detail.Reason != "needs owner approval" {
		t.Fatalf("detail = %#v, %v", detail, err)
	}
	if fixture.getActionID != "action_1" {
		t.Fatalf("get action id = %q, want action_1", fixture.getActionID)
	}
}

func TestDecidePendingActionRejectsAnUnnamedOrUnknownDecision(t *testing.T) {
	for _, decision := range []string{"", "  ", "maybe"} {
		fixture := &pendingActionFixture{}
		_, err := newPendingActionTestService(fixture).Decide(t.Context(), "action_1", PendingActionDecisionInput{Decision: decision})
		if !errors.Is(err, ErrPendingActionDecisionInvalid) {
			t.Fatalf("decision %q err = %v", decision, err)
		}
		if fixture.actionID != "" {
			t.Fatalf("decision %q reached the store: action=%q", decision, fixture.actionID)
		}
	}
}
