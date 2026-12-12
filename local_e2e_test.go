package acorn

import (
	"os"
	"strings"
	"testing"

	"github.com/ycvk/acorn/acorntest"
	"github.com/ycvk/acorn/core"
	"github.com/ycvk/acorn/local"
)

// The model's key reaches the kernel through the config; the agent's
// commands do not see it, nor the variables an MCP provider's environment
// names.
func TestCommandsDoNotSeeTheVariablesTheConfigReads(t *testing.T) {
	t.Setenv("ACORN_TEST_MODEL_KEY", "sk-test-secret")
	t.Setenv("ACORN_TEST_MCP_TOKEN", "mcp-test-secret")
	path := acorntest.WriteConfig(t, "http://127.0.0.1:1", `mcp:
  providers:
    - name: files
      enabled: false
      transport: stdio
      command: files-mcp
      startup_timeout_seconds: 10
      env:
        TOKEN: ${ACORN_TEST_MCP_TOKEN}
`)
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(strings.Replace(string(data), "api_key: test", "api_key: ${ACORN_TEST_MODEL_KEY}", 1)), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg := loadConfig(t, path)
	if cfg.Providers[0].APIKey != "sk-test-secret" {
		t.Fatalf("api key = %q", cfg.Providers[0].APIKey)
	}
	k := openKernel(t, cfg, core.ApprovalRules{})
	defer closeKernel(t, k)
	ran, err := k.Local().Exec(t.Context(), local.ExecRequest{Command: `printf '%s %s' "${ACORN_TEST_MODEL_KEY-unset}" "${ACORN_TEST_MCP_TOKEN-unset}"`, TimeoutSeconds: 10, MaxOutputBytes: 100})
	if err != nil || ran.Stdout != "unset unset" {
		t.Fatalf("exec = %+v, %v", ran, err)
	}
}
