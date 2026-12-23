package acp

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	sdk "github.com/coder/acp-go-sdk"

	"github.com/ycvk/acorn/config"
	"github.com/ycvk/acorn/core"
)

// choice is a choice a session offers and how to set it: by the config
// option configID, or by session/set_mode when configID is empty.
type choice struct {
	core.AgentChoice
	configID sdk.SessionConfigId
}

// choices are the model, how hard it thinks and the permission mode a session
// offers; the effort is of the model it has.
type choices struct {
	model, effort, mode *choice
}

// offered reads the choices of a session from what the agent reports: its
// config options when it reports any, the first select of each category,
// else its modes for the permission mode.
func offered(options []sdk.SessionConfigOption, modes *sdk.SessionModeState) choices {
	if len(options) > 0 {
		return choices{
			model:  selectOf(options, sdk.SessionConfigOptionCategoryModel),
			effort: selectOf(options, sdk.SessionConfigOptionCategoryThoughtLevel),
			mode:   selectOf(options, sdk.SessionConfigOptionCategoryMode),
		}
	}
	if modes == nil {
		return choices{}
	}
	mode := &choice{AgentChoice: core.AgentChoice{Current: string(modes.CurrentModeId)}}
	for _, m := range modes.AvailableModes {
		mode.Values = append(mode.Values, core.AgentValue{ID: string(m.Id), Name: m.Name, Description: deref(m.Description)})
	}
	return choices{mode: mode}
}

func selectOf(options []sdk.SessionConfigOption, category sdk.SessionConfigOptionCategory) *choice {
	for _, option := range options {
		sel := option.Select
		if sel == nil || sel.Category == nil || *sel.Category != category {
			continue
		}
		c := &choice{AgentChoice: core.AgentChoice{Current: string(sel.CurrentValue)}, configID: sel.Id}
		var values []sdk.SessionConfigSelectOption
		if sel.Options.Ungrouped != nil {
			values = *sel.Options.Ungrouped
		}
		if sel.Options.Grouped != nil {
			for _, group := range *sel.Options.Grouped {
				values = append(values, group.Options...)
			}
		}
		for _, v := range values {
			c.Values = append(c.Values, core.AgentValue{ID: string(v.Value), Name: v.Name, Description: deref(v.Description)})
		}
		return c
	}
	return nil
}

func deref(s *string) string {
	if s == nil {
		return ""
	}
	return *s
}

// leveled is the effort a model offers, from the least to the most. Agents
// list the levels in either order; the common names tell which.
func leveled(effort *choice) *core.AgentChoice {
	if effort == nil {
		return nil
	}
	rank := func(v core.AgentValue) int {
		return slices.Index([]string{"none", "minimal", "low", "medium", "high", "xhigh", "max"}, v.ID)
	}
	c := &core.AgentChoice{Current: effort.Current, Values: slices.Clone(effort.Values)}
	if !slices.ContainsFunc(c.Values, func(v core.AgentValue) bool { return rank(v) < 0 }) {
		slices.SortStableFunc(c.Values, func(a, b core.AgentValue) int { return rank(a) - rank(b) })
	}
	return c
}

// options are the choices as the kernel gives them to products, with the
// effort of each model that efforts has.
func (c choices) options(efforts map[string]*core.AgentChoice) core.AgentOptions {
	var opts core.AgentOptions
	if c.model != nil {
		models := &core.AgentChoice{Current: c.model.Current, Values: slices.Clone(c.model.Values)}
		for i := range models.Values {
			models.Values[i].Effort = efforts[models.Values[i].ID]
		}
		opts.Model = models
	}
	if c.mode != nil {
		opts.Mode = &c.mode.AgentChoice
	}
	return opts
}

// settle sets the session's model, its effort, then its permission mode, to
// what the turn asks for. Setting one can change what the session offers of
// the next, so each is checked against the options the agent returned last.
func settle(ctx context.Context, conn *sdk.ClientSideConnection, name string, id sdk.SessionId, want core.AgentSettings, offer choices) error {
	if want.Model != "" {
		updated, err := set(ctx, conn, name, id, "model", offer.model, want.Model)
		if err != nil {
			return err
		}
		if updated != nil {
			offer = offered(updated, nil)
		}
	}
	if want.Effort != "" {
		updated, err := set(ctx, conn, name, id, "effort", offer.effort, want.Effort)
		if err != nil {
			return err
		}
		if updated != nil {
			offer = offered(updated, nil)
		}
	}
	if want.Mode != "" {
		if _, err := set(ctx, conn, name, id, "permission mode", offer.mode, want.Mode); err != nil {
			return err
		}
	}
	return nil
}

