package agent

import (
	"context"
	"testing"

	"github.com/ycvk/acorn/internal/core"
)

type runWokenFake bool

func (w runWokenFake) RunWoken(context.Context, string) (bool, error) { return bool(w), nil }

// A news source change always waits for the owner; a section change waits
// only in a run Acorn woke itself, and listing never does.
func TestNewsDecisionsWaitForTheOwner(t *testing.T) {
	ctx := core.WithRunID(context.Background(), "run_news")
	set := `{"action":"set","name":"国际与财经","preference":"1. 大国关系","reason":"两次少报"}`
	for _, tc := range []struct {
		name  string
		woken bool
		tool  string
		args  string
		want  string
	}{
		{name: "news source", tool: "news_source", args: `{"action":"promote","id":12}`, want: ownerDecidesReason},
		{name: "sections in the owner's conversation", tool: "news_sections", args: set},
		{name: "sections in a night reflection", woken: true, tool: "news_sections", args: set, want: sectionsReason},
		{name: "sections listed in a night reflection", woken: true, tool: "news_sections", args: `{"action":"list"}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := ownerDecisions(runWokenFake(tc.woken))[tc.tool](ctx, tc.args)
			if err != nil || got != tc.want {
				t.Fatalf("reason = %q, %v; want %q", got, err, tc.want)
			}
		})
	}
	if _, err := ownerDecisions(runWokenFake(true))["news_sections"](context.Background(), set); err == nil {
		t.Fatal("a section change without a run decided")
	}
}
