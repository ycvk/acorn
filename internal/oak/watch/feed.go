package watch

import (
	"context"
	"fmt"
	"strings"

	"github.com/ycvk/acorn/internal/oak/domain"
	"github.com/ycvk/acorn/internal/webaccess"
)

// RSSHubURL is the address of an rsshub:/route target on the RSSHub at
// base; ok is false for any other target.
func RSSHubURL(base, target string) (string, bool) {
	route, ok := strings.CutPrefix(target, "rsshub:")
	if !ok {
		return target, false
	}
	return strings.TrimRight(base, "/") + "/" + strings.TrimLeft(route, "/"), true
}

func (c *Checker) fetchFeed(ctx context.Context, w domain.Watch) (Fetched, error) {
	target, _ := RSSHubURL(c.cfg.RSSHubBaseURL, w.Target)
	got, err := c.cfg.Fetcher.FetchRaw(ctx, target, map[string]string{
		"Accept": "application/rss+xml, application/atom+xml, application/xml;q=0.9, text/xml;q=0.9",
	})
	if err != nil {
		return Fetched{}, err
	}
	feed, err := webaccess.ParseFeed(got.Body)
	if err != nil {
		return Fetched{}, fmt.Errorf("parse feed %s: %w", target, err)
	}
	var items []domain.WatchItem
	for _, it := range feed.Items {
		items = append(items, domain.WatchItem{
			Key:         it.Key,
			Title:       it.Title,
			URL:         it.URL,
			Summary:     truncate(it.Summary, summaryRunes),
			PublishedAt: it.PublishedAt,
		})
	}
	return Fetched{Items: items}, nil
}
