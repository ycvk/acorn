package cli

import (
	"strings"
	"testing"
	"time"

	"github.com/ycvk/acorn/internal/api"
	"github.com/ycvk/acorn/internal/config"
	"github.com/ycvk/acorn/internal/oak/domain"
	"github.com/ycvk/acorn/internal/oak/knowledge"
	"github.com/ycvk/acorn/internal/oak/settings"
	"github.com/ycvk/acorn/internal/skills"
	"github.com/ycvk/acorn/internal/wire"
)

func mustContainAll(t *testing.T, body string, values []string) {
	t.Helper()
	for _, value := range values {
		if !strings.Contains(body, value) {
			t.Fatalf("expected %q to contain %q", body, value)
		}
	}
}

func TestRenderDoctorProviderLineWithTransportAndStatus(t *testing.T) {
	cases := []struct {
		name     string
		provider api.SystemMCPProviderCapability
		wantSubs []string
	}{
		{
			name: "healthy stdio provider",
			provider: api.SystemMCPProviderCapability{
				Name:          "my-server",
				Configured:    true,
				Enabled:       true,
				Transport:     "stdio",
				StartupStatus: "healthy",
				ToolCount:     3,
			},
			wantSubs: []string{"[stdio]", "healthy", "tools=3"},
		},
		{
			name: "failed sse provider",
			provider: api.SystemMCPProviderCapability{
				Name:          "remote-server",
				Configured:    true,
				Enabled:       true,
				Transport:     "sse",
				StartupStatus: "failed",
				Error:         "connection refused",
				ToolCount:     0,
			},
			wantSubs: []string{"[sse]", "failed", "tools=0"},
		},
		{
			name: "degraded streamable_http provider",
			provider: api.SystemMCPProviderCapability{
				Name:          "partial-server",
				Configured:    true,
				Enabled:       true,
				Transport:     "streamable_http",
				StartupStatus: "degraded",
				ToolCount:     1,
			},
			wantSubs: []string{"[streamable_http]", "degraded", "tools=1"},
		},
		{
			name: "disabled provider shows no transport",
			provider: api.SystemMCPProviderCapability{
				Name:       "disabled-server",
				Configured: true,
				Enabled:    false,
				Transport:  "stdio",
				ToolCount:  0,
			},
			wantSubs: []string{"disabled", "tools=0"},
		},
		{
			name: "unprobed provider is not called healthy",
			provider: api.SystemMCPProviderCapability{
				Name:       "unprobed-server",
				Configured: true,
				Enabled:    true,
				Transport:  "stdio",
			},
			wantSubs: []string{"[stdio]", "not probed", "tools=0"},
		},
		{
			name: "expired auth fails a provider that started",
			provider: api.SystemMCPProviderCapability{
				Name:          "oauth-server",
				Configured:    true,
				Enabled:       true,
				Transport:     "streamable_http",
				StartupStatus: "healthy",
				AuthStatus:    "expired",
				ToolCount:     3,
			},
			wantSubs: []string{"[streamable_http]", "failed", "auth=expired"},
		},
		{
			name: "empty transport is visible",
			provider: api.SystemMCPProviderCapability{
				Name:          "legacy-server",
				Configured:    true,
				Enabled:       true,
				Transport:     "",
				StartupStatus: "healthy",
				ToolCount:     2,
			},
			wantSubs: []string{"[missing transport]", "healthy", "tools=2"},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			line := renderDoctorProviderLine(tc.provider)
			mustContainAll(t, line, tc.wantSubs)
			if tc.provider.Enabled && tc.provider.Error != "" && !strings.Contains(line, tc.provider.Name) {
				t.Fatalf("expected provider name %q in line, got %q", tc.provider.Name, line)
			}
		})
	}
}

