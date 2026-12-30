package acorn

import (
	"context"
	"fmt"

	"github.com/ycvk/acorn/acp"
	"github.com/ycvk/acorn/claudecode"
	"github.com/ycvk/acorn/codex"
	"github.com/ycvk/acorn/config"
	"github.com/ycvk/acorn/core"
)

// agentRunners runs each thread's turns through the driver of the protocol
// its agent speaks.
type agentRunners struct {
	cfg    *config.Config
	acp    *acp.Runner
	claude *claudecode.Driver
	codex  *codex.Driver
}

var _ core.AgentRunner = (*agentRunners)(nil)

func (r *agentRunners) RunTurn(ctx context.Context, turn core.AgentTurn, hooks core.AgentTurnHooks) error {
	agent, ok := r.cfg.Agent(turn.Agent)
	if !ok {
		return fmt.Errorf("%w: the thread runs on %q, which the config no longer names", core.ErrUnknownAgent, turn.Agent)
	}
	if agent.SpeaksClaudeCode() {
		return r.claude.RunTurn(ctx, turn, hooks)
	}
	if agent.SpeaksCodex() {
		return r.codex.RunTurn(ctx, turn, hooks)
	}
	return r.acp.RunTurn(ctx, turn, hooks)
}

// settle sets the session of a thread whose turn runs now, and reports whether
// it did. An ACP agent's session is set as its next turn starts.
func (r *agentRunners) settle(ctx context.Context, thread core.SessionRecord, settings core.AgentSettings) (bool, error) {
	if agent, ok := r.cfg.Agent(thread.Agent); !ok || !agent.SpeaksClaudeCode() {
		return false, nil
	}
	return r.claude.Settle(ctx, thread.SessionID, settings)
}

// Options reads the models with their effort and the permission modes the
// agent offers.
func (r *agentRunners) Options(ctx context.Context, name, dir string) (core.AgentOptions, error) {
	agent, ok := r.cfg.Agent(name)
	if !ok {
		return core.AgentOptions{}, fmt.Errorf("%w: %q", core.ErrUnknownAgent, name)
	}
	if agent.SpeaksClaudeCode() {
		return r.claude.Options(ctx, name, dir)
	}
	if agent.SpeaksCodex() {
		return r.codex.Options(ctx, name, dir)
	}
	return r.acp.Options(ctx, name, dir)
}

// agentTurnOpener opens a run for a turn an agent started on its own and
// executes it the way the run service executes the runs it starts.
type agentTurnOpener struct{ k *Kernel }

func (o agentTurnOpener) OpenAgentTurn(ctx context.Context, sessionID, input string) (bool, error) {
	start, err := o.k.store.OpenAgentTurn(ctx, sessionID, core.NewRunID(), input)
	if err != nil || start == nil {
		return false, err
	}
	req := start.ExecuteRequest()
	req.Wake = core.WakeAgentTurn
	o.k.services.Runs.ContinueRun(ctx, req)
	return true, nil
}
