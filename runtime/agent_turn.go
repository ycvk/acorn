package runtime

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/ycvk/acorn/core"
)

// agentDecisionPoll is how often a turn that waits for the owner reads the
// pending action.
const agentDecisionPoll = 200 * time.Millisecond

// executeAgentTurn carries out a run of a thread opened with an agent: the
// agent runs the turn and reports it, and the run records what it reports
// and ends as the turn does. runCtx is the run's own context, which a stop
// cancels.
func (e *Executor) executeAgentTurn(ctx, runCtx context.Context, runID string, thread core.SessionRecord, req core.ExecuteRequest, sink core.StreamSink) (*Result, error) {
	agents := e.runRuntime.deps.Agents
	if agents == nil {
		return nil, e.failSetupOrErr(ctx, runID, errors.New("the kernel has no agent runner for the thread's agent"), sink)
	}
	var (
		mu    sync.Mutex
		state RunState
	)
	turn := core.AgentTurn{
		RunID:        runID,
		SessionID:    thread.SessionID,
		Agent:        thread.Agent,
		AgentSession: thread.AgentSession,
		WorkDir:      thread.WorkDir,
		Initiated:    req.Wake == core.WakeAgentTurn,
	}
	deps := e.runRuntime.deps
	// The turn does not need the copies of deleted threads gone; the next
	// tries again.
	if _, err := sweepOwnerFiles(ctx, deps.Files, deps.Uploads); err != nil {
		slog.Warn("owner file copies not removed", "thread", thread.SessionID, "error", err)
	}
	setup := func() (err error) {
		if turn.FilesDir, err = deps.Uploads.UploadDir(thread.SessionID); err != nil {
			return err
		}
		if turn.Input, turn.Images, err = agentMessage(ctx, deps.Files, deps.Uploads, thread.SessionID, req.Input, req.FileIDs); err != nil {
			return err
		}
		if thread.AgentHandover {
			turn.Input, err = e.handOver(ctx, thread.SessionID, runID, turn.Input)
		}
		return err
	}
	if err := setup(); err != nil {
		return nil, e.failSetupOrErr(ctx, runID, err, sink)
	}
	record := func(kind string, payload any) error {
		if _, err := e.store.AppendEvent(ctx, runID, kind, payload); err != nil {
			return fmt.Errorf("append %s event: %w", kind, err)
		}
		return nil
	}
	hooks := core.AgentTurnHooks{
		Emit: func(item core.StreamItem) error {
			item.RunID = runID
			if _, err := AppendStreamItem(ctx, e.store, sink, item); err != nil {
				return err
			}
			mu.Lock()
			defer mu.Unlock()
			state.applyStreamItem(item)
			return nil
		},
		Plan: func(plan core.PlanUpdate) error {
			return record(core.EventPlanUpdated, plan)
		},
		SessionOpened: func(agentSession string) error {
			return e.store.SetSessionAgentSession(ctx, thread.SessionID, agentSession)
		},
		Prompting: func() error {
			return record(core.EventAgentPrompted, map[string]any{})
		},
		Context: func(context core.AgentContext) error {
			return record(core.EventAgentContext, context)
		},
		Usage: func(usage core.AgentUsage) error {
			return record(core.EventAgentUsage, usage)
		},
		Limits: func(limits core.AgentLimits) error {
			return record(core.EventAgentRateLimits, limits)
		},
		ProcessStarted: func(start core.AgentProcessStart) error {
			return record(core.EventAgentProcessStarted, start)
		},
		Queued: func(after int64) ([]core.AgentMessage, error) {
			queued, err := e.store.ListQueuedMessages(ctx, thread.SessionID)
			if err != nil {
				return nil, err
			}
			var messages []core.AgentMessage
			for _, m := range queued {
				if m.ID <= after {
					continue
				}
				text, images, err := agentMessage(ctx, deps.Files, deps.Uploads, thread.SessionID, m.Content, m.FileIDs)
				if err != nil {
					return nil, err
				}
				messages = append(messages, core.AgentMessage{QueuedID: m.ID, Text: text, Images: images})
			}
			return messages, nil
		},
		Take: func(queuedID int64, replied bool) error {
			if replied {
				mu.Lock()
				state.replied, state.lastOutput = state.output(), ""
				mu.Unlock()
			}
			return e.store.TakeQueuedMessage(ctx, runID, queuedID)
		},
		// The product's policy may allow the call; otherwise the owner
		// decides. The wait ends with the request, or with the run when it is
		// stopped while the agent waits.
		Ask: func(askCtx context.Context, permission core.AgentPermission) (core.AgentAnswer, error) {
			allowed, err := e.policyAllows(ctx, askCtx, turn, permission)
			if err != nil {
				return core.AgentUnanswered, err
			}
			if allowed {
				return core.AgentAllowed, nil
			}
			waitCtx, cancel := context.WithCancel(askCtx)
			defer cancel()
			defer context.AfterFunc(runCtx, cancel)()
			return e.askOwner(ctx, waitCtx, runID, permission)
		},
		Question: func(askCtx context.Context, question core.AgentQuestion) (string, bool, error) {
			waitCtx, cancel := context.WithCancel(askCtx)
			defer cancel()
			defer context.AfterFunc(runCtx, cancel)()
			return e.askQuestion(ctx, waitCtx, runID, question)
		},
	}
	if provider := e.runRuntime.deps.AgentSettings; provider != nil {
		settings, err := provider.SettingsForTurn(runCtx, turn)
		if err != nil {
			return e.finishCollectedRun(ctx, runID, RunState{failure: err}, sink)
		}
		turn.Settings = settings
	}
	err := agents.RunTurn(runCtx, turn, hooks)
	mu.Lock()
	ended := state
	mu.Unlock()
	if err != nil {
		ended.failure = err
	}
	return e.finishCollectedRun(ctx, runID, ended, sink)
}

