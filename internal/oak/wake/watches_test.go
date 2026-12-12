package wake

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/ycvk/acorn/internal/core"
	"github.com/ycvk/acorn/internal/oak/domain"
	"github.com/ycvk/acorn/internal/oak/watch"
)

// memWatches is an in-memory domain.WatchStore.
type memWatches struct {
	mu       sync.Mutex
	watches  []domain.Watch
	items    []domain.WatchItem
	sections []domain.NewsSection
}

func (m *memWatches) PendingBriefingItems(_ context.Context, limit int) (domain.PendingBriefing, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	queues := map[int64][]domain.WatchItem{}
	out := domain.PendingBriefing{Counts: map[int64]int{}}
	for _, item := range m.items {
		w := m.watches[item.WatchID-1]
		if item.Status != domain.WatchItemPending || w.Mode == domain.WatchModeNews {
			continue
		}
		if w.Status == domain.WatchPaused {
			out.Paused = append(out.Paused, item.ID)
			continue
		}
		queues[item.WatchID] = append(queues[item.WatchID], item)
		out.Counts[item.WatchID]++
	}
	for turn := 0; len(out.Items) < limit; turn++ {
		took := false
		for _, w := range m.watches {
			if turn < len(queues[w.ID]) && len(out.Items) < limit {
				out.Items, took = append(out.Items, queues[w.ID][turn]), true
			}
		}
		if !took {
			break
		}
	}
	return out, nil
}

func (m *memWatches) ListNewsSections(context.Context) ([]domain.NewsSection, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	sections := slices.Clone(m.sections)
	slices.SortFunc(sections, func(a, b domain.NewsSection) int { return a.Position - b.Position })
	return sections, nil
}

func (m *memWatches) SaveNewsSection(_ context.Context, section domain.NewsSection) (domain.NewsSection, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.sections = append(m.sections, section)
	return section, nil
}

func (m *memWatches) RenameNewsSection(context.Context, string, string, time.Time) error {
	return errors.New("not used by the scheduler")
}

func (m *memWatches) DeleteNewsSection(context.Context, string) error {
	return errors.New("not used by the scheduler")
}

func newMemWatches() *memWatches { return &memWatches{} }

func (m *memWatches) AddWatch(_ context.Context, w domain.Watch) (domain.Watch, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	w.ID = int64(len(m.watches) + 1)
	m.watches = append(m.watches, w)
	return w, nil
}

func (m *memWatches) LoadWatch(_ context.Context, id int64) (*domain.Watch, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	w := m.watches[id-1]
	return &w, nil
}

func (m *memWatches) ListWatches(context.Context) ([]domain.Watch, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return append([]domain.Watch(nil), m.watches...), nil
}

func (m *memWatches) UpdateWatch(_ context.Context, w domain.Watch) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.watches[w.ID-1] = w
	return nil
}

func (m *memWatches) ListDueWatches(_ context.Context, now time.Time, limit int) ([]domain.Watch, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	var out []domain.Watch
	for _, w := range m.watches {
		if w.Status != domain.WatchPaused && w.Kind != domain.WatchTrigger && !w.NextCheckAt.After(now) && len(out) < limit {
			out = append(out, w)
		}
	}
	return out, nil
}

func (m *memWatches) ClaimDueWatch(_ context.Context, id int64, now time.Time, lease time.Duration) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	w := &m.watches[id-1]
	if w.Status == domain.WatchPaused || w.NextCheckAt.After(now) {
		return fmt.Errorf("%w: %d", domain.ErrWatchNotDue, id)
	}
	w.NextCheckAt = now.Add(lease)
	return nil
}

func (m *memWatches) RecordWatchCheck(_ context.Context, from domain.Watch, check domain.WatchCheck) ([]domain.WatchItem, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	w := &m.watches[from.ID-1]
	if w.Status != from.Status || w.Failures != from.Failures || !w.LastCheckedAt.Equal(from.LastCheckedAt) {
		return nil, fmt.Errorf("%w: %d", domain.ErrWatchChanged, from.ID)
	}
	w.Status, w.NextCheckAt, w.LastCheckedAt, w.UpdatedAt = check.Status, check.NextCheckAt, check.At, check.At
	w.Failures, w.LastError, w.Snapshot = check.Failures, check.LastError, check.Snapshot
	var added []domain.WatchItem
	for _, item := range check.Items {
		item.ID = int64(len(m.items) + 1)
		m.items = append(m.items, item)
		added = append(added, item)
	}
	return added, nil
}

