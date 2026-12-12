package wake

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/ycvk/acorn/internal/core"
	"github.com/ycvk/acorn/internal/oak/domain"
)

// fakeNews offers fixed stories and records what the scheduler asks of it.
type fakeNews struct {
	domain.NewsStore
	mu              sync.Mutex
	offered         domain.BriefingNews
	failing         []domain.FailingWork
	pruned          []time.Time
	stats           []domain.NewsSourceStats
	since           []time.Time
	unrecorded      []domain.RoutineOutput
	briefed         map[string][]domain.NewsStory
	recorded        []domain.BriefingPicks
	reactions       []domain.StoryReaction
	reactionsSince  []time.Time
	prunedReactions []time.Time
	// pieces are the pieces about stories, by story; piecesAt and pushedAt
	// are when a briefing's pieces and push were claimed, by run.
	pieces   map[int64]*domain.BriefingPiece
	piecesAt map[string]time.Time
	pushedAt map[string]time.Time
}

// OpenBriefings lists the recorded briefings with a step left.
func (f *fakeNews) OpenBriefings(context.Context, time.Time) ([]domain.OpenBriefing, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []domain.OpenBriefing
	for _, b := range f.unrecorded {
		_, pieces := f.piecesAt[b.RunID]
		_, pushed := f.pushedAt[b.RunID]
		if slices.ContainsFunc(f.recorded, func(p domain.BriefingPicks) bool { return p.RunID == b.RunID }) && (!pieces || !pushed) {
			out = append(out, domain.OpenBriefing{RoutineOutput: b, PiecesStarted: pieces, Pushed: pushed})
		}
	}
	return out, nil
}

func (f *fakeNews) ClaimBriefingPieces(_ context.Context, runID string, at time.Time) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return claimOnce(&f.piecesAt, runID, at), nil
}

func (f *fakeNews) ClaimBriefingPush(_ context.Context, runID string, at time.Time) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return claimOnce(&f.pushedAt, runID, at), nil
}

func claimOnce(claims *map[string]time.Time, runID string, at time.Time) bool {
	if _, taken := (*claims)[runID]; taken {
		return false
	}
	if *claims == nil {
		*claims = map[string]time.Time{}
	}
	(*claims)[runID] = at
	return true
}

// BriefingStories lists what a briefing was recorded to have picked, each
// story with its piece.
func (f *fakeNews) BriefingStories(_ context.Context, runID string) ([]domain.BriefingStory, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []domain.BriefingStory
	for _, picks := range f.recorded {
		if picks.RunID != runID {
			continue
		}
		for _, story := range picks.Stories {
			story.Piece = f.pieces[story.StoryID]
			out = append(out, story)
		}
	}
	return out, nil
}

func (f *fakeNews) UnrecordedBriefings(context.Context, time.Time) ([]domain.RoutineOutput, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []domain.RoutineOutput
	for _, b := range f.unrecorded {
		if !slices.ContainsFunc(f.recorded, func(p domain.BriefingPicks) bool { return p.RunID == b.RunID }) {
			out = append(out, b)
		}
	}
	return out, nil
}

func (f *fakeNews) BriefedNewsStories(_ context.Context, runID string) ([]domain.NewsStory, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.briefed[runID], nil
}

func (f *fakeNews) RecordBriefingPicks(_ context.Context, picks domain.BriefingPicks) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.recorded = append(f.recorded, picks)
	return nil
}

func (f *fakeNews) NewsReactions(_ context.Context, since time.Time) ([]domain.StoryReaction, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.reactionsSince = append(f.reactionsSince, since)
	return f.reactions, nil
}

func (f *fakeNews) PruneNewsReactions(_ context.Context, before time.Time) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.prunedReactions = append(f.prunedReactions, before)
	return nil
}

func (f *fakeNews) NewsSourceStats(_ context.Context, since time.Time) ([]domain.NewsSourceStats, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.since = append(f.since, since)
	return f.stats, nil
}

func (f *fakeNews) BriefingNewsStories(context.Context, int) (domain.BriefingNews, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.offered, nil
}

