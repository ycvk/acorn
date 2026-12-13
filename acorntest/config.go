package acorntest

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"
)

// WriteConfig writes a config whose model is the scripted one at modelURL,
// with its storage under a new temporary directory that is also HOME, plus
// extra top-level YAML. It returns the config's path.
func WriteConfig(t testing.TB, modelURL, extra string) string {
	t.Helper()
	dir := t.TempDir()
	t.Setenv("HOME", dir)
	path := filepath.Join(dir, "acorn.yaml")
	body := fmt.Sprintf(`runtime:
  storage_dir: %s
providers:
  - name: primary
    api: chat_completions
    model: fake
    base_url: %s/v1
    api_key: test
    timeout_seconds: 10
    max_output_tokens: 512
    context_window_tokens: 128000
    enabled: true
%s`, filepath.Join(dir, "state"), modelURL, extra)
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatalf("write config: %v", err)
	}
	if err := os.MkdirAll(filepath.Join(dir, "state"), 0o700); err != nil {
		t.Fatalf("create storage dir: %v", err)
	}
	return path
}