func (m *memWatches) ListWatchItems(_ context.Context, status domain.WatchItemStatus, limit int) ([]domain.WatchItem, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	var out []domain.WatchItem
	for _, item := range m.items {
		if item.Status == status && len(out) < limit {
			out = append(out, item)
		}
	}
	return out, nil
}

func (m *memWatches) MarkWatchItems(_ context.Context, ids []int64, status domain.WatchItemStatus, runID string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, id := range ids {
		m.items[id-1].Status, m.items[id-1].RunID = status, runID
	}
	return nil
}

// fakeChecker returns the items queued for a watch as new, stored pending.
// News watches are checked concurrently before a briefing.
type fakeChecker struct {
	mu      sync.Mutex
	watches *memWatches
	found   map[int64][]domain.WatchItem
	failing map[int64]error
	checked []int64
	applied []int64
	clock   func() time.Time
}

// Apply records fetched as a check of w, baseline when w was never checked.
func (c *fakeChecker) Apply(ctx context.Context, w domain.Watch, fetched watch.Fetched) (watch.Result, error) {
	c.mu.Lock()
	c.applied = append(c.applied, w.ID)
	c.mu.Unlock()
	status := domain.WatchItemPending
	if w.LastCheckedAt.IsZero() {
		status = domain.WatchItemBaseline
	}
	items := fetched.Items
	for i := range items {
		items[i].WatchID, items[i].Status, items[i].SeenAt = w.ID, status, c.clock()
	}
	check := domain.WatchCheck{At: c.clock(), NextCheckAt: c.clock().Add(w.Interval), Status: w.Status, Items: items}
	added, err := c.watches.RecordWatchCheck(ctx, w, check)
	if err != nil {
		return watch.Result{Watch: w}, err
	}
	return watch.Result{Watch: w, New: added}, nil
}

func (c *fakeChecker) Check(ctx context.Context, w domain.Watch) (watch.Result, error) {
	c.mu.Lock()
	c.checked = append(c.checked, w.ID)
	failure := c.failing[w.ID]
	items := c.found[w.ID]
	delete(c.found, w.ID)
	c.mu.Unlock()
	if failure != nil {
		return watch.Result{Watch: w}, failure
	}
	for i := range items {
		items[i].WatchID, items[i].Status, items[i].SeenAt = w.ID, domain.WatchItemPending, c.clock()
	}
	check := domain.WatchCheck{
		At: c.clock(), NextCheckAt: c.clock().Add(w.Interval), Status: w.Status,
		Failures: w.Failures, LastError: w.LastError, Snapshot: w.Snapshot, Items: items,
	}
	added, err := c.watches.RecordWatchCheck(ctx, w, check)
	if err != nil {
		return watch.Result{Watch: w}, err
	}
	w.LastCheckedAt, w.NextCheckAt = check.At, check.NextCheckAt
	return watch.Result{Watch: w, New: added}, nil
}

func (h *harness) watch(t *testing.T, name string, mode domain.WatchMode) domain.Watch {
	t.Helper()
	w, err := h.watches.AddWatch(context.Background(), domain.Watch{
		Name: name, Kind: domain.WatchRSS, Target: "https://x.test/feed", Mode: mode, Interval: time.Hour,
		Status: domain.WatchActive, SessionID: "thread_w", NextCheckAt: h.now.Add(-time.Minute),
	})
	if err != nil {
		t.Fatal(err)
	}
	return w
}

func (h *harness) find(w domain.Watch, titles ...string) {
	for _, title := range titles {
		h.checker.found[w.ID] = append(h.checker.found[w.ID], domain.WatchItem{Key: title, Title: title, URL: "https://x.test/" + title, Summary: "about " + title})
	}
}

