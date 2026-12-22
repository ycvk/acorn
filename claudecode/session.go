package claudecode

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"

	"github.com/ycvk/acorn/core"
)

// modes are the permission modes Claude Code offers. Claude Code also takes
// manual for default and reports it as default.
var modes = []core.AgentValue{
	{ID: "default", Name: "Default", Description: "Asks before edits and commands"},
	{ID: "acceptEdits", Name: "Accept edits", Description: "Edits files without asking"},
	{ID: "plan", Name: "Plan", Description: "Plans, and asks before it carries the plan out"},
	{ID: "auto", Name: "Auto", Description: "Decides itself which calls to ask about"},
	{ID: "dontAsk", Name: "Don't ask", Description: "Refuses the calls it would ask about"},
	{ID: "bypassPermissions", Name: "Bypass permissions", Description: "Makes every call without asking"},
}

// defaultMode is the permission mode of a session the thread sets none for.
const defaultMode = "default"

func offersMode(mode string) bool {
	return slices.ContainsFunc(modes, func(v core.AgentValue) bool { return v.ID == mode })
}

// noteSession notes the session Claude Code reports. A session other than
// the one the process ran, as when Claude Code could not resume the thread's
// and opened another, is one the thread has not recorded.
func (p *process) noteSession(session string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if session != p.session {
		p.session, p.confirmed = session, false
	}
}

// unconfirmedSession is the session the process runs while the thread has
// not recorded it.
func (p *process) unconfirmedSession() (string, bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.session, !p.confirmed && p.session != ""
}

func (p *process) confirmSession(session string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.session == session {
		p.confirmed = true
	}
}

// confirmedSession reports whether the thread recorded the session the
// process runs.
func (p *process) confirmedSession() bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.confirmed
}

// noteMode notes the permission mode Claude Code reports, as it changes it
// itself when the owner approves a plan.
func (p *process) noteMode(mode string) {
	if mode == "" {
		return
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	p.mode = mode
}

// settle sets the model and then the permission mode of the session to what
// the turn asks for, on the running process, unless they are set already.
func (p *process) settle(ctx context.Context, want core.AgentSettings) error {
	p.mu.Lock()
	current, mode := p.model, p.mode
	p.mu.Unlock()
	if want.Model != "" && want.Model != current {
		if !slices.ContainsFunc(p.models, func(m model) bool { return m.Value == want.Model }) {
			values := make([]string, 0, len(p.models))
			for _, m := range p.models {
				values = append(values, m.Value)
			}
			return fmt.Errorf("%w: agent %s offers no model %q; it offers %s", core.ErrAgentSetting, p.agent.Name, want.Model, strings.Join(values, ", "))
		}
		if _, err := p.request(ctx, "set_model", map[string]any{"model": want.Model}); err != nil {
			return err
		}
		p.mu.Lock()
		p.model = want.Model
		p.mu.Unlock()
	}
	if want.Mode != "" && want.Mode != mode {
		if err := checkMode(p.agent.Name, want.Mode); err != nil {
			return err
		}
		body, err := p.request(ctx, "set_permission_mode", map[string]any{"mode": want.Mode})
		if err != nil {
			return err
		}
		var set struct {
			Mode string `json:"mode"`
		}
		if err := json.Unmarshal(body, &set); err != nil {
			return fmt.Errorf("agent %s answered set_permission_mode with %.200s: %w", p.agent.Name, body, err)
		}
		if set.Mode != want.Mode {
			return fmt.Errorf("%w: agent %s set the permission mode to %q when asked for %q", core.ErrAgentSetting, p.agent.Name, set.Mode, want.Mode)
		}
		p.noteMode(set.Mode)
	}
	return nil
}

func checkMode(agent, mode string) error {
	if offersMode(mode) {
		return nil
	}
	ids := make([]string, 0, len(modes))
	for _, v := range modes {
		ids = append(ids, v.ID)
	}
	return fmt.Errorf("%w: agent %s offers no permission mode %q; it offers %s", core.ErrAgentSetting, agent, mode, strings.Join(ids, ", "))
}