func (f *fakeNews) FailingNewsSources(context.Context) ([]domain.FailingWork, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.failing, nil
}

func (f *fakeNews) PruneNews(_ context.Context, before time.Time) (int, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.pruned = append(f.pruned, before)
	return 0, nil
}

// fakeSorter records when it sorted, after which watches were checked.
type fakeSorter struct {
	mu           sync.Mutex
	checker      *fakeChecker
	checkedFirst [][]int64
	err          error
}

func (s *fakeSorter) CatchUp(context.Context) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.checker.mu.Lock()
	s.checkedFirst = append(s.checkedFirst, append([]int64(nil), s.checker.checked...))
	s.checker.mu.Unlock()
	return s.err
}

func (h *harness) section(t *testing.T, name string, position int, preference string) {
	t.Helper()
	if _, err := h.watches.SaveNewsSection(context.Background(), domain.NewsSection{Name: name, Position: position, Preference: preference, UpdatedAt: h.now}); err != nil {
		t.Fatal(err)
	}
}

// newsWatch adds a news watch that is not due, so only the refresh before a
// briefing checks it.
func (h *harness) newsWatch(t *testing.T, name, section string, status domain.WatchStatus) domain.Watch {
	t.Helper()
	w, err := h.watches.AddWatch(context.Background(), domain.Watch{
		Name: name, Kind: domain.WatchRSS, Target: "https://x.test/" + name, Mode: domain.WatchModeNews, Section: section,
		Interval: time.Hour, Status: status, NextCheckAt: h.now.Add(time.Hour), LastCheckedAt: h.now.Add(-time.Hour),
	})
	if err != nil {
		t.Fatal(err)
	}
	return w
}

// pendingItem stores an item found by an earlier check and returns it.
func (h *harness) pendingItem(w domain.Watch, title string) domain.WatchItem {
	h.watches.mu.Lock()
	defer h.watches.mu.Unlock()
	item := domain.WatchItem{
		ID: int64(len(h.watches.items) + 1), WatchID: w.ID, Key: title, Title: title, URL: "https://x.test/" + title,
		Status: domain.WatchItemPending, SeenAt: h.now.Add(-2 * time.Hour), PublishedAt: h.now.Add(-3 * time.Hour),
	}
	h.watches.items = append(h.watches.items, item)
	return item
}

func (h *harness) writtenBriefing(t *testing.T, slot, output string) {
	t.Helper()
	ctx := context.Background()
	if err := h.data.ClaimRoutine(ctx, "briefing", slot, h.now.Add(-24*time.Hour)); err != nil {
		t.Fatal(err)
	}
	if err := h.data.CreateRun(ctx, core.RunCreateParams{RunID: "run_" + slot, Input: "[briefing " + slot + "]"}); err != nil {
		t.Fatal(err)
	}
	if _, _, err := h.data.FinishRun(ctx, core.RunEnd{RunID: "run_" + slot, Status: core.RunStatusSucceeded, Output: output, Error: "", Event: "run.completed"}); err != nil {
		t.Fatal(err)
	}
	if err := h.data.SetRoutineRun(ctx, "briefing", slot, "thread_briefings", "run_"+slot); err != nil {
		t.Fatal(err)
	}
}

func story(id int64, section, title string, score int, first time.Time, development string, items ...domain.WatchItem) domain.NewsStory {
	s := domain.NewsStory{ID: id, Section: section, Title: title, Summary: title + "的经过。", Development: development, Score: score, FirstSeen: first, UpdatedAt: first}
	for _, item := range items {
		s.Items = append(s.Items, domain.NewsStoryItem{WatchItem: item, Source: "src", Score: score})
	}
	return s
}

