package claudecode

import (
	"os"
	"testing"

	"github.com/ycvk/acorn/acorntest"
)

// TestMain lets the test binary play the scripted Claude Code the tests
// start.
func TestMain(m *testing.M) {
	acorntest.ServeAgentIfAsked()
	os.Exit(m.Run())
}