// set sets one choice of the session to want unless it already has it, and
// returns the config options the agent answers a set_config_option with.
func set(ctx context.Context, conn *sdk.ClientSideConnection, name string, id sdk.SessionId, item string, offer *choice, want string) ([]sdk.SessionConfigOption, error) {
	if offer == nil {
		return nil, fmt.Errorf("%w: agent %s offers no %s to choose, and the thread asks for %q", core.ErrAgentSetting, name, item, want)
	}
	if !slices.ContainsFunc(offer.Values, func(v core.AgentValue) bool { return v.ID == want }) {
		ids := make([]string, 0, len(offer.Values))
		for _, v := range offer.Values {
			ids = append(ids, v.ID)
		}
		return nil, fmt.Errorf("%w: agent %s offers no %s %q; it offers %s", core.ErrAgentSetting, name, item, want, strings.Join(ids, ", "))
	}
	if offer.Current == want {
		return nil, nil
	}
	if offer.configID == "" {
		if _, err := conn.SetSessionMode(ctx, sdk.SetSessionModeRequest{SessionId: id, ModeId: sdk.SessionModeId(want)}); err != nil {
			return nil, explainRequest(name, "session/set_mode", err)
		}
		return nil, nil
	}
	resp, err := conn.SetSessionConfigOption(ctx, sdk.SetSessionConfigOptionRequest{ValueId: &sdk.SetSessionConfigOptionValueId{
		SessionId: id, ConfigId: offer.configID, Value: sdk.SessionConfigValueId(want),
	}})
	if err != nil {
		return nil, explainRequest(name, "session/set_config_option", err)
	}
	for _, option := range resp.ConfigOptions {
		if option.Select == nil || option.Select.Id != offer.configID {
			continue
		}
		if got := string(option.Select.CurrentValue); got != want {
			return nil, fmt.Errorf("%w: agent %s set the %s to %q when asked for %q", core.ErrAgentSetting, name, item, got, want)
		}
		return resp.ConfigOptions, nil
	}
	return nil, fmt.Errorf("%w: agent %s no longer offers the %s after it was asked for %q", core.ErrAgentSetting, name, item, want)
}

// Options starts the agent in dir and reads the models its sessions offer
// with the effort each takes, and the permission modes: by session/options
// when the agent declares it, else from a new session it opens in dir. Only a
// session set to a model tells its effort, so session/options gives that of
// the current model alone.
func (r *Runner) Options(ctx context.Context, name, dir string) (core.AgentOptions, error) {
	agent, ok := r.agent(name)
	if !ok {
		return core.AgentOptions{}, fmt.Errorf("%w: %q", core.ErrUnknownAgent, name)
	}
	if dir == "" {
		return core.AgentOptions{}, errors.New("reading an agent's options needs a directory")
	}
	proc, err := start(ctx, agent, dir, r.env())
	if err != nil {
		return core.AgentOptions{}, err
	}
	conn := sdk.NewClientSideConnection(&optionsClient{}, proc.stdin, proc.stdout)
	options, readErr := readOptions(ctx, conn, agent, dir)
	exitErr := proc.close()
	if readErr != nil {
		return core.AgentOptions{}, proc.explain(readErr, exitErr)
	}
	return options, nil
}

func readOptions(ctx context.Context, conn *sdk.ClientSideConnection, agent config.AgentConfig, dir string) (core.AgentOptions, error) {
	info, err := initialize(ctx, conn, agent.Name)
	if err != nil {
		return core.AgentOptions{}, err
	}
	if info.AgentCapabilities.SessionCapabilities.Options != nil {
		resp, err := conn.UnstableSessionOptions(ctx, sdk.UnstableSessionOptionsRequest{Cwd: dir})
		if err != nil {
			return core.AgentOptions{}, explainRequest(agent.Name, "session/options", err)
		}
		offer := offered(resp.ConfigOptions, resp.Modes)
		efforts := map[string]*core.AgentChoice{}
		if offer.model != nil {
			efforts[offer.model.Current] = leveled(offer.effort)
		}
		return offer.options(efforts), nil
	}
	resp, err := conn.NewSession(ctx, sdk.NewSessionRequest{Cwd: dir, McpServers: []sdk.McpServer{}})
	if err != nil {
		return core.AgentOptions{}, explainRequest(agent.Name, "session/new", err)
	}
	offer := offered(resp.ConfigOptions, resp.Modes)
	if offer.model == nil || offer.effort == nil {
		return offer.options(nil), nil
	}
	efforts := map[string]*core.AgentChoice{offer.model.Current: leveled(offer.effort)}
	for _, m := range offer.model.Values {
		if m.ID == offer.model.Current {
			continue
		}
		updated, err := set(ctx, conn, agent.Name, resp.SessionId, "model", offer.model, m.ID)
		if err != nil {
			return core.AgentOptions{}, err
		}
		efforts[m.ID] = leveled(offered(updated, nil).effort)
	}
	return offer.options(efforts), nil
}

// optionsClient is the kernel's side of a process that only reports its
// options: it ignores what the agent reports and refuses what it asks.
type optionsClient struct {
	turnClient
}

func (*optionsClient) SessionUpdate(context.Context, sdk.SessionNotification) error {
	return nil
}

func (*optionsClient) RequestPermission(context.Context, sdk.RequestPermissionRequest) (sdk.RequestPermissionResponse, error) {
	return cancelledOutcome(), nil
}
