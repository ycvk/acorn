package wire

import (
	"os"
	"strings"
	"testing"

	oakconfig "github.com/ycvk/acorn/internal/oak/config"
	"github.com/ycvk/acorn/local"
)

// The personal agent's keys reach Acorn through the config's memory and
// watch sections; the agent's commands do not see them, as they do not see
// the kernel's.
func TestCommandsDoNotSeeTheAgentsKeys(t *testing.T) {
	t.Setenv("ACORN_TEST_EMBED_KEY", "voyage-test-secret")
	t.Setenv("ACORN_TEST_GITHUB_TOKEN", "ghp-test-secret")
	path := writeTestConfig(t, "http://127.0.0.1:1", "watch:\n  github_token: ${ACORN_TEST_GITHUB_TOKEN}\n").ConfigPath
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	body := strings.Replace(string(data), "api_key: fixture", "api_key: ${ACORN_TEST_EMBED_KEY}", 1)
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	loaded, err := oakconfig.Load(path)
	if err != nil {
		t.Fatal(err)
	}
	c, err := NewContainer(t.Context(), loaded, Options{})
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	if loaded.Memory.Embedding.APIKey != "voyage-test-secret" || loaded.Watch.GitHubToken != "ghp-test-secret" {
		t.Fatalf("keys = %q, %q", loaded.Memory.Embedding.APIKey, loaded.Watch.GitHubToken)
	}
	ran, err := c.kernel.Local().Exec(t.Context(), local.ExecRequest{Command: `printf '%s %s' "${ACORN_TEST_EMBED_KEY-unset}" "${ACORN_TEST_GITHUB_TOKEN-unset}"`, TimeoutSeconds: 10, MaxOutputBytes: 100})
	if err != nil || ran.Stdout != "unset unset" {
		t.Fatalf("exec = %+v, %v", ran, err)
	}
}
