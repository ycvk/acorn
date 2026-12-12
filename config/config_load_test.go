package config

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestExpandHome(t *testing.T) {
	home, err := os.UserHomeDir()
	if err != nil {
		t.Skip("cannot determine home directory")
	}

	tests := []struct {
		input string
		want  string
	}{
		{"~/.acorn", filepath.Join(home, ".acorn")},
		{"~/", home},
		{"~", home},
		{"/absolute/path", "/absolute/path"},
		{"relative/path", "relative/path"},
		{"~user/something", "~user/something"},
		{"", ""},
	}

	for _, tt := range tests {
		got, err := expandHome(tt.input)
		if err != nil || got != tt.want {
			t.Errorf("expandHome(%q) = %q, want %q", tt.input, got, tt.want)
		}
	}
}

func TestResolveDirExpandsHome(t *testing.T) {
	home, err := os.UserHomeDir()
	if err != nil {
		t.Skip("cannot determine home directory")
	}

	got, err := ResolveDir("/any/config/dir", "~/.acorn")
	want := filepath.Join(home, ".acorn")
	if err != nil || got != want {
		t.Errorf("ResolveDir(_, ~/.acorn) = %q, want %q", got, want)
	}
}

func TestLoadExpandsHomeConfigPath(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)

	configDir := filepath.Join(home, ".acorn")
	if err := os.MkdirAll(configDir, 0o755); err != nil {
		t.Fatalf("mkdir config dir: %v", err)
	}
	configBody := `providers:
  - name: default
    model: test
    base_url: https://example.invalid/v1
    api_key: test
    temperature: 0.3
    max_output_tokens: 100
    timeout_seconds: 30
    enabled: true
runtime:
  storage_dir: state
mcp:
  providers: []
`
	if err := os.WriteFile(filepath.Join(configDir, "acorn.yaml"), []byte(configBody), 0o644); err != nil {
		t.Fatalf("write config: %v", err)
	}

	cfg, err := Load("~/.acorn/acorn.yaml")
	if err != nil {
		t.Fatalf("load home config path: %v", err)
	}
	if cfg.ConfigPath != filepath.Join(configDir, "acorn.yaml") {
		t.Fatalf("config path = %q, want %q", cfg.ConfigPath, filepath.Join(configDir, "acorn.yaml"))
	}
}

func TestLoadExpandsProviderAPIKeyEnvironment(t *testing.T) {
	t.Setenv("ACORN_TEST_API_KEY", "sk-from-env")
	dir := t.TempDir()
	configPath := filepath.Join(dir, "acorn.yaml")
	configBody := `providers:
  - name: default
    model: test
    base_url: https://example.invalid/v1
    api_key: ${ACORN_TEST_API_KEY}
    temperature: 0.3
    max_output_tokens: 100
    timeout_seconds: 30
    enabled: true
runtime:
  storage_dir: state
mcp:
  providers: []
`
	if err := os.WriteFile(configPath, []byte(configBody), 0o644); err != nil {
		t.Fatalf("write config: %v", err)
	}

	cfg, err := Load(configPath)
	if err != nil {
		t.Fatalf("load config: %v", err)
	}
	if got := cfg.Providers[0].APIKey; got != "sk-from-env" {
		t.Fatalf("provider api_key = %q, want env-expanded value", got)
	}
}

// The variables the secret fields name are recorded, so commands the agent
// runs can leave them out of their environment.
func TestLoadRecordsTheVariablesSecretsReferTo(t *testing.T) {
	path := filepath.Join(t.TempDir(), "acorn.yaml")
	body := `providers:
  - name: default
    model: test
    base_url: https://example.invalid/v1
    api_key: ${MODEL_KEY}
    enabled: true
runtime:
  storage_dir: state
review:
  api_key: $REVIEW_KEY
web_access:
  search:
    api_key: ${SEARCH_KEY}
mcp:
  providers:
    - name: files
      enabled: true
      transport: stdio
      command: files-mcp
      startup_timeout_seconds: 10
      env:
        FILES_TOKEN: ${FILES_TOKEN}
`
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{"FILES_TOKEN", "MODEL_KEY", "REVIEW_KEY", "SEARCH_KEY"}; !slices.Equal(cfg.SecretEnv, want) {
		t.Fatalf("secret env = %v, want %v", cfg.SecretEnv, want)
	}
}

func TestLoadReportsUnknownField(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "acorn.yaml")
	if err := os.WriteFile(path, []byte("totally_unknown_field: 1\n"), 0o600); err != nil {
		t.Fatalf("write config: %v", err)
	}
	_, err := Load(path)
	if err == nil {
		t.Fatal("expected error for unknown config field")
	}
	if !strings.Contains(err.Error(), "totally_unknown_field") {
		t.Fatalf("error should name the unknown field, got: %v", err)
	}
}

// The owner's schedule, budgets and approval rules are settings in the
// database, and the tuning numbers are constants; a config that still holds
// them stops the backend and names every such line.
func TestLoadRejectsWhatMovedOutOfTheConfig(t *testing.T) {
	path := filepath.Join(t.TempDir(), "acorn.yaml")
	body := `owner:
  timezone: Asia/Singapore
briefing:
  at: "09:00"
approval:
  require: ["mcp__*"]
context:
  window_tokens: 500000
`
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatalf("write config: %v", err)
	}
	_, err := Load(path)
	if err == nil {
		t.Fatal("a config with moved settings must be rejected")
	}
	for _, field := range []string{"owner", "briefing", "approval", "context"} {
		if !strings.Contains(err.Error(), "field "+field+" not found") {
			t.Fatalf("error should name %s: %v", field, err)
		}
	}
}

