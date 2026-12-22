package api

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"

	"github.com/ycvk/acorn/core"
)

var liveRunEventKinds = []string{
	"run.started",
	"assistant.delta",
	"run.completed",
	"run.failed",
	"run.interrupted",
	"run.resume_requested",
	"run.input",
	"elicitation.pending",
	"elicitation.decided",
	"operator_question.pending",
	"operator_question.decided",
	"tool_approval.pending",
	"tool_approval.decided",
	"tool.call.started",
	"tool.call.succeeded",
	"tool.call.failed",
	core.EventSubRunUpdated,
	core.EventPlanUpdated,
}

// RunEventProjection says which run events clients are shown and what each
// shows.
type RunEventProjection interface {
	Live(kind string) bool
	Data(kind string, payload map[string]any) (any, error)
}

// RuntimeEvents is the projection of the events the runtime records.
type RuntimeEvents struct{}

// Live reports whether clients are shown events of kind.
func (RuntimeEvents) Live(kind string) bool {
	return slices.Contains(liveRunEventKinds, kind)
}

// Kinds lists the kinds of events clients are shown.
func (RuntimeEvents) Kinds() []string {
	return slices.Clone(liveRunEventKinds)
}

// Data maps a live event kind and payload to a typed client data struct.
func (RuntimeEvents) Data(kind string, payload map[string]any) (any, error) {
	return runEventData(kind, payload)
}

// ProjectRunEvent converts an EventRecord into the client run event contract.
func ProjectRunEvent(record core.EventRecord, projection RunEventProjection) (RunEvent, error) {
	payload, ok := record.Payload.(map[string]any)
	if !ok {
		return RunEvent{}, projectionError("run event payload must be object: run_id=%s sequence=%d kind=%s", record.RunID, record.Sequence, record.Kind)
	}
	if !projection.Live(record.Kind) {
		return RunEvent{}, projectionError("event %q is diagnostic-only and not part of the live client contract", record.Kind)
	}
	projected, err := projection.Data(record.Kind, payload)
	if err != nil {
		return RunEvent{}, err
	}
	return RunEvent{
		EventID: fmt.Sprintf("%s:%d", record.RunID, record.Sequence),
		RunID:   record.RunID,
		Seq:     record.Sequence,
		TS:      record.CreatedAt,
		Type:    record.Kind,
		Data:    projected,
	}, nil
}

// runEventData maps a live event kind and payload to a typed client data
// struct.
func runEventData(kind string, payload map[string]any) (any, error) {
	switch kind {
	case "run.started":
		return RunStartedData{Input: topLevelString(payload, "input")}, nil
	case "assistant.delta":
		value, ok := objectField(payload, "assistant_delta")
		if !ok {
			return nil, projectionError("assistant.delta payload missing assistant_delta object")
		}
		return AssistantDeltaData{AssistantDelta: value}, nil
	case "run.completed":
		value, _ := objectField(payload, "message")
		return RunCompletedData{Message: value, NextRunID: topLevelString(payload, "next_run_id")}, nil
	case "run.failed":
		return RunFailedData{Error: topLevelString(payload, "error"), NextRunID: topLevelString(payload, "next_run_id")}, nil
	case "run.interrupted":
		value, _ := objectField(payload, "interrupt")
		return RunInterruptedData{Interrupt: value}, nil
	case "run.resume_requested":
		value, _ := objectField(payload, "targets")
		return RunResumeRequestedData{Targets: value}, nil
	case "run.input":
		files, err := projectInputFiles(payload)
		if err != nil {
			return nil, err
		}
		return RunInputData{QueuedID: topLevelString(payload, "queued_id"), MessageID: topLevelString(payload, "message_id"), Text: topLevelString(payload, "text"), Files: files}, nil
	case "elicitation.pending", "elicitation.decided":
		return ElicitationData{
			ActionID:        topLevelString(payload, "action_id"),
			Message:         topLevelString(payload, "message"),
			RequestedSchema: payload["requested_schema"],
			Decision:        topLevelString(payload, "decision"),
		}, nil
	case "operator_question.pending", "operator_question.decided":
		return projectOperatorQuestionData(payload), nil
	case "tool_approval.pending", "tool_approval.decided":
		return ToolApprovalData{
			ActionID:  topLevelString(payload, "action_id"),
			ToolName:  topLevelString(payload, "tool_name"),
			Arguments: topLevelString(payload, "arguments"),
			Decision:  topLevelString(payload, "decision"),
		}, nil
	case "tool.call.started", "tool.call.succeeded", "tool.call.failed":
		return ToolCallData{
			ToolCallID: topLevelString(payload, "tool_call_id"),
			ToolName:   topLevelString(payload, "tool_name"),
			Summary:    stepSummary(payload),
			Error:      Clip(topLevelString(payload, "error"), toolCallErrorRunes),
		}, nil
	case core.EventSubRunUpdated:
		update := core.SubRunUpdate{
			Task: topLevelInt(payload, "task"), Attempt: topLevelInt(payload, "attempt"), State: topLevelString(payload, "state"),
			Objective: topLevelString(payload, "objective"), Summary: topLevelString(payload, "summary"), Error: topLevelString(payload, "error"),
		}
		if update.Task < 1 || update.Attempt < 1 || !slices.Contains(subRunStates, update.State) {
			return nil, projectionError("%s payload needs a task, an attempt and a state: %v", kind, payload)
		}
		return projectSubRun(update), nil
	case core.EventPlanUpdated:
		steps, err := projectPlan(payload)
		if err != nil {
			return nil, err
		}
		return PlanData{Steps: steps}, nil
	default:
		return nil, projectionError("unsupported live run event kind %q", kind)
	}
}

