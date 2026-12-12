package api

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/ycvk/acorn/internal/core"
	"github.com/ycvk/acorn/internal/presence"
	"github.com/ycvk/acorn/internal/store"
)

func TestPersonaEditsAreRevisionsFromTheOwner(t *testing.T) {
	db, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := db.Close(); err != nil {
			t.Error(err)
		}
	})
	ctx := t.Context()
	now := time.Date(2026, 10, 15, 9, 0, 0, 0, time.UTC)
	if err := presence.SeedPersona(ctx, db, now); err != nil {
		t.Fatal(err)
	}
	personas, err := NewPersonaService(db, func() time.Time { return now })
	if err != nil {
		t.Fatal(err)
	}

	current, err := personas.Current(ctx)
	if err != nil || current.Revision != 1 || current.Author != "release" || !strings.HasPrefix(current.Content, "You are Acorn") {
		t.Fatalf("current = %+v, %v", current, err)
	}

	saved, err := personas.Save(ctx, "device_test", "  你是 Acorn，说话随意点。\n", 1)
	if err != nil || saved.Revision != 2 || saved.Content != "你是 Acorn，说话随意点。" || saved.Author != "owner" || saved.DeviceID != "device_test" || !saved.SavedAt.Equal(now) {
		t.Fatalf("saved = %+v, %v", saved, err)
	}
	if _, err := personas.Save(ctx, "", "stale", 1); !errors.Is(err, core.ErrPersonaConflict) {
		t.Fatalf("stale save err = %v", err)
	}
	for _, invalid := range []struct {
		content string
		base    int64
	}{{"  ", 2}, {strings.Repeat("x", presence.MaxPersonaBytes+1), 2}, {"x", 0}} {
		if _, err := personas.Save(ctx, "", invalid.content, invalid.base); !errors.Is(err, core.ErrPersonaInvalid) {
			t.Fatalf("invalid save of %d bytes on %d err = %v", len(invalid.content), invalid.base, err)
		}
	}

	list, err := personas.Revisions(ctx)
	if err != nil || len(list.Revisions) != 2 || list.Revisions[0].Revision != 2 || list.Revisions[1].Author != "release" {
		t.Fatalf("revisions = %+v, %v", list, err)
	}
	first, err := personas.Revision(ctx, 1)
	if err != nil || first.Content != current.Content {
		t.Fatalf("revision 1 = %+v, %v", first, err)
	}
	if _, err := personas.Revision(ctx, 9); !errors.Is(err, core.ErrPersonaNotFound) {
		t.Fatalf("missing revision err = %v", err)
	}
}
