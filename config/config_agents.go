package config

import (
	"fmt"
	"strings"
	"unicode"
)

// The protocols the kernel speaks to agents: the Agent Client Protocol, and
// Claude Code's stream-json control protocol.
const (
	AgentProtocolACP        = "acp"
	AgentProtocolClaudeCode = "claude-code"
)

// AgentConfig is an external agent: the name a thread is opened with, the
// command that starts the agent and the protocol the kernel speaks to it,
// AgentProtocolACP when left out. The agent signs in with its own command
// line; the config holds no key for it.
type AgentConfig struct {
	Name     string   `yaml:"name"`
	Command  []string `yaml:"command"`
	Protocol string   `yaml:"protocol"`
}

// SpeaksClaudeCode reports whether the kernel drives the agent over Claude
// Code's own protocol.
func (a AgentConfig) SpeaksClaudeCode() bool {
	return a.Protocol == AgentProtocolClaudeCode
}

// Agent returns the agent configured under name.
func (c *Config) Agent(name string) (AgentConfig, bool) {
	for _, agent := range c.Agents {
		if agent.Name == name {
			return agent, true
		}
	}
	return AgentConfig{}, false
}

// AgentNames lists the configured agents in the config's order.
func (c *Config) AgentNames() []string {
	names := make([]string, 0, len(c.Agents))
	for _, agent := range c.Agents {
		names = append(names, agent.Name)
	}
	return names
}

func (c *Config) validateAgents() error {
	seen := make(map[string]bool, len(c.Agents))
	for i, agent := range c.Agents {
		switch {
		case agent.Name == "":
			return fmt.Errorf("agents[%d].name is required", i)
		case strings.ContainsFunc(agent.Name, unicode.IsSpace):
			return fmt.Errorf("agents[%d].name %q has whitespace", i, agent.Name)
		case seen[agent.Name]:
			return fmt.Errorf("agents[%d].name %q is used twice", i, agent.Name)
		case len(agent.Command) == 0 || strings.TrimSpace(agent.Command[0]) == "":
			return fmt.Errorf("agents[%s].command needs the program to run", agent.Name)
		case agent.Protocol != "" && agent.Protocol != AgentProtocolACP && agent.Protocol != AgentProtocolClaudeCode:
			return fmt.Errorf("agents[%s].protocol %q is neither %s nor %s", agent.Name, agent.Protocol, AgentProtocolACP, AgentProtocolClaudeCode)
		}
		seen[agent.Name] = true
	}
	return nil
}