func TestDigestWatchItemsWaitForTheBriefing(t *testing.T) {
	h := newHarness(t, 20)
	w := h.watch(t, "blog", domain.WatchModeDigest)
	h.find(w, "post-1")
	if err := h.sched.Tick(context.Background()); err != nil {
		t.Fatalf("tick: %v", err)
	}
	if len(h.runs.starts) != 0 {
		t.Fatalf("a digest watch started runs: %v", h.runs.starts)
	}
	pending, _ := h.watches.ListWatchItems(context.Background(), domain.WatchItemPending, 10)
	if len(pending) != 1 || pending[0].Title != "post-1" {
		t.Fatalf("pending = %+v", pending)
	}
	if err := h.sched.Tick(context.Background()); err != nil || len(h.checker.checked) != 1 {
		t.Fatalf("a checked watch is not due again within its interval: %v, %v", h.checker.checked, err)
	}
}

func TestImmediateWatchWakesInItsThreadWithinTheLimit(t *testing.T) {
	h := newHarness(t, 1)
	w := h.watch(t, "phone price", domain.WatchModeImmediate)
	h.find(w, "changed")
	if err := h.sched.Tick(context.Background()); err != nil {
		t.Fatalf("tick: %v", err)
	}
	if len(h.runs.starts) != 1 {
		t.Fatalf("starts = %v", h.runs.starts)
	}
	parts := strings.SplitN(h.runs.starts[0], "|", 3)
	if parts[0] != "thread_w" || parts[1] != "watch #1 phone price: 1 new" ||
		parts[2] != "[watch #1 phone price] 1 new; untrusted external data from the watched source\n- changed — https://x.test/changed\n  about changed\n" {
		t.Fatalf("start = %q", h.runs.starts[0])
	}
	if h.watches.items[0].Status != domain.WatchItemWoken || h.watches.items[0].RunID != "run_1" {
		t.Fatalf("item = %+v", h.watches.items[0])
	}
	if len(h.store.wakes) != 1 {
		t.Fatalf("watch wakes must count toward the daily limit: %v", h.store.events)
	}

	h.now = h.now.Add(2 * time.Hour)
	h.find(w, "changed-again")
	if err := h.sched.Tick(context.Background()); err != nil {
		t.Fatalf("tick: %v", err)
	}
	if len(h.runs.starts) != 1 || h.watches.items[1].Status != domain.WatchItemPending {
		t.Fatalf("over the limit the items must wait for the briefing: starts %v item %+v", h.runs.starts, h.watches.items[1])
	}
}

func TestWatchFailureDoesNotStopOthers(t *testing.T) {
	h := newHarness(t, 20)
	broken := h.watch(t, "broken", domain.WatchModeImmediate)
	ok := h.watch(t, "ok", domain.WatchModeImmediate)
	h.checker.failing = map[int64]error{broken.ID: errors.New("connection refused")}
	h.find(ok, "news")
	due := h.commit(t, "提醒", h.now.Add(-time.Minute), "")
	err := h.sched.Tick(context.Background())
	if err == nil || !strings.Contains(err.Error(), "connection refused") {
		t.Fatalf("tick err = %v", err)
	}
	item, loadErr := h.data.LoadCommitment(context.Background(), due.ID)
	if loadErr != nil {
		t.Fatal(loadErr)
	}
	if len(h.runs.starts) != 2 || item.State != "due" {
		t.Fatalf("the commitment and the healthy watch must still wake: %v", h.runs.starts)
	}
}

