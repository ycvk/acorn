package api

import (
	"context"
	"slices"
	"time"

	"github.com/ycvk/acorn/config"
	"github.com/ycvk/acorn/core"
)

// threadUsageStore reads what the agents of threads reported.
type threadUsageStore interface {
	ThreadAgentUsage(ctx context.Context, sessionID string) (core.ThreadAgentUsage, error)
	LatestAgentLimits(ctx context.Context, agents []string) (*core.AgentLimits, time.Time, error)
}

// AgentUsage is what a thread's agent reported last. Context is how full
// its session is, nil before the agent said; CostUSD is what the thread
// cost, at the provider's list prices, 0 for an agent that does not say.
// Limits are the owner's rate limits with the agent's provider at LimitsAt,
// nil when the agent reports none: they belong to the login, so they are the
// last that any agent started with the same program reported.
type AgentUsage struct {
	Context  *core.AgentContext
	CostUSD  float64
	Limits   *core.AgentLimits
	LimitsAt time.Time
}

// AgentUsage reads what the thread's agent used; a thread the kernel runs
// itself has none.
func (s *ThreadService) AgentUsage(ctx context.Context, threadID string) (AgentUsage, error) {
	thread, err := s.store.LoadSession(ctx, threadID)
	if err != nil {
		return AgentUsage{}, err
	}
	if thread.Agent == "" {
		return AgentUsage{}, nil
	}
	used, err := s.usage.ThreadAgentUsage(ctx, threadID)
	if err != nil {
		return AgentUsage{}, err
	}
	out := AgentUsage{Context: used.Context, CostUSD: used.CostUSD}
	out.Limits, out.LimitsAt, err = s.usage.LatestAgentLimits(ctx, s.sameProgram(thread.Agent))
	return out, err
}

// sameProgram names the configured agents started with the program agent
// is and spoken to alike, which share its login; none for an agent the
// config no longer has.
func (s *ThreadService) sameProgram(agent string) []string {
	i := slices.IndexFunc(s.agents, func(a config.AgentConfig) bool { return a.Name == agent })
	if i < 0 {
		return nil
	}
	var names []string
	for _, a := range s.agents {
		if a.Command[0] == s.agents[i].Command[0] && a.Protocol == s.agents[i].Protocol {
			names = append(names, a.Name)
		}
	}
	return names
}