func TestRenderDoctorProviderLineErrorSubline(t *testing.T) {
	snapshot := api.SystemCapabilities{
		RuntimeReadiness: &api.RuntimeReadiness{Status: api.RuntimeReadinessReady},
		Summary: api.SystemCapabilitySummary{
			ToolCount:                  3,
			EnabledToolCount:           3,
			MCPConfiguredProviderCount: 1,
			MCPEnabledProviderCount:    1,
			MCPHealthyProviderCount:    0,
		},
		Tools: []api.SystemToolCapability{
			{Name: "read_file", Enabled: true, Risk: "read_only", Source: "local", Kind: "native", Category: "read", HealthState: "healthy"},
			{Name: "create_file", Enabled: true, Risk: "mutation", Source: "local", Kind: "native", Category: "write", HealthState: "healthy"},
			{Name: "run_command", Enabled: true, Risk: "escape_hatch", Source: "local", Kind: "native", Category: "execute", HealthState: "healthy"},
		},
		MCPProviders: []api.SystemMCPProviderCapability{
			{
				Name:          "failing-server",
				Configured:    true,
				Enabled:       true,
				Transport:     "sse",
				StartupStatus: "failed",
				Error:         "discover MCP tools: connection refused",
				ToolCount:     0,
			},
		},
	}

	summary := renderDoctorSummary(snapshot, "")
	mustContainAll(t, summary, []string{
		"[sse] failed",
		"Error:",
		"discover MCP tools: connection refused",
	})
}

func TestRenderDoctorProviderLineDoesNotPrintCircuitState(t *testing.T) {
	line := renderDoctorProviderLine(api.SystemMCPProviderCapability{
		Name:          "provider",
		Configured:    true,
		Enabled:       true,
		Transport:     "stdio",
		StartupStatus: "failed",
		Error:         "connection refused",
		ToolCount:     0,
		AuthStatus:    "expired",
	})
	mustContainAll(t, line, []string{"provider", "failed", "auth=expired"})
	if strings.Contains(line, "circuit=") || strings.Contains(line, "last_reconnect=") || strings.Contains(line, "failures=") {
		t.Fatalf("doctor provider line must not print removed circuit fields: %q", line)
	}
}

func TestRenderDoctorKnowledge(t *testing.T) {
	got := renderDoctorKnowledge(knowledge.Status{Notes: 12})
	for _, want := range []string{"Knowledge base", "Notes: 12"} {
		if !strings.Contains(got, want) {
			t.Fatalf("knowledge section lacks %q:\n%s", want, got)
		}
	}
}

func TestRenderDoctorWatches(t *testing.T) {
	got := renderDoctorWatches(&config.Config{}, settings.Values{Timezone: "Asia/Shanghai", BriefingAt: "08:00"}, []domain.Watch{
		{ID: 1, Name: "blog", Status: domain.WatchActive},
		{ID: 2, Name: "shop", Status: domain.WatchFailing, LastError: "HTTP 403"},
	})
	for _, want := range []string{"Summary: 2 total, 1 active, 1 failing, 0 paused", "RSSHub: not configured", "Morning briefing: 08:00 Asia/Shanghai", "#2 shop failing: HTTP 403"} {
		if !strings.Contains(got, want) {
			t.Fatalf("watches section lacks %q:\n%s", want, got)
		}
	}
}

func TestRenderDoctorReview(t *testing.T) {
	for status, want := range map[wire.ReviewStatus]string{
		{State: "off"}:                        "Action review: off (review.api_key is not configured; only approval rules gate calls)",
		{State: "on", Model: "subq-snap-1.1"}: "Action review: on subq-snap-1.1",
		{State: "error", Model: "subq-snap-1.1", Error: "review: HTTP 401"}: "Action review: error subq-snap-1.1: review: HTTP 401",
	} {
		if got := renderDoctorReview(status); got != want {
			t.Fatalf("got %q, want %q", got, want)
		}
	}
}

func TestRenderDoctorRetiredStorage(t *testing.T) {
	got := renderDoctorRetiredStorage([]wire.RetiredDir{{Name: "attachments", Path: "/srv/acorn/workspace/attachments", Held: "images shared with the removed share capture"}})
	want := "Retired storage: /srv/acorn/workspace/attachments holds images shared with the removed share capture; Acorn no longer reads or backs it up, so keep what you want from it and delete it"
	if got != want {
		t.Fatalf("got %q, want %q", got, want)
	}
}

