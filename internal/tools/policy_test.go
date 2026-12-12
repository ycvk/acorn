package tools_test

import (
	"testing"

	"github.com/ycvk/acorn/internal/tools"
)

// The tools that run on this computer and the web tools are local tools, and
// no local tool drives a browser.
func TestLocalToolsIncludeTheHostTools(t *testing.T) {
	for _, name := range []string{"shell", "job", "files", "send_file", "web_fetch", "web_search", "plan"} {
		if _, ok := tools.ConfiguredLocalSpec(name); !ok {
			t.Fatalf("%s spec missing", name)
		}
	}
	if _, ok := tools.ConfiguredLocalSpec("browser"); ok {
		t.Fatal("browser is not a local tool; the agent drives browsers through shell")
	}
}
