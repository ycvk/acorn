package config

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestLoadReadsTheAgents(t *testing.T) {
	cfg, err := loadAgents(t, `agents:
  - name: antigravity
    command: [agy, acp]
  - name: grok
    command: [grok, agent, stdio]
    protocol: acp
  - name: claude
    command: [claude]
    protocol: claude-code
  - name: codex
    command: [codex]
    protocol: codex
`)
	if err != nil {
		t.Fatal(err)
	}
	if names := cfg.AgentNames(); !slices.Equal(names, []string{"antigravity", "grok", "claude", "codex"}) {
		t.Fatalf("agent names = %v", names)
	}
	grok, ok := cfg.Agent("grok")
	if !ok || !slices.Equal(grok.Command, []string{"grok", "agent", "stdio"}) {
		t.Fatalf("grok = %+v, %v", grok, ok)
	}
	if _, ok := cfg.Agent("missing"); ok {
		t.Fatal("an agent the config does not name was found")
	}
	for name, want := range map[string]bool{"antigravity": false, "grok": false, "claude": true, "codex": false} {
		if agent, _ := cfg.Agent(name); agent.SpeaksClaudeCode() != want {
			t.Fatalf("%s speaks Claude Code: %v", name, agent.SpeaksClaudeCode())
		}
	}
	for name, want := range map[string]bool{"antigravity": false, "grok": false, "claude": false, "codex": true} {
		if agent, _ := cfg.Agent(name); agent.SpeaksCodex() != want {
			t.Fatalf("%s speaks Codex: %v", name, agent.SpeaksCodex())
		}
	}
}

func TestLoadRejectsBadAgents(t *testing.T) {
	for name, tc := range map[string]struct{ body, want string }{
		"no name":    {"agents:\n  - command: [agy, acp]\n", "agents[0].name is required"},
		"whitespace": {"agents:\n  - name: my agent\n    command: [agy, acp]\n", `agents[0].name "my agent" has whitespace`},
		"twice":      {"agents:\n  - name: a\n    command: [agy]\n  - name: a\n    command: [grok]\n", `agents[1].name "a" is used twice`},
		"no command": {"agents:\n  - name: a\n", "agents[a].command needs the program to run"},
		"blank":      {"agents:\n  - name: a\n    command: [\" \"]\n", "agents[a].command needs the program to run"},
		"misspelt":   {"agents:\n  - name: a\n    commands: [agy]\n", "commands"},
		"protocol":   {"agents:\n  - name: a\n    command: [agy]\n    protocol: mcp\n", `agents[a].protocol "mcp" is none of acp, claude-code or codex`},
	} {
		t.Run(name, func(t *testing.T) {
			_, err := loadAgents(t, tc.body)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("err = %v, want it to contain %q", err, tc.want)
			}
		})
	}
}

func loadAgents(t *testing.T, agents string) (*Config, error) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "acorn.yaml")
	body := "runtime:\n  storage_dir: .acorn\n" + agents
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	return Load(path)
}
