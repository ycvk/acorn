package codex

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ycvk/acorn/core"
)

func TestVersionParsingAndComparison(t *testing.T) {
	if got := parseUserAgentVersion("acorn/0.180.0 (Mac OS 27.2.1; arm64)"); got != "0.180.0" {
		t.Fatalf("version = %q", got)
	}
	if got := parseUserAgentVersion("no-slash"); got != "" {
		t.Fatalf("unexpected version = %q", got)
	}
	for _, tc := range []struct {
		have, min string
		want      bool
	}{
		{"0.179.9", "0.180.0", true},
		{"0.180.0", "0.180.0", false},
		{"0.180.1", "0.180.0", false},
		{"0.181.0-alpha.1", "0.180.0", false},
		{"1.0.0", "0.180.0", false},
		{"", "0.180.0", true},
		{"bad", "0.180.0", true},
	} {
		if got := olderThan(tc.have, tc.min); got != tc.want {
			t.Errorf("olderThan(%q, %q) = %v, want %v", tc.have, tc.min, got, tc.want)
		}
	}
}

func TestFormatTurnErrorAndAuthClassification(t *testing.T) {
	quota := &turnError{
		Message:        "Credit balance exhausted",
		CodexErrorInfo: json.RawMessage(`"usageLimitExceeded"`),
	}
	if got := formatTurnError(quota); got != "usageLimitExceeded: Credit balance exhausted" {
		t.Fatalf("quota = %q", got)
	}
	if quota.isAuth() {
		t.Fatal("quota error classified as auth")
	}

	http429 := &turnError{
		Message:        "Too many requests",
		CodexErrorInfo: json.RawMessage(`{"httpConnectionFailed":{"httpStatusCode":429}}`),
	}
	if got := formatTurnError(http429); got != "httpConnectionFailed (HTTP 429): Too many requests" {
		t.Fatalf("http429 = %q", got)
	}

	auth := &turnError{
		Message:        "Invalid token",
		CodexErrorInfo: json.RawMessage(`"unauthorized"`),
	}
	if !auth.isAuth() {
		t.Fatal("unauthorized not classified as auth")
	}
	http401 := &turnError{
		Message:        "Unauthorized",
		CodexErrorInfo: json.RawMessage(`{"responseStreamConnectionFailed":{"httpStatusCode":401}}`),
	}
	if !http401.isAuth() {
		t.Fatal("HTTP 401 not classified as auth")
	}
}

func TestRateLimitSnapshotConversion(t *testing.T) {
	snap := rateLimitSnapshot{
		LimitID:   "codex",
		Primary:   &rateLimitWindow{UsedPercent: 79, WindowDurationMins: 300, ResetsAt: 1800000000},
		Secondary: &rateLimitWindow{UsedPercent: 100, WindowDurationMins: 10080, ResetsAt: 1800100000},
	}
	got := snap.toAgentLimits()
	if got.Status != "rejected" {
		t.Fatalf("status = %q, want rejected", got.Status)
	}
	if len(got.Windows) != 2 {
		t.Fatalf("windows = %+v", got.Windows)
	}
	if got.Windows[0].Name != "five_hour" || got.Windows[0].Utilization != 0.79 || got.Windows[0].Status != "allowed" {
		t.Fatalf("primary = %+v", got.Windows[0])
	}
	if got.Windows[1].Name != "seven_day" || got.Windows[1].Utilization != 1.0 || got.Windows[1].Status != "rejected" {
		t.Fatalf("secondary = %+v", got.Windows[1])
	}
}

func TestFileChangeDiffsReconstructOldAndNew(t *testing.T) {
	dir := t.TempDir()
	existing := filepath.Join(dir, "main.go")
	if err := os.WriteFile(existing, []byte("package main\n\nfunc main() {\n\tprintln(\"old\")\n}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	diffs := fileChangeDiffs(dir, []fileUpdateChange{
		{
			Path: "main.go",
			Kind: json.RawMessage(`{"type":"update"}`),
			Diff: "@@ -3,3 +3,3 @@\n func main() {\n-\tprintln(\"old\")\n+\tprintln(\"new\")\n }",
		},
		{
			Path: "added.txt",
			Kind: json.RawMessage(`{"type":"add"}`),
			Diff: "@@ -0,0 +1,2 @@\n+hello\n+world",
		},
	})
	if len(diffs) != 2 {
		t.Fatalf("diffs = %+v", diffs)
	}
	if diffs[0].Path != existing || !strings.Contains(diffs[0].Old, `println("old")`) || !strings.Contains(diffs[0].New, `println("new")`) {
		t.Fatalf("update diff = %+v", diffs[0])
	}
	if diffs[1].Old != "" || diffs[1].New != "hello\nworld" {
		t.Fatalf("add diff = %+v", diffs[1])
	}
}

func TestResolveSettingsValidatesModelEffortAndMode(t *testing.T) {
	p := &process{
		models: []modelInfo{
			{
				ID:        "gpt-6-luna",
				Model:     "gpt-6-luna",
				IsDefault: true,
				SupportedReasoningEfforts: []reasoningEffortSpec{
					{ReasoningEffort: "low"},
					{ReasoningEffort: "medium"},
				},
			},
		},
	}
	p.agent.Name = "codex"
	modelID, effort, spec, err := p.resolveSettings(core.AgentSettings{})
	if err != nil || modelID != "gpt-6-luna" || effort != "" || spec.approvalPolicy != "untrusted" {
		t.Fatalf("default settings = (%q, %q, %+v, %v)", modelID, effort, spec, err)
	}
	modelID, effort, spec, err = p.resolveSettings(core.AgentSettings{Model: "gpt-6-luna", Effort: "low", Mode: modeOnRequest})
	if err != nil || modelID != "gpt-6-luna" || effort != "low" || spec.approvalPolicy != "on-request" || spec.sandbox != "workspace-write" {
		t.Fatalf("on-request settings = (%q, %q, %+v, %v)", modelID, effort, spec, err)
	}
	if _, _, _, err := p.resolveSettings(core.AgentSettings{Model: "nope"}); !errors.Is(err, core.ErrAgentSetting) {
		t.Fatalf("unknown model err = %v", err)
	}
	if _, _, _, err := p.resolveSettings(core.AgentSettings{Effort: "max"}); !errors.Is(err, core.ErrAgentSetting) {
		t.Fatalf("unsupported effort err = %v", err)
	}
	if _, _, _, err := p.resolveSettings(core.AgentSettings{Mode: "weird"}); !errors.Is(err, core.ErrAgentSetting) {
		t.Fatalf("unknown mode err = %v", err)
	}
}

func TestBuildTurnInputEncodesImagesAsDataURLs(t *testing.T) {
	in := buildTurnInput("check this", []core.AgentImage{{MIME: "image/png", Data: []byte("abc")}})
	if len(in) != 2 {
		t.Fatalf("input len = %d", len(in))
	}
	if in[0]["type"] != "text" || in[0]["text"] != "check this" {
		t.Fatalf("text item = %+v", in[0])
	}
	if in[1]["type"] != "image" || in[1]["url"] != "data:image/png;base64,YWJj" {
		t.Fatalf("image item = %+v", in[1])
	}
}