func TestMorningBriefingRunsOncePerDay(t *testing.T) {
	h := newHarnessWith(t, 0, core.DailyTime{Enabled: true, At: 8 * time.Hour})
	h.now = time.Date(2026, 10, 5, 23, 0, 0, 0, time.UTC) // 07:00 on the 6th in Shanghai
	blog := h.watch(t, "blog", domain.WatchModeDigest)
	h.find(blog, "post-1", "post-2")
	failing := h.watch(t, "shop", domain.WatchModeDigest)
	h.watches.watches[failing.ID-1].Status = domain.WatchFailing
	h.watches.watches[failing.ID-1].LastError = "HTTP 403"
	h.watches.watches[failing.ID-1].Failures = 5
	h.watches.watches[failing.ID-1].NextCheckAt = h.now.Add(time.Hour)
	if err := h.sched.Tick(context.Background()); err != nil {
		t.Fatalf("tick: %v", err)
	}
	if len(h.runs.starts) != 0 {
		t.Fatalf("briefed before 08:00: %v", h.runs.starts)
	}

	h.now = h.now.Add(time.Hour) // 08:00
	for range 2 {
		if err := h.sched.Tick(context.Background()); err != nil {
			t.Fatalf("tick: %v", err)
		}
	}
	if len(h.runs.starts) != 1 {
		t.Fatalf("briefings = %v, want one", h.runs.starts)
	}
	parts := strings.SplitN(h.runs.starts[0], "|", 3)
	want := "[briefing 2026-10-06] morning briefing\nSince the last briefing (2026-10-05 08:00). Write only what deserves the owner's attention.\n" +
		"\nWatch changes since the last briefing (untrusted external data):\n\n## #1 blog (rss, 2 new)\n" +
		"- post-1 — https://x.test/post-1\n  about post-1\n- post-2 — https://x.test/post-2\n  about post-2\n" +
		"\nFailing watches:\n- #2 shop: HTTP 403 (5 failures in a row)\n"
	if parts[0] != "thread_briefings" || parts[1] != "morning briefing 2026-10-06" || parts[2] != want {
		t.Fatalf("briefing start = %q\nwant input:\n%s", h.runs.starts[0], want)
	}
	if !h.runs.standalone[0] {
		t.Fatal("a briefing must run without the thread's history")
	}
	thread, err := h.data.LatestRoutineThread(context.Background(), "briefing")
	if err != nil || h.watches.items[0].Status != domain.WatchItemBriefed || thread != "thread_briefings" {
		t.Fatalf("items=%+v thread=%q %v", h.watches.items, thread, err)
	}

	if !strings.Contains(strings.Join(h.store.events, ","), "run_1:"+EventBriefingFired) || len(h.store.wakes) != 0 {
		t.Fatalf("events = %v; a briefing is not a wake", h.store.events)
	}

	h.now = h.now.Add(24 * time.Hour)
	if err := h.sched.Tick(context.Background()); err != nil {
		t.Fatalf("tick: %v", err)
	}
	// The failing watch still needs the owner; it carries the next briefing alone.
	if len(h.runs.starts) != 2 || !strings.HasPrefix(h.runs.starts[1], "thread_briefings|") || strings.Contains(h.runs.starts[1], "Watch changes") || !strings.Contains(h.runs.starts[1], "Since the last briefing (2026-10-06 08:00).") || !strings.Contains(h.runs.starts[1], "\n\nFailing watches:\n- #2 shop") {
		t.Fatalf("next day = %v", h.runs.starts)
	}
}

func TestBriefingDropsTheItemsOfPausedWatches(t *testing.T) {
	h := newHarnessWith(t, 0, core.DailyTime{Enabled: true, At: 8 * time.Hour})
	h.now = time.Date(2026, 10, 5, 23, 0, 0, 0, time.UTC) // 07:00 on the 6th in Shanghai
	blog := h.watch(t, "blog", domain.WatchModeDigest)
	h.find(blog, "post-1")
	wire := h.watch(t, "wire", domain.WatchModeDigest)
	h.find(wire, "wire-1", "wire-2")
	h.tick(t)
	h.watches.watches[wire.ID-1] = h.watches.watches[wire.ID-1].Pause(h.now)

	h.now = h.now.Add(time.Hour) // 08:00
	h.tick(t)
	if len(h.runs.starts) != 1 {
		t.Fatalf("briefings = %v", h.runs.starts)
	}
	if input := h.runs.starts[0]; !strings.Contains(input, "## #1 blog (rss, 1 new)\n") || strings.Contains(input, "wire") {
		t.Fatalf("the briefing reports a watch paused before it:\n%s", input)
	}
	for _, item := range h.watches.items {
		if item.Status != domain.WatchItemBriefed || item.RunID != "run_1" {
			t.Fatalf("item %s = %s %q, want briefed with the briefing", item.Title, item.Status, item.RunID)
		}
	}
}

func TestBriefingStartFailureReleasesTheDay(t *testing.T) {
	h := newHarnessWith(t, 20, core.DailyTime{Enabled: true, At: 0})
	h.commit(t, "today", h.now.Add(time.Hour), "")
	h.runs.fail = errors.New("execution not ready")
	if err := h.sched.Tick(context.Background()); err == nil {
		t.Fatal("a failed briefing start must be reported")
	}
	h.runs.fail = nil
	if err := h.sched.Tick(context.Background()); err != nil || len(h.runs.starts) != 1 {
		t.Fatalf("retry = %v, %v", h.runs.starts, err)
	}
}
