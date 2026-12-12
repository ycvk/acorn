package config

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestDefaultConfigValues(t *testing.T) {
	cfg := DefaultConfig()
	for _, tt := range []struct {
		name      string
		got, want any
	}{
		{"runtime.storage_dir", cfg.Runtime.StorageDir, "~/.acorn"},
		{"backup.keep", cfg.Backup.Keep, 14},
		{"memory.embedding.model", cfg.Memory.Embedding.Model, "voyage-4"},
		{"web_access.search.provider", cfg.WebAccess.Search.Provider, "exa"},
	} {
		if tt.got != tt.want {
			t.Errorf("%s = %v, want %v", tt.name, tt.got, tt.want)
		}
	}
}

func TestLoadDefaultsToHomeAcorn(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	path := filepath.Join(t.TempDir(), "acorn.yaml")
	if err := os.WriteFile(path, []byte("providers: []\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if want := filepath.Join(home, ".acorn"); cfg.Runtime.StorageDir != want {
		t.Fatalf("storage_dir = %q, want %q", cfg.Runtime.StorageDir, want)
	}
}

// A misspelled field in the agent's sections fails the load with its name
// and line, as one in the kernel's does; the memory budgets that became
// settings are rejected the same way.
func TestLoadReportsAMisspelledFieldWithItsLine(t *testing.T) {
	path := filepath.Join(t.TempDir(), "acorn.yaml")
	body := `runtime:
  storage_dir: state
memory:
  daily_tokens: 100000
  embedding:
    dimension: 1024
providers:
  - name: default
    modle: test
`
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	_, err := Load(path)
	for _, want := range []string{"line 4: field daily_tokens not found", "line 6: field dimension not found", "line 9: field modle not found"} {
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Fatalf("Load = %v, want it to say %q", err, want)
		}
	}
}

// The variables the kernel's and the agent's secret fields name are recorded
// together, so commands the agent runs leave all of them out.
func TestLoadRecordsTheVariablesSecretsReferTo(t *testing.T) {
	path := filepath.Join(t.TempDir(), "acorn.yaml")
	body := `runtime:
  storage_dir: state
providers:
  - name: default
    model: test
    base_url: https://example.invalid/v1
    api_key: ${MODEL_KEY}
    enabled: true
memory:
  embedding:
    api_key: $EMBED_KEY
watch:
  github_token: ${GITHUB_TOKEN}
review:
  api_key: ""
web_access:
  search:
    api_key: ""
`
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("EMBED_KEY", "voyage-from-env")
	cfg, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{"EMBED_KEY", "GITHUB_TOKEN", "MODEL_KEY"}; !slices.Equal(cfg.SecretEnv, want) {
		t.Fatalf("secret env = %v, want %v", cfg.SecretEnv, want)
	}
	if cfg.Memory.Embedding.APIKey != "voyage-from-env" {
		t.Fatalf("embedding key = %q", cfg.Memory.Embedding.APIKey)
	}
}

func TestLoadResolvesTheBackupDirectory(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "acorn.yaml")
	if err := os.WriteFile(path, []byte("runtime:\n  storage_dir: state\nbackup:\n  dir: backups\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if want := filepath.Join(dir, "backups"); cfg.Backup.Dir != want || cfg.Runtime.StorageDir != filepath.Join(dir, "state") {
		t.Fatalf("backup dir = %q, storage dir = %q", cfg.Backup.Dir, cfg.Runtime.StorageDir)
	}
}

func TestLoadNamesTheCommandThatWritesAMissingConfig(t *testing.T) {
	path := filepath.Join(t.TempDir(), "acorn.yaml")
	if _, err := Load(path); err == nil || !strings.Contains(err.Error(), "config file not found at "+path) || !strings.Contains(err.Error(), "run 'acorn init -c "+path+"'") {
		t.Fatalf("Load = %v", err)
	}
}

func TestBackupKeepMustBePositiveWhenBackupsAreOn(t *testing.T) {
	cfg := DefaultConfig()
	cfg.Backup.Keep = 0
	if err := cfg.ValidateBase(); err != nil {
		t.Fatalf("backups off: %v", err)
	}
	cfg.Backup.Dir = "/srv/acorn/backups"
	if err := cfg.ValidateBase(); err == nil || !strings.Contains(err.Error(), "backup.keep") {
		t.Fatalf("backups on with keep 0: %v", err)
	}
}

func TestExecutionNeedsTheEmbeddingKey(t *testing.T) {
	cfg := DefaultConfig()
	cfg.Providers[0].APIKey = "model-test"
	cfg.Memory.Embedding.APIKey = "${VOYAGE_API_KEY}"
	if err := cfg.ValidateExecutionReady(); err == nil || !strings.Contains(err.Error(), "memory.embedding.api_key") {
		t.Fatalf("ValidateExecutionReady = %v", err)
	}
	cfg.Memory.Embedding.APIKey = "voyage-test"
	if err := cfg.ValidateExecutionReady(); err != nil {
		t.Fatal(err)
	}
}