var subRunStates = []string{core.SubRunStateRunning, core.SubRunStateReported, core.SubRunStateFailed, core.SubRunStateAccepted}

const (
	subRunObjectiveRunes = 120
	subRunSummaryRunes   = 600
)

// projectSubRun clips what a delegated task is about and handed back to
// what a reply shows.
func projectSubRun(update core.SubRunUpdate) SubRunData {
	return SubRunData{
		Task: update.Task, Attempt: update.Attempt, State: update.State,
		Objective: Clip(CompactWhitespace(update.Objective), subRunObjectiveRunes),
		Summary:   Clip(strings.TrimSpace(update.Summary), subRunSummaryRunes),
		Error:     Clip(update.Error, toolCallErrorRunes),
	}
}

// projectSubRuns lists the latest attempt of each task a run delegated.
func projectSubRuns(attempts []core.SubRun) []SubRunData {
	var out []SubRunData
	for _, sub := range core.LatestSubRuns(attempts) {
		out = append(out, projectSubRun(core.SubRunUpdateOf(sub)))
	}
	return out
}

// projectPlan reads the steps of a plan.updated payload; a plan without
// steps, or a step without a label or with an unknown status, fails.
func projectInputFiles(payload map[string]any) ([]ThreadFileInfo, error) {
	raw, err := json.Marshal(payload["files"])
	if err != nil {
		return nil, projectionError("run.input files: %v", err)
	}
	var sent []struct {
		ID        string `json:"id"`
		Name      string `json:"name"`
		MIMEType  string `json:"mime_type"`
		SizeBytes int64  `json:"size_bytes"`
	}
	if err := json.Unmarshal(raw, &sent); err != nil {
		return nil, projectionError("run.input files: %v", err)
	}
	var files []ThreadFileInfo
	for _, f := range sent {
		files = append(files, ThreadFileInfo{ID: f.ID, Name: f.Name, MIMEType: f.MIMEType, SizeBytes: f.SizeBytes, Origin: core.ThreadFileFromOwner})
	}
	return files, nil
}

func projectPlan(payload map[string]any) ([]PlanStepData, error) {
	raw, err := json.Marshal(payload)
	if err != nil {
		return nil, projectionError("%s payload: %v", core.EventPlanUpdated, err)
	}
	var update core.PlanUpdate
	if err := json.Unmarshal(raw, &update); err != nil {
		return nil, projectionError("%s payload: %v", core.EventPlanUpdated, err)
	}
	if len(update.Steps) == 0 {
		return nil, projectionError("%s payload has no steps", core.EventPlanUpdated)
	}
	steps := make([]PlanStepData, 0, len(update.Steps))
	for i, step := range update.Steps {
		if step.Label == "" || !slices.Contains(core.PlanStepStatuses, step.Status) {
			return nil, projectionError("%s step %d needs a label and a status: %+v", core.EventPlanUpdated, i, step)
		}
		steps = append(steps, PlanStepData{Label: step.Label, Status: step.Status, Note: step.Note})
	}
	return steps, nil
}

// planToolCall reports whether record is a call of the plan tool, which
// reaches clients as the plan itself.
func planToolCall(record core.EventRecord) bool {
	if !strings.HasPrefix(record.Kind, "tool.call.") {
		return false
	}
	payload, ok := record.Payload.(map[string]any)
	return ok && topLevelString(payload, "tool_name") == core.PlanToolName
}

func projectOperatorQuestionData(payload map[string]any) OperatorQuestionData {
	return OperatorQuestionData{
		ActionID:         topLevelString(payload, "action_id"),
		Question:         topLevelString(payload, "question"),
		Options:          pendingActionOptionsFromAny(payload["options"]),
		AllowFreeform:    topLevelBool(payload, "allow_freeform"),
		Decision:         topLevelString(payload, "decision"),
		SelectedOptionID: topLevelString(payload, "selected_option_id"),
		Answer:           topLevelString(payload, "answer"),
	}
}