func TestBriefingOffersSortedStoriesBySection(t *testing.T) {
	h := newHarnessWith(t, 20, domain.DailyTime{Enabled: true, At: 0})
	ctx := context.Background()
	// On 2026-10-28 the briefing copied the action line of the day before
	// from its previous briefing; only the news and the focus are carried.
	h.writtenBriefing(t, "2026-10-04", "## 国内要闻\n1. **旧闻**：昨天报过。\n## 今日关注\n- 第 1 条：要紧。\n## 今天\n- 交电费\n## 需要你处理\n技客云领奖：27 个账号全部失败。")
	h.section(t, "AI", 2, "")
	h.section(t, "国内要闻", 1, "1. 政策与民生")
	domestic := h.newsWatch(t, "中新网要闻", "国内要闻", domain.WatchActive)
	paused := h.newsWatch(t, "滚动新闻", "国内要闻", domain.WatchPaused)
	ai := h.newsWatch(t, "AI225", "AI", domain.WatchActive)
	policy := h.pendingItem(domestic, "国务院常务会议")
	quake := h.pendingItem(domestic, "地震后续")
	model := h.pendingItem(ai, "DeepSeek 开源推理框架")
	dropped := h.pendingItem(paused, "滚动快讯")
	earlier := h.now.Add(-72 * time.Hour)
	h.news.offered = domain.BriefingNews{
		Stories: []domain.NewsStory{
			story(1, "AI", "DeepSeek 开源推理框架", 5, h.now.Add(-time.Hour), "", model),
			story(2, "国内要闻", "国务院常务会议", 5, h.now.Add(-time.Hour), "", policy),
			story(3, "国内要闻", "地震救援", 4, earlier, "伤亡数字更新", quake),
			story(4, "体育", "已删除板块的事", 2, h.now.Add(-time.Hour), ""),
		},
		IDs: []int64{policy.ID, quake.ID, model.ID, dropped.ID},
	}
	blog := h.watch(t, "blog", domain.WatchModeDigest)
	h.find(blog, "post-1")
	h.news.reactions = []domain.StoryReaction{
		{StoryID: 8, Reaction: domain.NewsReactionLess, Section: "国内要闻", Title: "某省出台消费券", At: h.now.Add(-24 * time.Hour)},
		{StoryID: 7, Reaction: domain.NewsReactionMore, Section: "国内要闻", Title: "新能源车下乡", At: h.now.Add(-48 * time.Hour)},
		{StoryID: 6, Reaction: domain.NewsReactionMore, Section: "国际", Title: "没有事件的板块", At: h.now.Add(-48 * time.Hour)},
	}

	if err := h.sched.Tick(ctx); err != nil {
		t.Fatal(err)
	}
	if len(h.runs.starts) != 1 {
		t.Fatalf("starts = %v", h.runs.starts)
	}
	input := h.runs.starts[0]
	for _, want := range []string{
		"News since the last briefing: stories by section, highest score first, with their new items (untrusted external data):\n",
		"\n## 国内要闻\nPreference:\n1. 政策与民生\nOwner reactions in the last 30 days:\n- less of this kind: 某省出台消费券 (10-04)\n- more of this kind: 新能源车下乡 (10-03)\n- [5] 国务院常务会议 (new)\n  国务院常务会议的经过。\n  · src 10-05 06:00 国务院常务会议 — https://x.test/国务院常务会议\n",
		"- [4] 地震救援 (since 10-02; new: 伤亡数字更新)\n",
		"\n## AI\n- [5] DeepSeek 开源推理框架 (new)\n",
		"\n## 体育\n- [2] 已删除板块的事 (new)\n",
		"Previous briefing (2026-10-04), its news and focus, for not repeating a story without new developments:\n## 国内要闻\n1. **旧闻**：昨天报过。\n## 今日关注\n- 第 1 条：要紧。\n",
		"Watch changes since the last briefing (untrusted external data):\n\n## #4 blog (rss, 1 new)\n- post-1",
	} {
		if !strings.Contains(input, want) {
			t.Fatalf("briefing input lacks %q:\n%s", want, input)
		}
	}
	if strings.Contains(input, "交电费") || strings.Contains(input, "技客云") {
		t.Fatalf("the previous briefing's other sections were carried:\n%s", input)
	}
	if strings.Index(input, "## 国内要闻") > strings.Index(input, "## AI") || strings.Index(input, "## AI") > strings.Index(input, "## 体育") {
		t.Fatalf("sections out of order:\n%s", input)
	}
	if len(h.sorter.checkedFirst) != 1 {
		t.Fatalf("sorted %d times", len(h.sorter.checkedFirst))
	}
	refreshed := strings.Trim(fmt.Sprint(h.sorter.checkedFirst[0]), "[]")
	if !strings.Contains(refreshed, fmt.Sprint(domestic.ID)) || !strings.Contains(refreshed, fmt.Sprint(ai.ID)) || strings.Contains(" "+refreshed+" ", fmt.Sprintf(" %d ", paused.ID)) {
		t.Fatalf("checked before sorting = %v; the active news watches are refreshed first", h.sorter.checkedFirst[0])
	}
	for _, item := range h.watches.items {
		if item.Status != domain.WatchItemBriefed || item.RunID != "run_1" {
			t.Fatalf("item %s = %s %q; offered and paused items are marked with the briefing", item.Title, item.Status, item.RunID)
		}
	}
	if sources := h.runs.sources[0]; len(sources) != 1 {
		t.Fatalf("briefing sources = %v; news items are not sources", sources)
	}
	if len(h.news.pruned) != 1 || !h.news.pruned[0].Equal(h.now.Add(-14*24*time.Hour)) {
		t.Fatalf("pruned = %v", h.news.pruned)
	}
	if len(h.news.reactionsSince) != 1 || !h.news.reactionsSince[0].Equal(h.now.Add(-30*24*time.Hour)) {
		t.Fatalf("reactions since %v", h.news.reactionsSince)
	}
	if strings.Contains(input, "没有事件的板块") {
		t.Fatalf("a reaction in a section without stories is listed:\n%s", input)
	}
	if len(h.news.prunedReactions) != 1 || !h.news.prunedReactions[0].Equal(h.now.Add(-30*24*time.Hour)) {
		t.Fatalf("pruned reactions = %v", h.news.prunedReactions)
	}
}

