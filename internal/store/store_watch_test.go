package store

import (
	"context"
	"errors"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/ycvk/acorn/internal/oak/domain"
)

var watchTestNow = time.Date(2026, 10, 3, 1, 0, 0, 0, time.UTC)

func addTestWatch(t *testing.T, s *Store, name string, status domain.WatchStatus, next time.Time) domain.Watch {
	t.Helper()
	w, err := s.AddWatch(context.Background(), domain.Watch{
		Name: name, Kind: domain.WatchRSS, Target: "https://example.com/feed", Mode: domain.WatchModeDigest,
		Interval: time.Hour, Status: status, SessionID: "thread_1", NextCheckAt: next, CreatedAt: watchTestNow,
	})
	if err != nil {
		t.Fatalf("add watch: %v", err)
	}
	return w
}

func TestWatchLifecycle(t *testing.T) {
	s := openTestStore(t)
	ctx := context.Background()
	if _, err := s.AddWatch(ctx, domain.Watch{Name: "x"}); err == nil {
		t.Fatal("an incomplete watch must be rejected")
	}
	w := addTestWatch(t, s, "feed", domain.WatchActive, watchTestNow)
	loaded, err := s.LoadWatch(ctx, w.ID)
	if err != nil || loaded.Interval != time.Hour || loaded.Mode != domain.WatchModeDigest || !loaded.LastCheckedAt.IsZero() {
		t.Fatalf("loaded = %+v, %v", loaded, err)
	}
	loaded.Status, loaded.Failures, loaded.LastError, loaded.Snapshot = domain.WatchFailing, 2, "boom", "¥2999"
	loaded.LastCheckedAt, loaded.UpdatedAt = watchTestNow, watchTestNow
	if err := s.UpdateWatch(ctx, *loaded); err != nil {
		t.Fatalf("update: %v", err)
	}
	all, err := s.ListWatches(ctx)
	if err != nil || len(all) != 1 || all[0].Status != domain.WatchFailing || all[0].Snapshot != "¥2999" || !all[0].LastCheckedAt.Equal(watchTestNow) {
		t.Fatalf("list = %+v, %v", all, err)
	}
	if _, err := s.LoadWatch(ctx, 99); !errors.Is(err, domain.ErrWatchNotFound) {
		t.Fatalf("load missing err = %v", err)
	}
}

func TestDueWatchesAndClaim(t *testing.T) {
	s := openTestStore(t)
	ctx := context.Background()
	due := addTestWatch(t, s, "due", domain.WatchActive, watchTestNow.Add(-time.Minute))
	addTestWatch(t, s, "later", domain.WatchActive, watchTestNow.Add(time.Hour))
	addTestWatch(t, s, "paused", domain.WatchPaused, watchTestNow.Add(-time.Hour))
	failing := addTestWatch(t, s, "failing", domain.WatchFailing, watchTestNow.Add(-2*time.Minute))
	list, err := s.ListDueWatches(ctx, watchTestNow, 10)
	if err != nil || len(list) != 2 || list[0].ID != failing.ID || list[1].ID != due.ID {
		t.Fatalf("due = %+v, %v", list, err)
	}

	var wg sync.WaitGroup
	results := make(chan error, 2)
	for range 2 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			results <- s.ClaimDueWatch(ctx, due.ID, watchTestNow, 10*time.Minute)
		}()
	}
	wg.Wait()
	close(results)
	won := 0
	for err := range results {
		switch {
		case err == nil:
			won++
		case !errors.Is(err, domain.ErrWatchNotDue):
			t.Fatalf("claim err = %v", err)
		}
	}
	if won != 1 {
		t.Fatalf("claims won = %d, want 1", won)
	}
	if list, _ := s.ListDueWatches(ctx, watchTestNow, 10); len(list) != 1 {
		t.Fatalf("claimed watch still due: %+v", list)
	}
}

