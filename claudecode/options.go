package claudecode

import (
	"context"
	"errors"
	"fmt"
	"slices"

	"github.com/ycvk/acorn/core"
)

// Options starts Claude Code in dir without a session and reads the models
// it offers with the effort each takes, and which of them the owner's
// settings choose; the permission modes are Claude Code's. A session the
// thread sets nothing for has the permission mode default.
func (d *Driver) Options(ctx context.Context, name, dir string) (core.AgentOptions, error) {
	agent, ok := d.agent(name)
	if !ok {
		return core.AgentOptions{}, fmt.Errorf("%w: %q", core.ErrUnknownAgent, name)
	}
	if dir == "" {
		return core.AgentOptions{}, errors.New("reading an agent's options needs a directory")
	}
	p := newProcess(agent, core.AgentThread{Agent: name, WorkDir: dir})
	if err := p.start(ctx, baseArgs(defaultMode), childEnv(d.env()), func(p *process, f frame) {
		if f.Type == "control_request" {
			go answerIdle(p, f)
		}
	}); err != nil {
		return core.AgentOptions{}, err
	}
	readErr := p.handshake(ctx)
	var now applied
	if readErr == nil {
		now, readErr = p.applied(ctx)
	}
	if err := p.close(exitGrace); err != nil {
		return core.AgentOptions{}, errors.Join(readErr, err)
	}
	if readErr != nil {
		return core.AgentOptions{}, p.explain(readErr)
	}
	models := &core.AgentChoice{Current: p.offered(now.Model)}
	for _, m := range p.models {
		value := core.AgentValue{ID: m.Value, Name: m.DisplayName, Description: m.Description, Resolved: m.Resolved}
		if len(m.Efforts) > 0 {
			value.Effort = &core.AgentChoice{}
			for _, level := range efforts {
				if !slices.Contains(m.Efforts, level.ID) {
					continue
				}
				value.Effort.Values = append(value.Effort.Values, level)
				if level.ID == now.Effort {
					value.Effort.Current = level.ID
				}
			}
		}
		models.Values = append(models.Values, value)
	}
	return core.AgentOptions{Model: models, Mode: &core.AgentChoice{Current: defaultMode, Values: append([]core.AgentValue(nil), modes...)}}, nil
}