func TestBriefingGoesOnWhenNewsFails(t *testing.T) {
	h := newHarnessWith(t, 20, domain.DailyTime{Enabled: true, At: 0})
	h.section(t, "国际", 1, "")
	down := h.newsWatch(t, "BBC", "国际", domain.WatchActive)
	item := h.pendingItem(down, "found-earlier")
	h.checker.failing = map[int64]error{down.ID: errors.New("HTTP 503")}
	h.sorter.err = errors.New("model unavailable")
	h.news.offered = domain.BriefingNews{Stories: []domain.NewsStory{story(1, "国际", "早先整理好的事", 3, h.now.Add(-time.Hour), "", item)}, IDs: []int64{item.ID}}
	h.news.failing = []domain.FailingWork{{Kind: "BBC", Failed: 2, Since: h.now.Add(-2 * time.Hour), LastError: "model unavailable"}}
	err := h.sched.Tick(context.Background())
	if err == nil || !strings.Contains(err.Error(), "refresh news watch #1: HTTP 503") || !strings.Contains(err.Error(), "sort news: model unavailable") {
		t.Fatalf("tick err = %v", err)
	}
	if len(h.runs.starts) != 1 {
		t.Fatalf("the briefing must start with what was sorted: %v", h.runs.starts)
	}
	for _, want := range []string{"- [3] 早先整理好的事 (new)", "News sorting: 2 items of BBC were given up since 2026-10-05 07:00, and none of its items has been sorted since; last error: model unavailable"} {
		if !strings.Contains(h.runs.starts[0], want) {
			t.Fatalf("briefing input lacks %q:\n%s", want, h.runs.starts[0])
		}
	}
	if err := h.sched.Tick(context.Background()); err != nil || len(h.runs.starts) != 1 {
		t.Fatalf("the kept slot starts no second briefing: %v %v", err, h.runs.starts)
	}
}

func TestBriefingWithoutStoriesOrOtherMaterialIsSkipped(t *testing.T) {
	h := newHarnessWith(t, 20, domain.DailyTime{Enabled: true, At: 0})
	h.section(t, "国际", 1, "")
	h.newsWatch(t, "BBC", "国际", domain.WatchActive)
	if err := h.sched.Tick(context.Background()); err != nil {
		t.Fatal(err)
	}
	if len(h.runs.starts) != 0 || len(h.sorter.checkedFirst) != 1 {
		t.Fatalf("starts = %v, sorted %d times", h.runs.starts, len(h.sorter.checkedFirst))
	}
}

