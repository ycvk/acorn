package acorn

import (
	"context"
	"fmt"

	"github.com/ycvk/acorn/acp"
	"github.com/ycvk/acorn/claudecode"
	"github.com/ycvk/acorn/config"
	"github.com/ycvk/acorn/core"
)

// agentRunners runs each thread's turns through the driver of the protocol
// its agent speaks.
type agentRunners struct {
	cfg    *config.Config
	acp    *acp.Runner
	claude *claudecode.Driver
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
	return r.acp.RunTurn(ctx, turn, hooks)
}

// Options reads the model and the permission mode the agent offers.
func (r *agentRunners) Options(ctx context.Context, name, dir string) (core.AgentOptions, error) {
	agent, ok := r.cfg.Agent(name)
	if !ok {
		return core.AgentOptions{}, fmt.Errorf("%w: %q", core.ErrUnknownAgent, name)
	}
	if agent.SpeaksClaudeCode() {
		return r.claude.Options(ctx, name, dir)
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