func TestRenderDoctorWorkstation(t *testing.T) {
	for _, tc := range []struct {
		status wire.WorkstationStatus
		want   string
	}{
		{wire.WorkstationStatus{State: "off"}, "Workstation: off (workstation.url is not configured; shell, job, follow_up, files and send_file are disabled)"},
		{wire.WorkstationStatus{State: "ok", URL: "http://127.0.0.1:7810", Home: "/home/agent"}, "Workstation: ok http://127.0.0.1:7810 home=/home/agent"},
		{wire.WorkstationStatus{State: "ok", URL: "http://127.0.0.1:7810", Home: "/home/agent", Browser: &wire.BrowserStatus{State: "connected", Connected: []string{"afc17aef"}}},
			"Workstation: ok http://127.0.0.1:7810 home=/home/agent\n  Browser: connected afc17aef"},
		{wire.WorkstationStatus{State: "unreachable", URL: "http://127.0.0.1:7810", Error: "connection refused"}, "Workstation: unreachable http://127.0.0.1:7810: connection refused"},
	} {
		if got := renderDoctorWorkstation(tc.status); got != tc.want {
			t.Fatalf("got %q, want %q", got, tc.want)
		}
	}
}

func TestRenderDoctorPackageToolsSaysWhyAServerDoesNotServe(t *testing.T) {
	got := renderDoctorPackageTools([]skills.ServerReport{
		{Skill: "fetch", Command: "uvx mcp-server-fetch", State: "ready"},
		{Skill: "github", Command: "npx github-mcp", State: "missing_secrets", MissingSecrets: []string{"GITHUB_TOKEN"}},
		{Skill: "broken", Command: "./server", State: "failed", Error: "exit status 1"},
		{Skill: "idle", Command: "uvx idle", State: "stopped"},
		{Skill: "remote", Command: "uvx remote", State: "off"},
	})
	mustContainAll(t, got, []string{
		"Package tools",
		"- fetch (uvx mcp-server-fetch): ready",
		"- github (npx github-mcp): missing secrets GITHUB_TOKEN; set each with acorn skills secret set github NAME",
		"- broken (./server): failed: exit status 1",
		"- idle (uvx idle): not running; it starts with the next run that uses the skill",
		"- remote (uvx remote): off (workstation.url is not configured)",
	})
}

func TestRenderDoctorPackageTriggersSaysWhenEachFires(t *testing.T) {
	loc := time.FixedZone("CST", 8*3600)
	next := time.Date(2026, 10, 17, 2, 30, 0, 0, time.UTC)
	got := renderDoctorPackageTriggers([]skills.TriggerReport{
		{Trigger: "price-watch/price", Schedule: "*/30 * * * *", Deliver: "immediate", Run: "scripts/check.sh", State: "scheduled", NextAt: next},
		{Trigger: "price-watch/feed", Schedule: "0 * * * *", Deliver: "digest", Run: "scripts/feed.sh", State: "failing", NextAt: next, Failures: 5, LastError: "the command exited with status 1"},
		{Trigger: "issues/weekly", Schedule: "0 9 * * 1", Deliver: "digest", Run: "scripts/weekly.py", State: "missing_secrets", MissingSecrets: []string{"GITHUB_TOKEN"}},
		{Trigger: "news/daily", Schedule: "0 7 * * *", Deliver: "digest", Run: "scripts/news.py", State: "unscheduled"},
	}, loc)
	mustContainAll(t, got, []string{
		"Package triggers",
		`- price-watch/price ("*/30 * * * *", immediate, scripts/check.sh): next at 2026-10-17 10:30`,
		`- price-watch/feed ("0 * * * *", digest, scripts/feed.sh): failing after 5 failures in a row, next try at 2026-10-17 10:30: the command exited with status 1`,
		`- issues/weekly ("0 9 * * 1", digest, scripts/weekly.py): does not run until its secrets GITHUB_TOKEN are set with acorn skills secret set`,
		`- news/daily ("0 7 * * *", digest, scripts/news.py): the wake scheduler schedules it on its next tick`,
	})
}