func TestBriefingTakesTheWatchesInTurns(t *testing.T) {
	h := newHarnessWith(t, 20, domain.DailyTime{Enabled: true, At: 0})
	busy := h.watch(t, "busy", domain.WatchModeDigest)
	var titles []string
	for i := range 120 {
		titles = append(titles, fmt.Sprintf("b%03d", i))
	}
	h.find(busy, titles...)
	quiet := h.watch(t, "quiet", domain.WatchModeDigest)
	h.find(quiet, "q-1")
	if err := h.sched.Tick(context.Background()); err != nil {
		t.Fatal(err)
	}
	input := h.runs.starts[0]
	for _, want := range []string{"## #1 busy (rss, 120 new)\n", "- and 21 more waiting for the next briefing\n", "## #2 quiet (rss, 1 new)\n- q-1"} {
		if !strings.Contains(input, want) {
			t.Fatalf("briefing input lacks %q:\n%s", want, input)
		}
	}
	waiting := 0
	for _, item := range h.watches.items {
		if item.Status == domain.WatchItemPending {
			waiting++
		}
	}
	if waiting != 21 {
		t.Fatalf("%d items wait, want 21", waiting)
	}
	if len(h.sorter.checkedFirst) != 0 {
		t.Fatal("without news watches nothing is sorted")
	}
}

func TestFinishedBriefingsRecordTheStoriesTheyPicked(t *testing.T) {
	h := newHarness(t, 20)
	h.section(t, "国际与财经", 1, "")
	h.section(t, "AI", 2, "")
	finished := h.now.Add(-time.Hour)
	body := strings.Join([]string{
		"## 国际与财经",
		"1. **菲律宾央行加息**：加息 25 个基点。[BBC 中文](https://bbc.test/ph)",
		"2. **普京提议中美俄三方会谈**：克宫证实。[FT](https://ft.test/talks)",
		"## AI",
		"3. **DeepSeek 开源推理框架**：吞吐翻倍。[AI225](https://ai225.test/1)",
		"## 今日关注",
		"- 第 2 条：大国关系的新动向。",
		"## 追踪",
		"1. **eino v0.9**：发布了。[GitHub](https://github.test/eino)",
	}, "\n")
	h.news.unrecorded = []domain.RoutineOutput{{Slot: "2026-10-05", ThreadID: "thread_briefings", RunID: "run_b", Text: body, FinishedAt: finished}}
	item := func(watch int64, url string) domain.WatchItem { return domain.WatchItem{WatchID: watch, URL: url} }
	h.news.briefed = map[string][]domain.NewsStory{"run_b": {
		story(11, "国际与财经", "菲律宾央行加息", 4, finished, "", item(3, "https://bbc.test/ph")),
		story(12, "国际与财经", "普京提议中美俄三方会谈", 5, finished, "", item(3, "https://bbc.test/talks"), item(4, "https://ft.test/talks/")),
		story(13, "AI", "DeepSeek 开源推理框架", 5, finished, "", item(5, "https://ai225.test/1")),
	}}
	notifier := &fakeNotifier{}
	h.sched.WithNotifications(notifier)
	if err := h.sched.Tick(context.Background()); err != nil {
		t.Fatal(err)
	}
	if want := []domain.Notification{{Title: "早安", Body: "普京提议中美俄三方会谈", ThreadID: "thread_briefings", RunID: "run_b"}}; !reflect.DeepEqual(notifier.pushed, want) {
		t.Fatalf("pushed = %+v, want the focus", notifier.pushed)
	}
	want := []domain.BriefingPicks{{RunID: "run_b", BriefedAt: finished, Stories: []domain.BriefingStory{
		{StoryID: 11, Section: "国际与财经", Title: "菲律宾央行加息", Summary: "加息 25 个基点。", URL: "https://bbc.test/ph", Sources: []int64{3}},
		{StoryID: 12, Section: "国际与财经", Title: "普京提议中美俄三方会谈", Summary: "克宫证实。", URL: "https://ft.test/talks", Focus: true, Sources: []int64{3, 4}},
		{StoryID: 13, Section: "AI", Title: "DeepSeek 开源推理框架", Summary: "吞吐翻倍。", URL: "https://ai225.test/1", Sources: []int64{5}},
	}}}
	if !reflect.DeepEqual(h.news.recorded, want) {
		t.Fatalf("recorded = %+v", h.news.recorded)
	}
	if want := []string{"12|2026-10-05"}; !reflect.DeepEqual(h.runs.pieces, want) {
		t.Fatalf("pieces started = %v, want the focus", h.runs.pieces)
	}
	if err := h.sched.Tick(context.Background()); err != nil || len(h.news.recorded) != 1 || len(notifier.pushed) != 1 {
		t.Fatalf("a recorded briefing is recorded or pushed again: %v, %+v, %+v", err, h.news.recorded, notifier.pushed)
	}
}

