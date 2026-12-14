package api

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/ycvk/acorn/core"
)

type PendingActionSummary struct {
	ActionID  string
	RunID     string
	ThreadID  string
	Kind      string
	Status    string
	Title     string
	Body      string
	Options   []PendingActionOption
	CreatedAt time.Time
	// ToolName and ToolSummary describe a tool approval: which tool, and what
	// its call is about. Review writes a summary that says what the call does
	// and why it waits; otherwise it comes from the arguments.
	ToolName    string
	ToolSummary string
	// AllowFreeform is set on operator questions that take a typed answer.
	AllowFreeform bool
}

type PendingActionOption struct {
	ID          string
	Label       string
	Description string
}

// listPendingActionSummaries lists up to limit pending actions with the runs
// they belong to.
func listPendingActionSummaries(ctx context.Context, store core.SessionStore, limit int) ([]PendingActionSummary, error) {
	records, err := store.ListPendingActions(ctx, limit)
	if err != nil {
		return nil, err
	}
	items := make([]PendingActionSummary, 0, len(records))
	for _, record := range records {
		run, err := store.LoadRun(ctx, record.RunID)
		if err != nil {
			return nil, err
		}
		summary, err := buildPendingActionSummary(record, *run)
		if err != nil {
			return nil, err
		}
		items = append(items, summary)
	}
	return items, nil
}

func buildPendingActionSummary(record core.PendingActionRecord, run core.RunRecord) (PendingActionSummary, error) {
	if record.Status != core.PendingActionStatusPending {
		return PendingActionSummary{}, fmt.Errorf("%w: unsupported pending action status %q", ErrClientProjectionFailed, record.Status)
	}
	switch record.Kind {
	case core.PendingActionKindElicitation, core.PendingActionKindToolApproval:
		return buildAcceptDeclinePendingActionSummary(record, run)
	case core.PendingActionKindOperatorQuestion:
		return buildOperatorQuestionPendingActionSummary(record, run)
	default:
		return PendingActionSummary{}, fmt.Errorf("%w: unsupported pending action kind %q", ErrClientProjectionFailed, record.Kind)
	}
}

func buildAcceptDeclinePendingActionSummary(record core.PendingActionRecord, run core.RunRecord) (PendingActionSummary, error) {
	body, err := pendingActionBody(record)
	if err != nil {
		return PendingActionSummary{}, err
	}
	title := strings.TrimSpace(record.Subject)
	if title == "" {
		title = "Approval required"
	}
	summary := PendingActionSummary{
		ActionID: record.ActionID,
		RunID:    record.RunID,
		ThreadID: run.SessionID,
		Kind:     string(record.Kind),
		Status:   string(record.Status),
		Title:    title,
		Body:     body,
		Options: []PendingActionOption{
			{ID: "accept", Label: "Accept"},
			{ID: "decline", Label: "Decline"},
		},
		CreatedAt: record.CreatedAt,
	}
	if record.Kind == core.PendingActionKindToolApproval {
		payload, err := pendingActionPayload(record)
		if err != nil {
			return PendingActionSummary{}, err
		}
		summary.ToolName = topLevelString(payload, "tool_name")
		summary.ToolSummary = toolCallSummary(topLevelString(payload, "arguments"))
		if reviewed := topLevelString(payload, "summary"); reviewed != "" {
			summary.ToolSummary = Clip(reviewed, reviewSummaryRunes)
		}
	}
	return summary, nil
}

func buildOperatorQuestionPendingActionSummary(record core.PendingActionRecord, run core.RunRecord) (PendingActionSummary, error) {
	payload, err := operatorQuestionPayload(record)
	if err != nil {
		return PendingActionSummary{}, err
	}
	title := strings.TrimSpace(record.Subject)
	if title == "" {
		title = "Operator question"
	}
	return PendingActionSummary{
		ActionID:      record.ActionID,
		RunID:         record.RunID,
		ThreadID:      run.SessionID,
		Kind:          string(record.Kind),
		Status:        string(record.Status),
		Title:         title,
		Body:          strings.TrimSpace(payload.Question),
		Options:       pendingActionOptionsFromEventOptions(payload.Options),
		CreatedAt:     record.CreatedAt,
		AllowFreeform: payload.AllowFreeform,
	}, nil
}

func pendingActionBody(record core.PendingActionRecord) (string, error) {
	payload, err := pendingActionPayload(record)
	if err != nil {
		return "", err
	}
	message, ok := payload["message"].(string)
	if !ok {
		return "", nil
	}
	return strings.TrimSpace(message), nil
}

func pendingActionPayload(record core.PendingActionRecord) (map[string]any, error) {
	raw := strings.TrimSpace(record.PayloadJSON)
	if raw == "" {
		return map[string]any{}, nil
	}
	var payload map[string]any
	if err := json.Unmarshal([]byte(raw), &payload); err != nil {
		return nil, fmt.Errorf("%w: pending action %s payload_json: %w", ErrClientProjectionFailed, record.ActionID, err)
	}
	return payload, nil
}

func operatorQuestionPayload(record core.PendingActionRecord) (core.OperatorQuestionPayload, error) {
	raw := strings.TrimSpace(record.PayloadJSON)
	if raw == "" {
		return core.OperatorQuestionPayload{}, fmt.Errorf("%w: pending action %s payload_json is empty", ErrClientProjectionFailed, record.ActionID)
	}
	var payload core.OperatorQuestionPayload
	if err := json.Unmarshal([]byte(raw), &payload); err != nil {
		return core.OperatorQuestionPayload{}, fmt.Errorf("%w: pending action %s payload_json: %w", ErrClientProjectionFailed, record.ActionID, err)
	}
	if strings.TrimSpace(payload.Question) == "" {
		return core.OperatorQuestionPayload{}, fmt.Errorf("%w: pending action %s operator question is empty", ErrClientProjectionFailed, record.ActionID)
	}
	return payload, nil
}

// pendingActionOptionsFromEventOptions never returns nil: options is a
// required array in the contract, empty for a freeform-only question.
func pendingActionOptionsFromEventOptions(items []core.PendingActionOption) []PendingActionOption {
	out := make([]PendingActionOption, 0, len(items))
	for _, item := range items {
		out = append(out, PendingActionOption{
			ID:          strings.TrimSpace(item.ID),
			Label:       strings.TrimSpace(item.Label),
			Description: strings.TrimSpace(item.Description),
		})
	}
	return out
}
