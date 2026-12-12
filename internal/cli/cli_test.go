package cli

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/ycvk/acorn/internal/api"
)

func TestRunWithoutArgsReturnsUsage(t *testing.T) {
	err := Run(context.Background(), nil)
	if err == nil {
		t.Fatal("Run() without args should return usage error")
	}
	for _, want := range []string{"Usage:", "acorn doctor", "acorn run"} {
		if !strings.Contains(err.Error(), want) {
			t.Fatalf("Run() usage error should contain %q, got %q", want, err.Error())
		}
	}
	for _, removed := range []string{"acorn chat", "acorn continue", "acorn serve [", "acorn pair", "acorn token", "acorn devices"} {
		if strings.Contains(err.Error(), removed) {
			t.Fatalf("Run() usage error should not contain removed command %q, got %q", removed, err.Error())
		}
	}
}

func TestRunRejectsTopLevelFlagsWithoutCommand(t *testing.T) {
	err := Run(context.Background(), []string{"-c", "configs/acorn.local.yaml"})
	if err == nil {
		t.Fatal("Run() with top-level flags should return usage error")
	}
	if !strings.Contains(err.Error(), "Usage:") {
		t.Fatalf("Run() should return usage text, got %q", err.Error())
	}
}

func TestRunUsageIncludesOperatorCommands(t *testing.T) {
	body := usageText()
	for _, want := range []string{
		`acorn doctor [-c path] [--json]`,
	} {
		if !strings.Contains(body, want) {
			t.Fatalf("usageText should contain %q, got:\n%s", want, body)
		}
	}
	if !strings.Contains(body, `acorn run [-c path] [--json] [--repo dir [--here]] "task input"`) {
		t.Fatalf("usageText should contain acorn run, got:\n%s", body)
	}
	for _, removed := range []string{"acorn chat", "acorn continue", "acorn serve [", "acorn pair", "acorn token", "acorn devices"} {
		if strings.Contains(body, removed) {
			t.Fatalf("usageText should not contain removed command %q, got:\n%s", removed, body)
		}
	}
}

func TestDefaultConfigPathUsesHomeAcorn(t *testing.T) {
	if defaultConfigPath != "~/.acorn/acorn.yaml" {
		t.Fatalf("defaultConfigPath = %q, want ~/.acorn/acorn.yaml", defaultConfigPath)
	}
}

func TestRenderDoctorSummaryIncludesGroupedSectionsAndProviderErrors(t *testing.T) {
	summary := renderDoctorSummary(api.SystemCapabilities{
		Summary: api.SystemCapabilitySummary{
			ToolCount:                  3,
			SkillCount:                 2,
			MCPConfiguredProviderCount: 2,
			MCPEnabledProviderCount:    2,
			MCPHealthyProviderCount:    1,
		},
		Model:            api.SystemModelCapabilities{Name: "gpt-4.1-mini"},
		RuntimeReadiness: &api.RuntimeReadiness{Status: api.RuntimeReadinessBlocked, Reason: "model.api_key is required"},
		Tools: []api.SystemToolCapability{
			{Name: "read_file", Enabled: true, Risk: "read_only", Source: "local", Kind: "native", Category: "read", HealthState: "healthy"},
			{Name: "run_command", Enabled: false, Risk: "escape_hatch", Source: "local", Kind: "native", Category: "execute", HealthState: "disabled"},
		},
		Skills: api.SystemSkillCapabilities{
			Count:           2,
			EligibleCount:   1,
			IneligibleCount: 1,
			InvalidCount:    1,
			Items: []api.SystemSkillSummary{
				{Name: "inspect-repo", Eligible: true},
				{Name: "ship-patch", Eligible: false, DisabledReasons: []string{"missing run_command"}},
			},
			Problems: []api.SystemSkillProblem{
				{Name: "bad-frontmatter", Error: "invalid yaml"},
			},
		},
		MCPProviders: []api.SystemMCPProviderCapability{
			{Name: "healthy", Configured: true, Enabled: true, Transport: "stdio", StartupStatus: "healthy", ToolCount: 2, DiscoveredToolNames: []string{"echo", "inspect"}},
			{Name: "broken", Configured: true, Enabled: true, Transport: "stdio", StartupStatus: "failed", ToolCount: 0, ConfiguredToolNames: []string{"search"}, Error: "discover MCP tools: boom"},
		},
	}, "")

	for _, want := range []string{
		"Execution",
		"Tools",
		"Skills",
		"MCP providers",
		"Ready: not ready",
		"Error: model.api_key is required",
		"ship-patch: ineligible (missing run_command)",
		"bad-frontmatter error=invalid yaml",
	} {
		if !strings.Contains(summary, want) {
			t.Fatalf("doctor summary should contain %q, got:\n%s", want, summary)
		}
	}
	for _, want := range []string{
		"healthy: [stdio] healthy tools=2 discovered=echo,inspect",
		"broken: [stdio] failed tools=0 configured=search",
		"Error: discover MCP tools: boom",
	} {
		if !strings.Contains(summary, want) {
			t.Fatalf("doctor summary should contain provider detail %q, got:\n%s", want, summary)
		}
	}
}

func TestDoctorJSONModeKeepsCanonicalCapabilitySchema(t *testing.T) {
	body, err := json.Marshal(api.SystemCapabilities{
		Summary: api.SystemCapabilitySummary{
			MCPConfiguredProviderCount: 1,
		},
		Tools: []api.SystemToolCapability{{Name: "read_file", Enabled: true, Risk: "read_only", Source: "local", Kind: "native", Category: "read", HealthState: "healthy"}},
		Skills: api.SystemSkillCapabilities{
			Count: 1,
			Items: []api.SystemSkillSummary{{Name: "inspect-repo", Eligible: true}},
		},
		MCPProviders: []api.SystemMCPProviderCapability{
			{Name: "broken", Configured: true, Enabled: true, Error: "provider failed"},
		},
	})
	if err != nil {
		t.Fatalf("json.Marshal(SystemCapabilities) error = %v", err)
	}
	jsonText := string(body)
	for _, want := range []string{
		"\"summary\"",
		"\"tools\"",
		"\"skills\"",
		"\"mcp_providers\"",
		"\"error\":\"provider failed\"",
		"\"name\":\"inspect-repo\"",
	} {
		if !strings.Contains(jsonText, want) {
			t.Fatalf("doctor json should contain %q, got %s", want, jsonText)
		}
	}
}
