package runtime

import (
	"testing"

	"github.com/ycvk/acorn/internal/core"
)

// An owner message carries the extension's notes on it in their order, then
// the files sent with it.
func TestOwnerMessageNotesComeBeforeItsFiles(t *testing.T) {
	owner := ownerFiles{
		byMessage: map[int64][]core.ThreadFile{5: {{ID: "f1", Name: "a.csv", MIME: "text/csv", Size: 2048}}},
		dir:       "/home/agent/uploads",
		notes:     []map[int64]string{{3: "[from a view]", 5: "[from a view]"}, {5: "[from a story]"}},
	}
	if got, want := owner.note(5), "[from a view]\n[from a story]\n[Files the owner sent with this message]\n- a.csv (text/csv, 2.0 KiB): /home/agent/uploads/f1/a.csv"; got != want {
		t.Fatalf("note = %q\nwant %q", got, want)
	}
	if got := owner.note(3); got != "[from a view]" {
		t.Fatalf("note without files = %q", got)
	}
	if got := owner.note(7); got != "" {
		t.Fatalf("note of a plain message = %q", got)
	}
}
