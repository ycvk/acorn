package wake

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/ycvk/acorn/internal/core"
	"github.com/ycvk/acorn/internal/oak/domain"
	"github.com/ycvk/acorn/internal/store"
)

// memStore captures emitted wake events and autonomous usage.
type memStore struct {
	mu      sync.Mutex
	wakes   []time.Time
	clock   func() time.Time
	events  []string
	tokens  int
	usageAt time.Time
}

func (s *memStore) SaveContextSnapshot(context.Context, string, string) error { return nil }

func (s *memStore) CountWakesSince(_ context.Context, since time.Time) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	n := 0
	for _, at := range s.wakes {
		if !at.Before(since) {
			n++
		}
	}
	return n, nil
}

func (s *memStore) AppendEvent(_ context.Context, runID, kind string, _ any) (core.EventRecord, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.events = append(s.events, runID+":"+kind)
	if kind == domain.EventWakeFired {
		s.wakes = append(s.wakes, s.clock())
	}
	return core.EventRecord{}, nil
}

type fakeRuns struct {
	commitments domain.CommitmentStore
	// records, when set, gets a running run for each start.
	records    *store.Store
	clock      func() time.Time
	mu         sync.Mutex
	starts     []string   // threadID|wake|input
	standalone []bool     // per start
	sources    [][]string // per start
	fail       error
	pieces     []string        // storyID|day, per piece started
	pieceFail  map[int64]error // by story
	// starting, when set, runs as a wake run starts, before it is recorded.
	starting func()
}

func (r *fakeRuns) StartStoryPiece(_ context.Context, storyID int64, day string) (string, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if err := r.pieceFail[storyID]; err != nil {
		return "", err
	}
	r.pieces = append(r.pieces, fmt.Sprintf("%d|%s", storyID, day))
	return fmt.Sprintf("run_piece_%d", storyID), nil
}

func (r *fakeRuns) StartRoutineRun(_ context.Context, threadID, title, input string, wake domain.ScheduledWake) (string, string, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.fail != nil {
		return "", "", r.fail
	}
	if threadID == "" {
		threadID = "thread_" + strings.ToLower(title)
	}
	r.starts = append(r.starts, threadID+"|"+wake.Reason+"|"+input)
	r.standalone = append(r.standalone, wake.Standalone)
	r.sources = append(r.sources, wake.SourceIDs)
	return threadID, fmt.Sprintf("run_%d", len(r.starts)), nil
}

func (r *fakeRuns) StartThreadRun(ctx context.Context, threadID, input string, wake domain.ScheduledWake) (string, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.fail != nil {
		return "", r.fail
	}
	r.starts = append(r.starts, threadID+"|"+wake.Reason+"|"+input)
	r.standalone = append(r.standalone, wake.Standalone)
	r.sources = append(r.sources, wake.SourceIDs)
	runID := fmt.Sprintf("run_%d", len(r.starts))
	return runID, r.record(ctx, runID, threadID, input)
}

// record creates the started run in records, after the runs a test created
// itself.
func (r *fakeRuns) record(ctx context.Context, runID, threadID, input string) error {
	if r.records == nil {
		return nil
	}
	return r.records.CreateRun(ctx, core.RunCreateParams{RunID: runID, SessionID: threadID, TurnIndex: 100 + len(r.starts), Input: input})
}

