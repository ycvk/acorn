package codex

import (
	"cmp"
	"fmt"
	"slices"
	"strings"

	"github.com/ycvk/acorn/core"
)

const (
	modeDefault    = "default"
	modeOnRequest  = "on-request"
	modeReadOnly   = "read-only"
	modeFullAccess = "full-access"
)

type modeSpec struct {
	value          core.AgentValue
	approvalPolicy string
	sandbox        string
}

var modeSpecs = []modeSpec{
	{
		value:          core.AgentValue{ID: modeDefault, Name: "Default", Description: "Asks before file changes and untrusted commands"},
		approvalPolicy: "untrusted",
		sandbox:        "workspace-write",
	},
	{
		value:          core.AgentValue{ID: modeOnRequest, Name: "Auto in workspace", Description: "Works inside the workspace and asks before leaving it"},
		approvalPolicy: "on-request",
		sandbox:        "workspace-write",
	},
	{
		value:          core.AgentValue{ID: modeReadOnly, Name: "Read only", Description: "Reads files without editing the workspace"},
		approvalPolicy: "untrusted",
		sandbox:        "read-only",
	},
	{
		value:          core.AgentValue{ID: modeFullAccess, Name: "Full access", Description: "Runs every command and edit without asking"},
		approvalPolicy: "never",
		sandbox:        "danger-full-access",
	},
}

func offeredModes() []core.AgentValue {
	out := make([]core.AgentValue, len(modeSpecs))
	for i, s := range modeSpecs {
		out[i] = s.value
	}
	return out
}

func lookupMode(agent, mode string) (modeSpec, error) {
	mode = cmp.Or(mode, modeDefault)
	for _, s := range modeSpecs {
		if s.value.ID == mode {
			return s, nil
		}
	}
	ids := make([]string, len(modeSpecs))
	for i, s := range modeSpecs {
		ids[i] = s.value.ID
	}
	return modeSpec{}, fmt.Errorf("%w: agent %s offers no permission mode %q; it offers %s", core.ErrAgentSetting, agent, mode, strings.Join(ids, ", "))
}

// sandboxPolicyFor builds the turn-level SandboxPolicy payload corresponding to
// a modeSpec and working directory.
func sandboxPolicyFor(spec modeSpec, workDir string) map[string]any {
	switch spec.sandbox {
	case "danger-full-access":
		return map[string]any{"type": "dangerFullAccess"}
	case "read-only":
		return map[string]any{"type": "readOnly", "networkAccess": false}
	default:
		roots := []string{}
		if workDir != "" {
			roots = append(roots, workDir)
		}
		return map[string]any{
			"type":          "workspaceWrite",
			"writableRoots": roots,
			"networkAccess": false,
		}
	}
}

// efforts orders the effort levels Codex offers from lowest to highest.
var effortLabels = []core.AgentValue{
	{ID: "none", Name: "None"},
	{ID: "minimal", Name: "Minimal"},
	{ID: "low", Name: "Low"},
	{ID: "medium", Name: "Medium"},
	{ID: "high", Name: "High"},
	{ID: "xhigh", Name: "Extra high"},
	{ID: "max", Name: "Max"},
}

func (p *process) defaultModel() string {
	for _, m := range p.models {
		if m.IsDefault && !m.Hidden {
			return cmp.Or(m.Model, m.ID)
		}
	}
	for _, m := range p.models {
		if !m.Hidden {
			return cmp.Or(m.Model, m.ID)
		}
	}
	if len(p.models) > 0 {
		return cmp.Or(p.models[0].Model, p.models[0].ID)
	}
	return ""
}

// resolveSettings validates want against the models and modes Codex offered
// and fills in the default model when want.Model is empty (Codex requires an
// explicit model on thread/start under ChatGPT sign-in).
func (p *process) resolveSettings(want core.AgentSettings) (modelID, effort string, spec modeSpec, err error) {
	spec, err = lookupMode(p.agent.Name, want.Mode)
	if err != nil {
		return "", "", modeSpec{}, err
	}
	chosen := want.Model
	var found *modelInfo
	if chosen == "" {
		chosen = p.defaultModel()
	}
	if len(p.models) > 0 {
		for i := range p.models {
			m := &p.models[i]
			if m.ID == chosen || m.Model == chosen {
				found = m
				chosen = cmp.Or(m.Model, m.ID)
				break
			}
		}
		if found == nil && want.Model != "" {
			ids := make([]string, 0, len(p.models))
			for _, m := range p.models {
				if !m.Hidden {
					ids = append(ids, cmp.Or(m.Model, m.ID))
				}
			}
			return "", "", modeSpec{}, fmt.Errorf("%w: agent %s offers no model %q; it offers %s", core.ErrAgentSetting, p.agent.Name, want.Model, strings.Join(ids, ", "))
		}
	}
	effort = want.Effort
	if effort != "" && found != nil && len(found.SupportedReasoningEfforts) > 0 {
		supported := make([]string, 0, len(found.SupportedReasoningEfforts))
		for _, e := range found.SupportedReasoningEfforts {
			supported = append(supported, e.ReasoningEffort)
		}
		if !slices.Contains(supported, effort) {
			return "", "", modeSpec{}, fmt.Errorf("%w: agent %s offers no effort %q for model %s; it offers %s", core.ErrAgentSetting, p.agent.Name, effort, chosen, strings.Join(supported, ", "))
		}
	}
	return chosen, effort, spec, nil
}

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

func (p *process) confirmedSession() bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.confirmed
}
