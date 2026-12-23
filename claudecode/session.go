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

// efforts are the levels of effort Claude Code offers, from the least to the
// most; each model takes some of them.
var efforts = []core.AgentValue{
	{ID: "low", Name: "Low"},
	{ID: "medium", Name: "Medium"},
	{ID: "high", Name: "High"},
	{ID: "xhigh", Name: "Extra high"},
	{ID: "max", Name: "Max"},
}

// applied is what the session runs with now.
type applied struct {
	Model  string `json:"model"`
	Effort string `json:"effort"`
}

// applied asks Claude Code what the session runs with. The rest of its
// answer is the owner's settings, which stay unread.
func (p *process) applied(ctx context.Context) (applied, error) {
	body, err := p.request(ctx, "get_settings", nil)
	if err != nil {
		return applied{}, err
	}
	var settings struct {
		Applied applied `json:"applied"`
	}
	if err := json.Unmarshal(body, &settings); err != nil {
		return applied{}, fmt.Errorf("agent %s answered get_settings with what the kernel cannot read: %w", p.agent.Name, err)
	}
	return settings.Applied, nil
}

// offered is the value of the models Claude Code offers for the model it
// runs: one of that name, else default when it stands for the model, else
// another that does, and "" for a model it does not offer.
func (p *process) offered(running string) string {
	stands := ""
	for _, m := range p.models {
		switch {
		case m.Value == running:
			return m.Value
		case m.Resolved == running && (stands == "" || m.Value == "default"):
			stands = m.Value
		}
	}
	return stands
}

// settle sets the model, the effort and then the permission mode of the
// session to what is asked for, on the running process, unless they are set
// already. During a turn they hold from Claude Code's next call of the model.
func (p *process) settle(ctx context.Context, want core.AgentSettings) error {
	p.settling.Lock()
	defer p.settling.Unlock()
	p.mu.Lock()
	current, effort, mode := p.model, p.effort, p.mode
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
		// The model may not take the effort of the one before, so what the
		// session runs with is unknown until an effort is set.
		effort = ""
		p.mu.Lock()
		p.model, p.effort = want.Model, ""
		p.mu.Unlock()
	}
	if want.Effort != "" && want.Effort != effort {
		if err := p.setEffort(ctx, want.Effort); err != nil {
			return err
		}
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

// setEffort sets how hard the session's model thinks. Claude Code answers
// any level with success, so what it runs with then tells whether it took it.
func (p *process) setEffort(ctx context.Context, effort string) error {
	if _, err := p.request(ctx, "apply_flag_settings", map[string]any{"settings": map[string]any{"effortLevel": effort}}); err != nil {
		return err
	}
	now, err := p.applied(ctx)
	if err != nil {
		return err
	}
	if now.Effort != effort {
		return fmt.Errorf("%w: agent %s runs %s with the effort %q when asked for %q", core.ErrAgentSetting, p.agent.Name, now.Model, now.Effort, effort)
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	p.effort = effort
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
