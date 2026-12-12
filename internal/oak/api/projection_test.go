package api

import (
	"errors"
	"testing"

	kernel "github.com/ycvk/acorn/internal/api"
	"github.com/ycvk/acorn/internal/core"
	"github.com/ycvk/acorn/internal/oak/domain"
)

func TestProjectViewShownEvent(t *testing.T) {
	shown, err := kernel.ProjectRunEvent(core.EventRecord{RunID: "run_1", Sequence: 5, Kind: "view.shown", Payload: map[string]any{
		"view": map[string]any{
			"id": "view_1", "title": "eino", "catalog": "acorn.views.v1", "created_at": "2026-10-21T06:00:00Z",
			"components": []any{map[string]any{"id": "root", "component": "Text", "text": "五个版本"}},
			"data":       map[string]any{},
		},
	}}, Events{})
	if err != nil {
		t.Fatalf("project view.shown: %v", err)
	}
	got := shown.Data.(domain.ViewShownData).View
	if got.ID != "view_1" || got.Catalog != "acorn.views.v1" || string(got.Components) != `[{"component":"Text","id":"root","text":"五个版本"}]` || string(got.Data) != `{}` || got.CreatedAt.IsZero() {
		t.Fatalf("view = %+v (components %s)", got, got.Components)
	}
	if _, err := kernel.ProjectRunEvent(core.EventRecord{RunID: "run_1", Sequence: 6, Kind: "view.shown", Payload: map[string]any{}}, Events{}); !errors.Is(err, kernel.ErrClientProjectionFailed) {
		t.Fatalf("view.shown without a view err = %v", err)
	}
}

// Clients are shown the views beside the runtime's events, and nothing the
// runtime keeps for itself.
func TestEventsShowViewsBesideTheRuntimes(t *testing.T) {
	for kind, want := range map[string]bool{"view.shown": true, "view.updated": true, "run.started": true, core.EventPlanUpdated: true, "model.usage": false, "presence.snapshot": false} {
		if got := (Events{}).Live(kind); got != want {
			t.Errorf("Live(%s) = %v, want %v", kind, got, want)
		}
	}
}