// Commands and files run on this computer; a config that still points at a
// workstation is rejected at that section.
func TestLoadRejectsTheWorkstationSection(t *testing.T) {
	path := filepath.Join(t.TempDir(), "acorn.yaml")
	if err := os.WriteFile(path, []byte("workstation:\n  url: http://127.0.0.1:7810\n  token: ${ACORN_WORKSTATION_TOKEN}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := Load(path); err == nil || !strings.Contains(err.Error(), "field workstation not found") {
		t.Fatalf("Load = %v", err)
	}
}

// The browser that renders pages is found on PATH by name or resolved
// against the config's directory.
func TestLoadResolvesTheChromiumPath(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "acorn.yaml")
	for value, want := range map[string]string{
		"":                       "",
		"chromium":               "chromium",
		"./bin/chromium":         filepath.Join(dir, "bin", "chromium"),
		"/Applications/Chromium": "/Applications/Chromium",
	} {
		if err := os.WriteFile(path, []byte(fmt.Sprintf("runtime:\n  storage_dir: state\n  chromium: %q\n", value)), 0o600); err != nil {
			t.Fatal(err)
		}
		cfg, err := Load(path)
		if err != nil || cfg.Runtime.Chromium != want {
			t.Fatalf("chromium %q = %q, %v; want %q", value, cfg.Runtime.Chromium, err, want)
		}
	}
}

// The product's sections are not the kernel's: a kernel config that holds
// them is rejected at each.
func TestLoadRejectsTheProductSections(t *testing.T) {
	path := filepath.Join(t.TempDir(), "acorn.yaml")
	body := "runtime:\n  storage_dir: state\nmemory:\n  embedding:\n    model: voyage-4\nwatch:\n  github_token: x\nbackup:\n  keep: 3\n"
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	_, err := Load(path)
	for _, want := range []string{"line 3: field memory not found", "line 6: field watch not found", "line 8: field backup not found"} {
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Fatalf("Load = %v, want it to say %q", err, want)
		}
	}
}

// The kernel has no storage directory of its own; a missing file is
// reported with its path and names no command.
func TestLoadNeedsTheStorageDirAndAnExistingFile(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "acorn.yaml")
	if err := os.WriteFile(path, []byte("providers: []\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := Load(path); err == nil || !strings.Contains(err.Error(), "runtime.storage_dir is required") {
		t.Fatalf("Load = %v", err)
	}
	missing := filepath.Join(dir, "missing.yaml")
	_, err := Load(missing)
	if !errors.Is(err, os.ErrNotExist) || err.Error() != "config file not found at "+missing+": open "+missing+": no such file or directory" {
		t.Fatalf("Load(missing) = %v", err)
	}
}

func TestLoadFailsWhenStorageDirCannotResolve(t *testing.T) {
	const body = `providers:
  - name: default
    model: test
    base_url: https://example.invalid/v1
    api_key: test
    temperature: 0.3
    max_output_tokens: 100
    timeout_seconds: 30
    enabled: true
runtime:
  storage_dir: %s
`
	for _, tc := range []struct {
		name, storageDir, home, wantErr string
	}{
		{"empty", `""`, t.TempDir(), "runtime.storage_dir is required"},
		{"no home", "~/.acorn", "", `expand ~ in "~/.acorn"`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("HOME", tc.home)
			configPath := filepath.Join(t.TempDir(), "acorn.yaml")
			if err := os.WriteFile(configPath, []byte(fmt.Sprintf(body, tc.storageDir)), 0o644); err != nil {
				t.Fatal(err)
			}
			if _, err := Load(configPath); err == nil || !strings.Contains(err.Error(), tc.wantErr) {
				t.Fatalf("err = %v, want it to mention %q", err, tc.wantErr)
			}
		})
	}
}

func TestLoadRejectsEmptyPath(t *testing.T) {
	if _, err := Load("  "); err == nil {
		t.Fatal("Load with empty path must fail instead of falling back to a repo-relative example config")
	}
}

func TestLoadExpandsMCPProviderEnvironment(t *testing.T) {
	t.Setenv("ACORN_TEST_MCP_TOKEN", "mcp-from-env")
	dir := t.TempDir()
	configPath := filepath.Join(dir, "acorn.yaml")
	configBody := `providers:
  - name: default
    model: test
    base_url: https://example.invalid/v1
    api_key: sk-test
    temperature: 0.3
    max_output_tokens: 100
    timeout_seconds: 30
    enabled: true
runtime:
  storage_dir: state
mcp:
  providers:
    - name: files
      enabled: true
      transport: stdio
      command: mcp-files
      startup_timeout_seconds: 10
      env:
        TOKEN: ${ACORN_TEST_MCP_TOKEN}
        MODE: read
`
	if err := os.WriteFile(configPath, []byte(configBody), 0o644); err != nil {
		t.Fatalf("write config: %v", err)
	}
	cfg, err := Load(configPath)
	if err != nil {
		t.Fatalf("load config: %v", err)
	}
	if got := cfg.MCP.Providers[0].Env; got["TOKEN"] != "mcp-from-env" || got["MODE"] != "read" {
		t.Fatalf("mcp provider env = %v", got)
	}
}
