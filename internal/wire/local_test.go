package wire

import (
	"os"
	"reflect"
	"strings"
	"testing"

	"github.com/ycvk/acorn/internal/config"
	"github.com/ycvk/acorn/internal/local"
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

// The model's key reaches Acorn through the config; the agent's commands do
// not see it.
func TestCommandsDoNotSeeTheVariablesTheConfigReads(t *testing.T) {
	t.Setenv("ACORN_TEST_MODEL_KEY", "sk-test-secret")
	path := writeTestConfig(t, "http://127.0.0.1:1", "").ConfigPath
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(strings.Replace(string(data), "api_key: test", "api_key: ${ACORN_TEST_MODEL_KEY}", 1)), 0o600); err != nil {
		t.Fatal(err)
	}
	loaded, err := config.Load(path)
	if err != nil {
		t.Fatal(err)
	}
	c, err := NewContainer(t.Context(), loaded, Options{})
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	if loaded.Providers[0].APIKey != "sk-test-secret" {
		t.Fatalf("api key = %q", loaded.Providers[0].APIKey)
	}
	ran, err := c.local.Exec(t.Context(), local.ExecRequest{Command: `printf '%s' "${ACORN_TEST_MODEL_KEY-unset}"`, TimeoutSeconds: 10, MaxOutputBytes: 100})
	if err != nil || ran.Stdout != "unset" {
		t.Fatalf("exec = %+v, %v", ran, err)
	}
}
