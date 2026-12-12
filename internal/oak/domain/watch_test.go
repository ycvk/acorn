package domain

import (
	"testing"
	"time"
)

func TestWatchItemWhenFallsBackToSeen(t *testing.T) {
	seen := time.Date(2026, 10, 31, 8, 0, 0, 0, time.UTC)
	published := seen.Add(-time.Hour)
	if got := (WatchItem{PublishedAt: published, SeenAt: seen}).When(); !got.Equal(published) {
		t.Fatalf("When() = %v, want the published time %v", got, published)
	}
	if got := (WatchItem{SeenAt: seen}).When(); !got.Equal(seen) {
		t.Fatalf("When() without a published time = %v, want the seen time %v", got, seen)
	}
}
