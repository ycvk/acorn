package runtime

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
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
func (e *Executor) executeAgentTurn(ctx, runCtx context.Context, runID string, thread core.SessionRecord, input string, sink core.StreamSink) (*Result, error) {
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
		Input:        input,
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
			if _, err := e.store.AppendEvent(ctx, runID, core.EventPlanUpdated, plan); err != nil {
				return fmt.Errorf("append %s event: %w", core.EventPlanUpdated, err)
			}
			return nil
		},
		SessionOpened: func(agentSession string) error {
			return e.store.SetSessionAgentSession(ctx, thread.SessionID, agentSession)
		},
		Prompting: func() error {
			if _, err := e.store.AppendEvent(ctx, runID, core.EventAgentPrompted, map[string]any{}); err != nil {
				return fmt.Errorf("append %s event: %w", core.EventAgentPrompted, err)
			}
			return nil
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
	}
	if provider := e.runRuntime.deps.AgentSettings; provider != nil {
		settings, err := provider.SettingsForTurn(runCtx, turn)
		if err != nil {
			return e.finishCollectedRun(ctx, runID, RunState{failure: err}, sink)
		}
		turn.Settings = settings
	}
	var release func()
	releaseTurn := func() {
		if release != nil {
			fn := release
			release = nil
			fn()
		}
	}
	defer releaseTurn()
	if provider := e.runRuntime.deps.AgentMCP; provider != nil {
		servers, rel, err := provider.ServersForTurn(runCtx, turn)
		release = rel
		if err != nil {
			releaseTurn()
			return e.finishCollectedRun(ctx, runID, RunState{failure: err}, sink)
		}
		turn.MCPServers = servers
	}
	err := agents.RunTurn(runCtx, turn, hooks)
	releaseTurn()
	mu.Lock()
	ended := state
	mu.Unlock()
	if err != nil {
		ended.failure = err
	}
	return e.finishCollectedRun(ctx, runID, ended, sink)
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
	payload, err := json.Marshal(map[string]any{
		"message":   permission.Title,
		"summary":   permission.Title,
		"tool_name": permission.Kind,
		"arguments": permission.Arguments,
		"diffs":     permission.Diffs,
	})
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
		return core.AgentUnanswered, e.declineUnanswered(context.WithoutCancel(ctx), runID, actionID)
	case action.Status == core.PendingActionStatusApproved:
		return core.AgentAllowed, nil
	default:
		return core.AgentRefused, nil
	}
}

// declineUnanswered declines an approval the turn no longer waits for,
// unless the owner decided it first.
func (e *Executor) declineUnanswered(ctx context.Context, runID, actionID string) error {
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
	if _, err := e.store.AppendEvent(ctx, runID, "tool_approval.decided", map[string]any{"action_id": actionID, "decision": core.PendingActionUnanswered}); err != nil {
		return fmt.Errorf("append tool_approval.decided event: %w", err)
	}
	return nil
}
