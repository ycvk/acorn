package api

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/ycvk/acorn/internal/oak/domain"
	"github.com/ycvk/acorn/internal/oak/store"
)

func TestTheOwnerSetsWhatAcornCallsThem(t *testing.T) {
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
	now := time.Date(2026, 10, 18, 9, 0, 0, 0, time.UTC)
	owners, err := NewOwnerService(db, func() time.Time { return now })
	if err != nil {
		t.Fatal(err)
	}

	if unnamed, err := owners.Current(ctx); err != nil || unnamed.Name != "" || unnamed.UpdatedAt != nil {
		t.Fatalf("unnamed owner = %+v, %v", unnamed, err)
	}
	saved, err := owners.SetName(ctx, "  温遥 ")
	if err != nil || saved.Name != "温遥" || saved.UpdatedAt == nil || !saved.UpdatedAt.Equal(now) {
		t.Fatalf("saved = %+v, %v", saved, err)
	}
	if current, err := owners.Current(ctx); err != nil || current.Name != "温遥" {
		t.Fatalf("current = %+v, %v", current, err)
	}
	for _, name := range []string{"温\n遥", strings.Repeat("遥", 41)} {
		if _, err := owners.SetName(ctx, name); !errors.Is(err, domain.ErrOwnerNameInvalid) {
			t.Fatalf("invalid name %q err = %v", name, err)
		}
	}
	if cleared, err := owners.SetName(ctx, ""); err != nil || cleared.Name != "" {
		t.Fatalf("cleared = %+v, %v", cleared, err)
	}
}