// handoverMessages and handoverRunes bound what an agent that takes a thread
// over is told of what was said: the newest messages, each to a length.
const (
	handoverMessages = 60
	handoverRunes    = 4000
)

// handOver is input after what was said in the thread before the run, for an
// agent that takes the thread over from another executor.
func (e *Executor) handOver(ctx context.Context, sessionID, runID, input string) (string, error) {
	messages, _, err := e.runRuntime.deps.Sources.MemoryMessages(ctx, sessionID, 0, 0, true, handoverMessages)
	if err != nil {
		return "", fmt.Errorf("what the thread's agent takes over: %w", err)
	}
	var said strings.Builder
	for _, m := range slices.Backward(messages) {
		text := strings.TrimSpace(m.Content)
		if m.RunID == runID || text == "" {
			continue
		}
		if runes := []rune(text); len(runes) > handoverRunes {
			text = string(runes[:handoverRunes]) + "\n[cut]"
		}
		fmt.Fprintf(&said, "\n<message from=%q>\n%s\n</message>", m.Role, text)
	}
	if said.Len() == 0 {
		return input, nil
	}
	return "Another agent worked in this thread until now, and you take over in the same directory, where its work is as it left it. This is what was said, oldest first:\n" +
		said.String() + "\n\nThe owner's message now:\n\n" + input, nil
}

// policyAllows reports whether the product's AgentPermissionPolicy allows
// a call the agent asks about, and records on the run that it did.
func (e *Executor) policyAllows(ctx, askCtx context.Context, turn core.AgentTurn, permission core.AgentPermission) (bool, error) {
	policy := e.runRuntime.deps.AgentPermissions
	if policy == nil {
		return false, nil
	}
	allowed, err := policy.AllowsPermission(askCtx, turn, permission)
	if err != nil || !allowed {
		return false, err
	}
	payload := map[string]any{"tool_call_id": permission.ToolCallID, "tool_name": permission.Kind, "summary": permission.Title}
	if permission.MCP != nil {
		payload["mcp_server"], payload["mcp_tool"] = permission.MCP.Server, permission.MCP.Tool
	}
	if _, err := e.store.AppendEvent(ctx, turn.RunID, core.EventAgentPermissionAllowed, payload); err != nil {
		return false, fmt.Errorf("append %s event: %w", core.EventAgentPermissionAllowed, err)
	}
	return true, nil
}

