package codex

import (
	"os"
	"testing"

	"github.com/ycvk/acorn/acorntest"
)

func TestMain(m *testing.M) {
	acorntest.ServeAgentIfAsked()
	os.Exit(m.Run())
}