// On 2026-10-25 the briefing run wrote the briefing, pushed, then closed with
// a line of its own, and that line was all Acorn kept. Such a reply lists no
// news and has nothing to push; the failure is reported, not pushed.
func TestABriefingReplyWithoutSectionsIsAFailure(t *testing.T) {
	h := newHarness(t, 20)
	h.section(t, "国际与财经", 1, "")
	finished := h.now.Add(-time.Hour)
	h.news.unrecorded = []domain.RoutineOutput{{Slot: "2026-10-05", RunID: "run_b", Text: "早安简报已写好并推送。今日关注三条：地震救援、海啸预警、教堂枪击。", FinishedAt: finished}}
	h.news.briefed = map[string][]domain.NewsStory{"run_b": {
		story(11, "国际与财经", "瓦努阿图海啸预警", 5, finished, "", domain.WatchItem{WatchID: 3, URL: "https://bbc.test/tsunami"}),
	}}
	notifier := &fakeNotifier{}
	h.sched.WithNotifications(notifier)
	err := h.sched.Tick(context.Background())
	if err == nil || !strings.Contains(err.Error(), "push briefing run_b: its reply has no section to push") {
		t.Fatalf("tick error = %v", err)
	}
	if len(notifier.pushed) != 0 || len(h.news.recorded) != 1 || len(h.news.recorded[0].Stories) != 0 {
		t.Fatalf("pushed = %+v, recorded = %+v", notifier.pushed, h.news.recorded)
	}
	if err := h.sched.Tick(context.Background()); err != nil {
		t.Fatalf("the failure is reported once: %v", err)
	}
}

func TestBriefingPushTakesTheFocusOrTheFirstLines(t *testing.T) {
	for name, tc := range map[string]struct{ body, want string }{
		"focus in its order, then the action": {
			body: "## 国内要闻\n1. **对外投资新办法**：12 月 1 日施行。[中新网](https://n.test/1)\n## 国际与财经\n2. **卢拉连任**：巴西大选落定。[BBC](https://b.test/2)\n" +
				"## 今日关注\n- 第 2 条：拉美最大经济体。\n- 第 1 条：出海要按新办法。\n## 追踪\n1. **eino v0.9**：发布了。\n## 需要你处理\n- **BBC 中文**连续抓取失败：日志在 `~/feeds/bbc.log`，换源或暂停。",
			want: "卢拉连任\n对外投资新办法\nBBC 中文连续抓取失败：日志在 ~/feeds/bbc.log，换源或暂停。",
		},
		"no news: the first line of the first sections": {
			body: "## 今天\n- 10:00 和房东签合同\n- 交电费\n## 记下的事\n你说下周去杭州。\n## 追踪\n1. **[Go 1.27 发布](https://go.test/1)**\n## 接下来\n- 周五交报告",
			want: "10:00 和房东签合同\n你说下周去杭州。\nGo 1.27 发布",
		},
		"a closing line without sections": {body: "早安简报已写好并推送。", want: ""},
	} {
		if got := briefingPush(tc.body); got != tc.want {
			t.Errorf("%s: push = %q, want %q", name, got, tc.want)
		}
	}
}