func (r *fakeRuns) StartWakeRun(ctx context.Context, threadID, input string, wake domain.ScheduledWake) (string, error) {
	if r.starting != nil {
		r.starting()
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.fail != nil {
		return "", r.fail
	}
	r.starts = append(r.starts, threadID+"|"+wake.Reason+"|"+input)
	r.standalone = append(r.standalone, wake.Standalone)
	runID := fmt.Sprintf("run_%d", len(r.starts))
	if commitment := wake.Commitment; commitment != nil {
		if err := r.commitments.StartCommitmentOccurrence(ctx, commitment.Occurrence, runID, commitment.Next, r.clock()); err != nil {
			return "", err
		}
	}
	return runID, r.record(ctx, runID, threadID, input)
}

// memKnowledge lists notes straight from the store.
type memKnowledge struct{ store *store.Store }

func (k memKnowledge) Recent(ctx context.Context, prefix string, limit int) ([]domain.KnowledgeHit, error) {
	return k.store.RecentKnowledge(ctx, prefix, limit)
}

type harness struct {
	store   *memStore
	runs    *fakeRuns
	watches *memWatches
	checker *fakeChecker
	sched   *Scheduler
	now     time.Time
	data    *store.Store
	panels  *fakePanels
	news    *fakeNews
	sorter  *fakeSorter
	// workstation is where follow-ups are checked.
	workstation *fakeWorkstation
	// settings are what the owner saved; each tick reads them.
	settings domain.Settings
}

func (h *harness) Settings(context.Context) (domain.Settings, error) { return h.settings, nil }

func newHarness(t *testing.T, limit int) *harness {
	t.Helper()
	return newHarnessWith(t, limit, domain.DailyTime{})
}

func newHarnessWith(t *testing.T, limit int, briefing domain.DailyTime) *harness {
	t.Helper()
	loc, err := time.LoadLocation("Asia/Shanghai")
	if err != nil {
		t.Fatal(err)
	}
	h := &harness{runs: &fakeRuns{}, watches: newMemWatches(), news: &fakeNews{}, workstation: newFakeWorkstation(), now: time.Date(2026, 10, 5, 1, 0, 0, 0, time.UTC),
		settings: domain.Settings{Location: loc, WakeDailyLimit: limit, WakeDailyTokens: 300000, Briefing: briefing}}
	h.data, err = store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := h.data.Close(); err != nil {
			t.Error(err)
		}
	})
	h.runs.commitments = h.data
	h.runs.clock = func() time.Time { return h.now }
	h.store = &memStore{clock: func() time.Time { return h.now }}
	h.checker = &fakeChecker{watches: h.watches, found: map[int64][]domain.WatchItem{}, clock: func() time.Time { return h.now }}
	h.sorter = &fakeSorter{checker: h.checker}
	h.sched, err = NewScheduler(Config{
		Store: h.store, Commitments: h.data, Memory: h.data, Skills: h.data, Knowledge: memKnowledge{h.data}, RunRecords: h.data, Events: h.store, Runs: h.runs, Watches: h.watches, Checker: h.checker, News: h.news, Sorter: h.sorter, Stories: h.data, Triggers: h.data,
		Clock: func() time.Time { return h.now }, Settings: h, Interval: time.Second,
		Routines: h.data, FollowUps: h.data, Goals: h.data, Workstation: h.workstation,
	})
	if err != nil {
		t.Fatal(err)
	}
	return h
}

func (h *harness) commit(t *testing.T, content string, wakeAt time.Time, recurrence string) domain.Commitment {
	t.Helper()
	item, err := h.data.AddCommitment(context.Background(), domain.Commitment{
		State: "scheduled", Content: content,
		SessionID: "thread_1", WakeAt: wakeAt, Recurrence: recurrence, CreatedAt: h.now.Add(-72 * time.Hour),
	})
	if err != nil {
		t.Fatal(err)
	}
	return item
}

func TestTickWakesDueCommitmentOnce(t *testing.T) {
	h := newHarness(t, 20)
	due := h.commit(t, "提醒 owner 看 X", h.now.Add(-time.Minute), "")
	h.commit(t, "later", h.now.Add(time.Hour), "")
	for range 2 {
		if err := h.sched.Tick(context.Background()); err != nil {
			t.Fatalf("tick: %v", err)
		}
	}
	if len(h.runs.starts) != 1 {
		t.Fatalf("starts = %v, want exactly one", h.runs.starts)
	}
	start := h.runs.starts[0]
	if !strings.HasPrefix(start, "thread_1|commitment #1: 提醒 owner 看 X|[commitment #1, made 2026-10-02 09:00] 提醒 owner 看 X") {
		t.Fatalf("start = %q", start)
	}
	if got, _ := h.data.LoadCommitment(context.Background(), due.ID); got.State != "due" {
		t.Fatalf("status = %s", got.State)
	}
	if len(h.store.events) != 1 || h.store.events[0] != "run_1:wake.fired" {
		t.Fatalf("events = %v", h.store.events)
	}
}

// The trigger loop and the main loop wake the agent at the same time; the
// day's last wake goes to one of them.
func TestTheDaysLastWakeGoesToOneLoop(t *testing.T) {
	h := newHarness(t, 1)
	first := h.commit(t, "A", h.now.Add(-time.Minute), "")
	second := h.commit(t, "B", h.now.Add(-time.Minute), "")
	other := make(chan error, 1)
	var once sync.Once
	h.runs.starting = func() {
		once.Do(func() {
			go func() { other <- h.sched.wake(context.Background(), second, h.now, h.settings) }()
			// The other loop has time to check the budget before this wake
			// is recorded.
			time.Sleep(100 * time.Millisecond)
		})
	}
	if err := h.sched.wake(context.Background(), first, h.now, h.settings); err != nil {
		t.Fatal(err)
	}
	if err := <-other; err != nil {
		t.Fatal(err)
	}
	if len(h.runs.starts) != 1 {
		t.Fatalf("starts = %v, want one within the daily limit", h.runs.starts)
	}
}

