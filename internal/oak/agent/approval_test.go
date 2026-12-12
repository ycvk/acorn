package agent

import (
	"context"
	"strings"
	"testing"

	"github.com/ycvk/acorn/internal/core"
	"github.com/ycvk/acorn/internal/oak/domain"
)

type runWokenFake bool

func (w runWokenFake) RunWoken(context.Context, string) (bool, error) { return bool(w), nil }

type newsLoaderFake struct{}

func (newsLoaderFake) LoadWatch(_ context.Context, id int64) (*domain.Watch, error) {
	return &domain.Watch{ID: id, Name: "中新网要闻", Section: "国际与财经"}, nil
}

func (newsLoaderFake) ListNewsSections(context.Context) ([]domain.NewsSection, error) {
	return []domain.NewsSection{{Name: "国际与财经", Preference: "大国关系"}}, nil
}

// A news source change always waits for the owner; a section change waits
// only in a run Acorn woke itself, and listing never does. A call that waits
// says what it changes.
func TestNewsDecisionsWaitForTheOwner(t *testing.T) {
	ctx := core.WithRunID(context.Background(), "run_news")
	set := `{"action":"set","name":"国际与财经","preference":"1. 大国关系","reason":"两次少报"}`
	for _, tc := range []struct {
		name    string
		woken   bool
		tool    string
		args    string
		reason  string
		summary string
	}{
		{name: "news source", tool: "news_source", args: `{"action":"promote","id":12,"reason":"独家多"}`, reason: ownerDecidesReason, summary: "中新网要闻"},
		{name: "sections in the owner's conversation", tool: "news_sections", args: set},
		{name: "sections in a night reflection", woken: true, tool: "news_sections", args: set, reason: sectionsReason, summary: "国际与财经"},
		{name: "sections listed in a night reflection", woken: true, tool: "news_sections", args: `{"action":"list"}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			reason, summary, err := ownerDecisions(runWokenFake(tc.woken), newsLoaderFake{})[tc.tool](ctx, tc.args)
			if err != nil || reason != tc.reason || !strings.Contains(summary, tc.summary) || (tc.reason == "") != (summary == "") {
				t.Fatalf("decision = %q, %q, %v; want %q with %q", reason, summary, err, tc.reason, tc.summary)
			}
		})
	}
	if _, _, err := ownerDecisions(runWokenFake(true), newsLoaderFake{})["news_sections"](context.Background(), set); err == nil {
		t.Fatal("a section change without a run decided")
	}
}
