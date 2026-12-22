package claudecode

import (
	"context"
	"errors"
	"fmt"

	"github.com/ycvk/acorn/core"
)

// Options starts Claude Code in dir without a session and reads the models
// it offers; the permission modes are Claude Code's. A session the thread
// sets nothing for has the model default and the permission mode default.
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
	if err := p.close(exitGrace); err != nil {
		return core.AgentOptions{}, errors.Join(readErr, err)
	}
	if readErr != nil {
		return core.AgentOptions{}, p.explain(readErr)
	}
	models := &core.AgentChoice{}
	for _, m := range p.models {
		models.Values = append(models.Values, core.AgentValue{ID: m.Value, Name: m.DisplayName, Description: m.Description})
		if m.Value == "default" {
			models.Current = m.Value
		}
	}
	if models.Current == "" && len(models.Values) > 0 {
		models.Current = models.Values[0].ID
	}
	return core.AgentOptions{Model: models, Mode: &core.AgentChoice{Current: defaultMode, Values: append([]core.AgentValue(nil), modes...)}}, nil
}
