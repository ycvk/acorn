package codex

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"

	"github.com/ycvk/acorn/core"
)

// Options starts an ephemeral Codex app-server in dir, runs initialize and
// model/list, and returns the models (with each model's reasoning efforts) and
// permission modes Codex offers.
func (d *Driver) Options(ctx context.Context, name, dir string) (core.AgentOptions, error) {
	agent, ok := d.agent(name)
	if !ok {
		return core.AgentOptions{}, fmt.Errorf("%w: %q", core.ErrUnknownAgent, name)
	}
	if dir == "" {
		return core.AgentOptions{}, errors.New("reading an agent's options needs a directory")
	}
	p := newProcess(agent, core.AgentThread{Agent: name, WorkDir: dir})
	if err := p.start(ctx, d.env(), func(p *process, msg rpcMessage) {
		if msg.isRequest() {
			go answerIdle(p, msg)
		}
	}); err != nil {
		return core.AgentOptions{}, err
	}
	readErr := p.handshake(ctx)
	if err := p.close(exitGrace); err != nil {
		return core.AgentOptions{}, errors.Join(readErr, err)
	}
	if readErr != nil {
		return core.AgentOptions{}, p.explain(readErr)
	}
	models := &core.AgentChoice{Current: p.defaultModel()}
	for _, m := range p.models {
		if m.Hidden {
			continue
		}
		id := cmp.Or(m.Model, m.ID)
		value := core.AgentValue{
			ID:          id,
			Name:        cmp.Or(m.DisplayName, id),
			Description: m.Description,
		}
		if len(m.SupportedReasoningEfforts) > 0 {
			supported := make([]string, 0, len(m.SupportedReasoningEfforts))
			for _, e := range m.SupportedReasoningEfforts {
				supported = append(supported, e.ReasoningEffort)
			}
			value.Effort = &core.AgentChoice{}
			for _, level := range effortLabels {
				if !slices.Contains(supported, level.ID) {
					continue
				}
				value.Effort.Values = append(value.Effort.Values, level)
				if level.ID == m.DefaultReasoningEffort {
					value.Effort.Current = level.ID
				}
			}
			// Preserve any effort level Codex advertised outside effortLabels.
			for _, e := range m.SupportedReasoningEfforts {
				if slices.ContainsFunc(value.Effort.Values, func(v core.AgentValue) bool { return v.ID == e.ReasoningEffort }) {
					continue
				}
				value.Effort.Values = append(value.Effort.Values, core.AgentValue{ID: e.ReasoningEffort, Name: e.ReasoningEffort, Description: e.Description})
				if e.ReasoningEffort == m.DefaultReasoningEffort {
					value.Effort.Current = e.ReasoningEffort
				}
			}
		}
		models.Values = append(models.Values, value)
	}
	return core.AgentOptions{
		Model: models,
		Mode:  &core.AgentChoice{Current: modeDefault, Values: offeredModes()},
	}, nil
}
