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

// choices are the model and the permission mode a session offers.
type choices struct {
	model, mode *choice
}

// offered reads the choices of a session from what the agent reports: its
// config options when it reports any, the first select of category model
// and of category mode, else its modes for the permission mode.
func offered(options []sdk.SessionConfigOption, modes *sdk.SessionModeState) choices {
	if len(options) > 0 {
		return choices{
			model: selectOf(options, sdk.SessionConfigOptionCategoryModel),
			mode:  selectOf(options, sdk.SessionConfigOptionCategoryMode),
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

// options are the choices as the kernel gives them to products.
func (c choices) options() core.AgentOptions {
	var opts core.AgentOptions
	if c.model != nil {
		opts.Model = &c.model.AgentChoice
	}
	if c.mode != nil {
		opts.Mode = &c.mode.AgentChoice
	}
	return opts
}

// settle sets the session's model, then its permission mode, to what the
// turn asks for. Setting the model can change the modes the session offers,
// so the mode is checked against the options the agent returns for it.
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

// Options starts the agent in dir and reads the model and the permission
// mode its sessions offer: by session/options when the agent declares it,
// else from a new session it opens in dir.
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
	offer, readErr := readOptions(ctx, conn, agent, dir)
	exitErr := proc.close()
	if readErr != nil {
		return core.AgentOptions{}, proc.explain(readErr, exitErr)
	}
	return offer.options(), nil
}

func readOptions(ctx context.Context, conn *sdk.ClientSideConnection, agent config.AgentConfig, dir string) (choices, error) {
	info, err := initialize(ctx, conn, agent.Name)
	if err != nil {
		return choices{}, err
	}
	if info.AgentCapabilities.SessionCapabilities.Options != nil {
		resp, err := conn.UnstableSessionOptions(ctx, sdk.UnstableSessionOptionsRequest{Cwd: dir})
		if err != nil {
			return choices{}, explainRequest(agent.Name, "session/options", err)
		}
		return offered(resp.ConfigOptions, resp.Modes), nil
	}
	resp, err := conn.NewSession(ctx, sdk.NewSessionRequest{Cwd: dir, McpServers: []sdk.McpServer{}})
	if err != nil {
		return choices{}, explainRequest(agent.Name, "session/new", err)
	}
	return offered(resp.ConfigOptions, resp.Modes), nil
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
