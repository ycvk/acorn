package wire

import (
	"os"
	"reflect"
	"strings"
	"testing"

	"github.com/ycvk/acorn/internal/local"
	oakconfig "github.com/ycvk/acorn/internal/oak/config"
)

func TestParseBrowserStatus(t *testing.T) {
	got := parseBrowserStatus(`{"browsers":[{"instance_id":"afc17aef","label":""}]}`)
	if want := (BrowserStatus{State: "connected", Connected: []string{"afc17aef"}}); !reflect.DeepEqual(got, want) {
		t.Fatalf("got %+v", got)
	}
	if got := parseBrowserStatus(`{"browsers":[]}`); got.State != "waiting" {
		t.Fatalf("got %+v", got)
	}
	if got := parseBrowserStatus("error: daemon not running\n"); got.State != "error" || got.Error != "bsk status: error: daemon not running" {
		t.Fatalf("got %+v", got)
	}
}

// The keys reach Acorn through the config, the kernel's sections and the
// agent's alike; the agent's commands see none of them.
func TestCommandsDoNotSeeTheVariablesTheConfigReads(t *testing.T) {
	t.Setenv("ACORN_TEST_MODEL_KEY", "sk-test-secret")
	t.Setenv("ACORN_TEST_EMBED_KEY", "voyage-test-secret")
	t.Setenv("ACORN_TEST_GITHUB_TOKEN", "ghp-test-secret")
	path := writeTestConfig(t, "http://127.0.0.1:1", "watch:\n  github_token: ${ACORN_TEST_GITHUB_TOKEN}\n").ConfigPath
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	body := strings.Replace(string(data), "api_key: test", "api_key: ${ACORN_TEST_MODEL_KEY}", 1)
	body = strings.Replace(body, "api_key: fixture", "api_key: ${ACORN_TEST_EMBED_KEY}", 1)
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
	if loaded.Providers[0].APIKey != "sk-test-secret" || loaded.Memory.Embedding.APIKey != "voyage-test-secret" || loaded.Watch.GitHubToken != "ghp-test-secret" {
		t.Fatalf("keys = %q, %q, %q", loaded.Providers[0].APIKey, loaded.Memory.Embedding.APIKey, loaded.Watch.GitHubToken)
	}
	ran, err := c.local.Exec(t.Context(), local.ExecRequest{Command: `printf '%s %s %s' "${ACORN_TEST_MODEL_KEY-unset}" "${ACORN_TEST_EMBED_KEY-unset}" "${ACORN_TEST_GITHUB_TOKEN-unset}"`, TimeoutSeconds: 10, MaxOutputBytes: 100})
	if err != nil || ran.Stdout != "unset unset unset" {
		t.Fatalf("exec = %+v, %v", ran, err)
	}
}