func TestPickBriefingStoriesCountsLinesItCannotMatch(t *testing.T) {
	stories := []domain.NewsStory{
		story(1, "国际", "停火谈判", 5, time.Time{}, "", domain.WatchItem{WatchID: 2, URL: "https://bbc.test/a"}),
		story(2, "国际", "央行加息", 4, time.Time{}, "", domain.WatchItem{WatchID: 3, URL: "https://ft.test/b"}),
	}
	body := strings.Join([]string{
		"今天没有开场白。",
		"## 国际",
		"1. **停火谈判**：开始了。[BBC](https://bbc.test/a)",
		"2. **停火谈判后续**：同一件事的另一条。[BBC](https://bbc.test/a)",
		"3. **编造的事**：链接不是候选。[某站](https://other.test/x)",
		"4. 没有链接的一行",
		"5. 央行加息，没有粗体标题 [FT](<https://ft.test/b/>)",
		"   · 不是编号行 [BBC](https://bbc.test/a)",
		"## 今日关注",
		"- 第 2 条：指向重复的那一行。",
		"- 第 9 条：没有这一条。",
		"- 不按格式写的关注",
	}, "\n")
	picks, unmatched := pickBriefingStories(body, []string{"国际"}, stories)
	want := []domain.BriefingStory{
		{StoryID: 1, Section: "国际", Title: "停火谈判", Summary: "开始了。", URL: "https://bbc.test/a", Focus: true, Sources: []int64{2}},
		{StoryID: 2, Section: "国际", Title: "央行加息，没有粗体标题", URL: "https://ft.test/b/", Sources: []int64{3}},
	}
	if !reflect.DeepEqual(picks, want) || unmatched != 3 {
		t.Fatalf("picks = %+v, unmatched %d", picks, unmatched)
	}
	if picks, unmatched := pickBriefingStories(body, nil, stories); len(picks) != 0 || unmatched != 2 {
		t.Fatalf("without news sections: picks %+v, unmatched %d", picks, unmatched)
	}
}

// A briefing drops BBC's tracking query from its links, and the entries of
// an issue share the issue page's address; the line's title tells them apart.
func TestPickBriefingStoriesMatchesLinksTheWayBriefingsWriteThem(t *testing.T) {
	issue := "https://daily.test/2026-10-03"
	stories := []domain.NewsStory{
		story(1, "国际", "台湾外交部漏洞", 4, time.Time{}, "", domain.WatchItem{WatchID: 2, Title: "外交部网站漏洞", URL: "https://bbc.test/a/trad?at_medium=RSS&at_campaign=rss"}),
		story(2, "AI", "DeepSeek 开源推理框架", 5, time.Time{}, "", domain.WatchItem{WatchID: 4, Title: "DeepSeek 开源推理框架", URL: issue}),
		story(3, "AI", "谷歌开源 TorchTPU", 4, time.Time{}, "", domain.WatchItem{WatchID: 4, Title: "谷歌开源 TorchTPU", URL: issue}),
		story(4, "AI", "Anthropic 发布新模型", 4, time.Time{}, "", domain.WatchItem{WatchID: 4, Title: "Anthropic 发布新模型", URL: issue}),
	}
	body := strings.Join([]string{
		"## 国际",
		"1. **外交部网站漏洞**：泄露了签证资料。[BBC中文](https://bbc.test/a/trad)",
		"## AI",
		"2. **谷歌开源 TorchTPU**：PyTorch 直接上 TPU。[日报](" + issue + "#2)",
		"3. **DeepSeek 开源推理框架**：吞吐翻倍。[日报](" + issue + ")",
		"4. **Anthropic 发布新模型**：上下文更长。[日报](" + issue + "/)",
		"5. **BBC 别的报道**：查询不同就不是同一条。[BBC中文](https://bbc.test/a/trad?id=2)",
	}, "\n")
	picks, unmatched := pickBriefingStories(body, []string{"国际", "AI"}, stories)
	var got []int64
	for _, p := range picks {
		got = append(got, p.StoryID)
	}
	if !slices.Equal(got, []int64{1, 3, 2, 4}) || unmatched != 1 {
		t.Fatalf("picked %v, unmatched %d", got, unmatched)
	}
}