func TestWatchCheckKeepsEditsMadeDuringIt(t *testing.T) {
	s := openTestStore(t)
	ctx := context.Background()
	w := addTestWatch(t, s, "feed", domain.WatchActive, watchTestNow)
	if err := s.ClaimDueWatch(ctx, w.ID, watchTestNow, 10*time.Minute); err != nil {
		t.Fatal(err)
	}
	edited := w
	edited.Name, edited.UpdatedAt = "renamed", watchTestNow
	if err := s.UpdateWatch(ctx, edited); err != nil {
		t.Fatal(err)
	}
	item := domain.WatchItem{WatchID: w.ID, Key: "a", Title: "a", Status: domain.WatchItemBaseline, SeenAt: watchTestNow}
	checked := domain.WatchCheck{At: watchTestNow, NextCheckAt: watchTestNow.Add(time.Hour), Status: domain.WatchActive, Snapshot: "¥1", Items: []domain.WatchItem{item}}
	if _, err := s.RecordWatchCheck(ctx, w, checked); err != nil {
		t.Fatalf("a rename does not touch the check: %v", err)
	}
	loaded, err := s.LoadWatch(ctx, w.ID)
	if err != nil || loaded.Name != "renamed" || loaded.Snapshot != "¥1" || !loaded.LastCheckedAt.Equal(watchTestNow) {
		t.Fatalf("after check = %+v, %v", loaded, err)
	}

	if err := s.ClaimDueWatch(ctx, w.ID, watchTestNow.Add(time.Hour), 10*time.Minute); err != nil {
		t.Fatal(err)
	}
	paused := *loaded
	paused.Status, paused.UpdatedAt = domain.WatchPaused, watchTestNow.Add(time.Hour)
	if err := s.UpdateWatch(ctx, paused); err != nil {
		t.Fatal(err)
	}
	item.Key, item.Status = "b", domain.WatchItemPending
	failed := domain.WatchCheck{At: watchTestNow.Add(time.Hour), NextCheckAt: watchTestNow.Add(3 * time.Hour), Status: domain.WatchActive, Failures: 1, LastError: "HTTP 500", Items: []domain.WatchItem{item}}
	if _, err := s.RecordWatchCheck(ctx, *loaded, failed); !errors.Is(err, domain.ErrWatchChanged) {
		t.Fatalf("check after a pause err = %v", err)
	}
	after, err := s.LoadWatch(ctx, w.ID)
	if err != nil || after.Status != domain.WatchPaused || after.Failures != 0 || after.LastError != "" || !after.LastCheckedAt.Equal(watchTestNow) {
		t.Fatalf("paused during the check = %+v, %v", after, err)
	}
	if due, err := s.ListDueWatches(ctx, watchTestNow.Add(48*time.Hour), 10); err != nil || len(due) != 0 {
		t.Fatalf("due = %+v, %v", due, err)
	}
	if pending, err := s.ListWatchItems(ctx, domain.WatchItemPending, 10); err != nil || len(pending) != 0 {
		t.Fatalf("pending = %+v, %v", pending, err)
	}
	missing := w
	missing.ID = 99
	if _, err := s.RecordWatchCheck(ctx, missing, checked); !errors.Is(err, domain.ErrWatchNotFound) {
		t.Fatalf("missing watch err = %v", err)
	}
}

func TestWatchItemsDedupeAndBriefings(t *testing.T) {
	s := openTestStore(t)
	ctx := context.Background()
	w := addTestWatch(t, s, "feed", domain.WatchActive, watchTestNow)
	item := func(key string) domain.WatchItem {
		return domain.WatchItem{WatchID: w.ID, Key: key, Title: "t " + key, Status: domain.WatchItemPending, SeenAt: watchTestNow}
	}
	added, err := s.RecordWatchCheck(ctx, w, domain.WatchCheck{At: watchTestNow, NextCheckAt: watchTestNow.Add(time.Hour), Status: domain.WatchActive, Items: []domain.WatchItem{item("a"), item("b")}})
	if err != nil || len(added) != 2 || added[0].ID == 0 {
		t.Fatalf("added = %+v, %v", added, err)
	}
	w.LastCheckedAt = watchTestNow
	added, err = s.RecordWatchCheck(ctx, w, domain.WatchCheck{At: watchTestNow, NextCheckAt: watchTestNow.Add(time.Hour), Status: domain.WatchActive, Items: []domain.WatchItem{item("b"), item("c")}})
	if err != nil || len(added) != 1 || added[0].Key != "c" {
		t.Fatalf("second add = %+v, %v", added, err)
	}
	if err := s.MarkWatchItems(ctx, []int64{added[0].ID}, domain.WatchItemBriefed, "run_9"); err != nil {
		t.Fatal(err)
	}
	pending, err := s.ListWatchItems(ctx, domain.WatchItemPending, 10)
	if err != nil || len(pending) != 2 || pending[0].Key != "a" {
		t.Fatalf("pending = %+v, %v", pending, err)
	}

	if thread, err := s.LatestRoutineThread(ctx, "briefing"); err != nil || thread != "" {
		t.Fatalf("no briefing yet: %q, %v", thread, err)
	}
	if err := s.ClaimRoutine(ctx, "briefing", "2026-10-03", watchTestNow); err != nil {
		t.Fatal(err)
	}
	if err := s.ClaimRoutine(ctx, "briefing", "2026-10-03", watchTestNow); !errors.Is(err, domain.ErrRoutineTaken) {
		t.Fatalf("second claim err = %v", err)
	}
	if err := s.ReleaseRoutine(ctx, "briefing", "2026-10-03"); err != nil {
		t.Fatal(err)
	}
	if err := s.ClaimRoutine(ctx, "briefing", "2026-10-03", watchTestNow); err != nil {
		t.Fatalf("claim after release: %v", err)
	}
	if thread, err := s.LatestRoutineThread(ctx, "briefing"); err != nil || thread != "" {
		t.Fatalf("a briefing without a run has no thread yet: %q, %v", thread, err)
	}
	if err := s.SetRoutineRun(ctx, "briefing", "2026-10-03", "thread_b", "run_b"); err != nil {
		t.Fatal(err)
	}
	if err := s.ReleaseRoutine(ctx, "briefing", "2026-10-03"); err != nil {
		t.Fatal(err)
	}
	if thread, err := s.LatestRoutineThread(ctx, "briefing"); err != nil || thread != "thread_b" {
		t.Fatalf("latest thread = %q, %v", thread, err)
	}
}