// askOwner asks the owner about a call the agent wants to make, as a tool
// approval of the run, and waits in the run for the answer. When askCtx ends
// first, the approval is declined and the call goes unanswered.
func (e *Executor) askOwner(ctx, askCtx context.Context, runID string, permission core.AgentPermission) (core.AgentAnswer, error) {
	fields := map[string]any{
		"message":   permission.Title,
		"summary":   permission.Title,
		"tool_name": permission.Kind,
		"arguments": permission.Arguments,
		"diffs":     permission.Diffs,
	}
	if permission.Plan != "" {
		fields["plan"] = permission.Plan
	}
	payload, err := json.Marshal(fields)
	if err != nil {
		return core.AgentUnanswered, fmt.Errorf("marshal tool approval payload: %w", err)
	}
	actionID := core.NewActionID()
	if _, err := e.store.CreatePendingAction(ctx, core.PendingActionInput{
		ActionID:    actionID,
		RunID:       runID,
		Kind:        core.PendingActionKindToolApproval,
		Subject:     "Approve " + permission.Kind,
		PayloadJSON: string(payload),
	}); err != nil {
		return core.AgentUnanswered, err
	}
	if _, err := e.store.AppendEvent(ctx, runID, "tool_approval.pending", map[string]any{
		"action_id": actionID, "tool_name": permission.Kind, "arguments": permission.Arguments,
	}); err != nil {
		return core.AgentUnanswered, fmt.Errorf("append tool_approval.pending event: %w", err)
	}
	action, err := core.AwaitDecision(askCtx, e.store, actionID, agentDecisionPoll)
	switch {
	case err != nil:
		return core.AgentUnanswered, err
	case action == nil:
		return core.AgentUnanswered, e.declineUnanswered(context.WithoutCancel(ctx), runID, actionID, "tool_approval.decided")
	case action.Status == core.PendingActionStatusApproved:
		return core.AgentAllowed, nil
	default:
		return core.AgentRefused, nil
	}
}

// askQuestion asks the owner a question the agent asks, as an operator
// question of the run with the agent's options, which the owner may answer in
// words of their own, and waits in the run for the answer: the option the
// owner picked or what they wrote. When askCtx ends first, the question is
// declined and goes unanswered.
func (e *Executor) askQuestion(ctx, askCtx context.Context, runID string, question core.AgentQuestion) (string, bool, error) {
	options := make([]core.PendingActionOption, 0, len(question.Options))
	for i, option := range question.Options {
		options = append(options, core.PendingActionOption{ID: strconv.Itoa(i + 1), Label: option.Label, Description: option.Description})
	}
	payload := core.OperatorQuestionPayload{Question: question.Question, Options: options, AllowFreeform: true}
	body, err := json.Marshal(payload)
	if err != nil {
		return "", false, fmt.Errorf("marshal operator question payload: %w", err)
	}
	actionID := core.NewActionID()
	if _, err := e.store.CreatePendingAction(ctx, core.PendingActionInput{
		ActionID:    actionID,
		RunID:       runID,
		Kind:        core.PendingActionKindOperatorQuestion,
		Subject:     question.Header,
		PayloadJSON: string(body),
	}); err != nil {
		return "", false, err
	}
	if _, err := e.store.AppendEvent(ctx, runID, "operator_question.pending", map[string]any{
		"action_id": actionID, "question": payload.Question, "options": payload.Options, "allow_freeform": payload.AllowFreeform,
	}); err != nil {
		return "", false, fmt.Errorf("append operator_question.pending event: %w", err)
	}
	action, err := core.AwaitDecision(askCtx, e.store, actionID, agentDecisionPoll)
	switch {
	case err != nil:
		return "", false, err
	case action == nil:
		return "", false, e.declineUnanswered(context.WithoutCancel(ctx), runID, actionID, "operator_question.decided")
	case action.Status != core.PendingActionStatusApproved:
		return "", false, nil
	}
	var decision core.OperatorQuestionDecision
	if err := json.Unmarshal([]byte(action.DecisionJSON), &decision); err != nil {
		return "", false, fmt.Errorf("operator question %s decision: %w", actionID, err)
	}
	if decision.Answer != "" {
		return decision.Answer, true, nil
	}
	for _, option := range options {
		if option.ID == decision.SelectedOptionID {
			return option.Label, true, nil
		}
	}
	return "", false, fmt.Errorf("operator question %s was answered with option %q, which it does not offer", actionID, decision.SelectedOptionID)
}

// declineUnanswered declines an action the turn no longer waits for, unless
// the owner decided it first, and records that on event.
func (e *Executor) declineUnanswered(ctx context.Context, runID, actionID, event string) error {
	decision, err := json.Marshal(map[string]any{"action": "decline", "reason": "the turn ended before the owner decided"})
	if err != nil {
		return err
	}
	_, err = e.store.DecidePendingAction(ctx, actionID, core.PendingActionStatusRejected, string(decision))
	if errors.Is(err, core.ErrPendingActionDecided) {
		return nil
	}
	if err != nil {
		return err
	}
	if _, err := e.store.AppendEvent(ctx, runID, event, map[string]any{"action_id": actionID, "decision": core.PendingActionUnanswered}); err != nil {
		return fmt.Errorf("append %s event: %w", event, err)
	}
	return nil
}