func TestCommitmentWakeCarriesItsConcern(t *testing.T) {
	h := newHarness(t, 20)
	concern := h.concernIn(t, "thread_a", "跟进 A 项目", h.now.Add(-time.Hour))
	concern.Outcome = "一份 Markdown，列出 v1.5 的不兼容变更"
	concern = h.reviseConcern(t, concern, "等 v1.5 发布", h.now.Add(-time.Minute))
	if _, err := h.data.AddCommitment(context.Background(), domain.Commitment{Content: "看 v1.5 发布了没有", SessionID: "thread_a", ConcernID: concern.ID, WakeAt: h.now.Add(-time.Minute), CreatedAt: h.now.Add(-72 * time.Hour)}); err != nil {
		t.Fatal(err)
	}
	if err := h.sched.Tick(context.Background()); err != nil {
		t.Fatal(err)
	}
	want := "thread_a|commitment #1: 看 v1.5 发布了没有|[commitment #1, made 2026-10-02 09:00] 看 v1.5 发布了没有\nConcern " + concern.ID + " rev 2 [active]: 跟进 A 项目\nOutcome: 一份 Markdown，列出 v1.5 的不兼容变更\nLatest reason: 等 v1.5 发布"
	if len(h.runs.starts) != 1 || h.runs.starts[0] != want {
		t.Fatalf("starts = %q, want %q", h.runs.starts, want)
	}
}

func TestTickRespectsDailyLimitPerLocalDay(t *testing.T) {
	h := newHarness(t, 1)
	h.commit(t, "a", h.now.Add(-time.Minute), "")
	h.commit(t, "b", h.now.Add(-time.Minute), "")
	if err := h.sched.Tick(context.Background()); err != nil {
		t.Fatalf("tick: %v", err)
	}
	if len(h.runs.starts) != 1 {
		t.Fatalf("starts = %v, want the limit of 1", h.runs.starts)
	}
	h.now = h.now.Add(16 * time.Hour) // 01:00 the next day in Shanghai
	if err := h.sched.Tick(context.Background()); err != nil {
		t.Fatalf("tick: %v", err)
	}
	if len(h.runs.starts) != 2 {
		t.Fatalf("deferred commitment did not wake the next day: %v", h.runs.starts)
	}

	off := newHarness(t, 0)
	off.commit(t, "a", off.now.Add(-time.Minute), "")
	if err := off.sched.Tick(context.Background()); err != nil || len(off.runs.starts) != 0 {
		t.Fatalf("daily_limit 0 must disable wakes: starts=%v err=%v", off.runs.starts, err)
	}
}

func TestTickSchedulesNextRecurrence(t *testing.T) {
	h := newHarness(t, 20)
	h.commit(t, "早安简报", h.now.Add(-time.Minute), "0 8 * * *")
	if err := h.sched.Tick(context.Background()); err != nil {
		t.Fatalf("tick: %v", err)
	}
	items, _ := h.data.ListCommitments(context.Background(), true)
	if len(items) != 1 || items[0].Recurrence != "0 8 * * *" {
		t.Fatalf("next occurrence = %+v", items)
	}
	if want := time.Date(2026, 10, 6, 0, 0, 0, 0, time.UTC); !items[0].WakeAt.Equal(want) {
		t.Fatalf("next wake = %v, want %v (08:00 Shanghai tomorrow)", items[0].WakeAt, want)
	}
}

func TestTickRetriesWhenRunCannotStart(t *testing.T) {
	h := newHarness(t, 20)
	item := h.commit(t, "x", h.now.Add(-time.Minute), "")
	h.runs.fail = errors.New("thread store down")
	err := h.sched.Tick(context.Background())
	if err == nil || !strings.Contains(err.Error(), "thread store down") {
		t.Fatalf("tick error = %v", err)
	}
	got, _ := h.data.LoadCommitment(context.Background(), item.ID)
	if got.State != "scheduled" || !got.WakeAt.Equal(h.now.Add(retryDelay)) {
		t.Fatalf("commitment = %+v, want active and moved by %v", got, retryDelay)
	}
	if len(h.store.events) != 0 {
		t.Fatalf("no wake may be recorded for a run that did not start: %v", h.store.events)
	}
}

func TestNewSchedulerRequiresDependencies(t *testing.T) {
	if _, err := NewScheduler(Config{}); err == nil {
		t.Fatal("empty config must fail")
	}
}

// fakeNotifier records pushes and counts flushes.
type fakeNotifier struct {
	mu      sync.Mutex
	pushed  []domain.Notification
	flushes int
}

func (f *fakeNotifier) Notify(_ context.Context, n domain.Notification) (domain.Notification, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.pushed = append(f.pushed, n)
	return n, nil
}

func (f *fakeNotifier) FlushDue(context.Context) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.flushes++
	return nil
}

func (f *fakeNotifier) flushCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.flushes
}

func TestTickFlushesQueuedNotifications(t *testing.T) {
	h := newHarness(t, 20)
	notifier := &fakeNotifier{}
	h.sched.WithNotifications(notifier)
	if err := h.sched.Tick(context.Background()); err != nil || notifier.flushCount() != 1 {
		t.Fatalf("flush calls = %d err=%v", notifier.flushCount(), err)
	}
}

func (s *memStore) SumAutonomousTokensSince(_ context.Context, since time.Time) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.usageAt.Before(since) {
		return 0, nil
	}
	return s.tokens, nil
}
func (s *memStore) UsageReport(ctx context.Context, since time.Time) (domain.UsageReport, error) {
	n, err := s.SumAutonomousTokensSince(ctx, since)
	return domain.UsageReport{AutonomousTokens: n}, err
}