// A v26 database keyed each BBC revision of an article apart (…/trad#0,
// …/trad#1). The upgrade gives the newest revision the key the feed now
// gets and leaves issue entries, anchors and other kinds alone.
func TestSchemaTwentySevenKeysFeedEntriesAcrossRevisions(t *testing.T) {
	dir := t.TempDir()
	raw := openRaw(t, dir)
	at := "2026-10-23T00:00:00.000000000Z"
	if _, err := raw.Exec(readLayout(t, 26)+`PRAGMA user_version = 26;
INSERT INTO watches (id, name, kind, target, mode, issue, interval_seconds, status, next_check_at, created_at, updated_at) VALUES
 (1, 'bbc', 'rss', 'https://feeds.bbc.test/rss.xml', 'digest', 0, 3600, 'active', ?1, ?1, ?1),
 (2, 'daily', 'rss', 'https://daily.test/feed', 'digest', 1, 3600, 'active', ?1, ?1, ?1),
 (3, 'trending', 'trigger', 'pkg/check', 'digest', 0, 3600, 'active', ?1, ?1, ?1);
INSERT INTO watch_items (id, watch_id, item_key, title, status, seen_at) VALUES
 (1, 1, 'https://bbc.test/articles/a/trad#0', 'a', 'briefed', ?1),
 (2, 1, 'https://bbc.test/articles/a/trad#1', 'a', 'briefed', ?1),
 (3, 1, 'https://bbc.test/articles/b/trad#0', 'b', 'pending', ?1),
 (4, 1, 'https://bbc.test/notes#top', 'anchor', 'briefed', ?1),
 (5, 2, 'https://daily.test/2026-10-23', 'issue', 'briefed', ?1),
 (6, 2, 'https://daily.test/2026-10-23#1', 'entry 1', 'briefed', ?1),
 (7, 2, 'https://daily.test/2026-10-23#2', 'entry 2', 'briefed', ?1),
 (8, 3, 'https://repo.test/x#1', 'trigger item', 'briefed', ?1);`, at); err != nil {
		t.Fatal(err)
	}
	if err := raw.Close(); err != nil {
		t.Fatal(err)
	}
	s, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	rows, err := s.db.Query(`SELECT item_key FROM watch_items ORDER BY id`)
	if err != nil {
		t.Fatal(err)
	}
	var keys []string
	if err := scanRows(rows, func(scan func(...any) error) error {
		var key string
		if err := scan(&key); err != nil {
			return err
		}
		keys = append(keys, key)
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	want := []string{
		"https://bbc.test/articles/a/trad#0", "https://bbc.test/articles/a/trad", "https://bbc.test/articles/b/trad", "https://bbc.test/notes#top",
		"https://daily.test/2026-10-23", "https://daily.test/2026-10-23#1", "https://daily.test/2026-10-23#2", "https://repo.test/x#1",
	}
	if !slices.Equal(keys, want) {
		t.Fatalf("keys = %q, want %q", keys, want)
	}
}
