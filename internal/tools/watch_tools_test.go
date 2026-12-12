package tools

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	einotool "github.com/cloudwego/eino/components/tool"

	"github.com/ycvk/acorn/internal/core"
	"github.com/ycvk/acorn/internal/oak/domain"
	"github.com/ycvk/acorn/internal/oak/settings"
	"github.com/ycvk/acorn/internal/oak/watch"
	"github.com/ycvk/acorn/internal/skills"
	"github.com/ycvk/acorn/internal/webaccess"
)

// toolFeedDiscoverer returns a fixed discovery and records the pages asked.
type toolFeedDiscoverer struct {
	found webaccess.FeedDiscovery
	pages []string
}

func (d *toolFeedDiscoverer) DiscoverFeeds(_ context.Context, page string) (webaccess.FeedDiscovery, error) {
	d.pages = append(d.pages, page)
	return d.found, nil
}

// toolNewsSearcher returns fixed stories and records the queries.
type toolNewsSearcher struct {
	stories []domain.NewsStory
	queries []domain.NewsQuery
}

func (s *toolNewsSearcher) SearchNewsStories(_ context.Context, query domain.NewsQuery) ([]domain.NewsStory, error) {
	s.queries = append(s.queries, query)
	return s.stories, nil
}

// toolWatchStore keeps watches, pending items and news sections in memory.
type toolWatchStore struct {
	domain.WatchStore
	watches  []domain.Watch
	pending  []domain.WatchItem
	sections []domain.NewsSection
}

func (s *toolWatchStore) ListNewsSections(context.Context) ([]domain.NewsSection, error) {
	return slices.Clone(s.sections), nil
}

func (s *toolWatchStore) SaveNewsSection(_ context.Context, section domain.NewsSection) (domain.NewsSection, error) {
	for i := range s.sections {
		if s.sections[i].Name == section.Name {
			s.sections[i] = section
			return section, nil
		}
	}
	s.sections = append(s.sections, section)
	return section, nil
}

func (s *toolWatchStore) RenameNewsSection(_ context.Context, from, to string, _ time.Time) error {
	for i := range s.sections {
		if s.sections[i].Name == from {
			s.sections[i].Name = to
			for j := range s.watches {
				if s.watches[j].Section == from {
					s.watches[j].Section = to
				}
			}
			return nil
		}
	}
	return fmt.Errorf("%w: %q", domain.ErrNewsSectionNotFound, from)
}

func (s *toolWatchStore) DeleteNewsSection(_ context.Context, name string) error {
	for _, w := range s.watches {
		if w.Section == name {
			return fmt.Errorf("%w: %q has %s", domain.ErrNewsSectionInUse, name, w.Name)
		}
	}
	s.sections = slices.DeleteFunc(s.sections, func(section domain.NewsSection) bool { return section.Name == name })
	return nil
}

func (s *toolWatchStore) AddWatch(_ context.Context, w domain.Watch) (domain.Watch, error) {
	w.ID = int64(len(s.watches) + 1)
	s.watches = append(s.watches, w)
	return w, nil
}

func (s *toolWatchStore) LoadWatch(_ context.Context, id int64) (*domain.Watch, error) {
	if id < 1 || int(id) > len(s.watches) {
		return nil, fmt.Errorf("%w: %d", domain.ErrWatchNotFound, id)
	}
	w := s.watches[id-1]
	return &w, nil
}

func (s *toolWatchStore) UpdateWatch(_ context.Context, w domain.Watch) error {
	s.watches[w.ID-1] = w
	return nil
}

func (s *toolWatchStore) ListWatches(context.Context) ([]domain.Watch, error) {
	return s.watches, nil
}

func (s *toolWatchStore) ListWatchItems(context.Context, domain.WatchItemStatus, int) ([]domain.WatchItem, error) {
	return s.pending, nil
}

// fakeWatchChecker validates everything but "bad" targets and fetches fixed items.
type fakeWatchChecker struct {
	store    *toolWatchStore
	fetchErr error
	fetched  []domain.Watch
}

func (c *fakeWatchChecker) Validate(kind domain.WatchKind, target, _ string) error {
	if strings.Contains(target, "bad") || kind == "email" {
		return errors.New("unavailable source")
	}
	return nil
}

func (c *fakeWatchChecker) Fetch(_ context.Context, w domain.Watch) (watch.Fetched, error) {
	c.fetched = append(c.fetched, w)
	if c.fetchErr != nil {
		return watch.Fetched{}, c.fetchErr
	}
	if w.Kind == domain.WatchWeb {
		return watch.Fetched{Snapshot: "¥2,999"}, nil
	}
	return watch.Fetched{Items: []domain.WatchItem{{Title: "a"}, {Title: "b"}, {Title: "c"}, {Title: "d"}}}, nil
}

// Apply writes only the check fields, as the real checker does.
func (c *fakeWatchChecker) Apply(_ context.Context, w domain.Watch, f watch.Fetched) (watch.Result, error) {
	stored := &c.store.watches[w.ID-1]
	stored.LastCheckedAt, stored.NextCheckAt = watchToolNow, watchToolNow.Add(w.Interval)
	stored.Snapshot = f.Snapshot
	return watch.Result{Watch: *stored, Baseline: len(f.Items)}, nil
}

var watchToolNow = time.Date(2026, 10, 3, 1, 0, 0, 0, time.UTC)

func newWatchToolsForTest(t *testing.T) (*toolWatchStore, *fakeWatchChecker, map[string]einotool.BaseTool) {
	t.Helper()
	store := &toolWatchStore{}
	checker := &fakeWatchChecker{store: store}
	loc, err := time.LoadLocation("Asia/Shanghai")
	if err != nil {
		t.Fatal(err)
	}
	triggers := triggersFake{{Trigger: skills.Trigger{Name: "zhihu"}, Skill: "hot-lists"}}
	deps := WatchToolDeps{Store: store, News: &toolNewsSearcher{}, Triggers: triggers, Checker: checker, Context: fixedArtifactContext{runID: "run_1", sessionID: "thread_7", callID: "call_1"}, Clock: func() time.Time { return watchToolNow }, Settings: settings.Fixed(core.Settings{Location: loc})}
	tools := map[string]einotool.BaseTool{}
	for name, build := range map[string]func(WatchToolDeps) (einotool.BaseTool, error){
		"watch_create": buildWatchCreateTool, "watch_update": buildWatchUpdateTool, "watch_list": buildWatchListTool,
		"news_sections": buildNewsSectionsTool, "news_source": buildNewsSourceTool,
	} {
		tool, err := build(deps)
		if err != nil {
			t.Fatal(err)
		}
		tools[name] = tool
	}
	return store, checker, tools
}

func TestWatchCreateTakesABaseline(t *testing.T) {
	store, _, tools := newWatchToolsForTest(t)
	out, err := runPresenceTool(t, tools["watch_create"], `{"name":"Go releases","kind":"github","target":"golang/go"}`)
	if err != nil {
		t.Fatalf("create: %v", err)
	}
	w := store.watches[0]
	if w.Selector != "releases" || w.Mode != domain.WatchModeDigest || w.Interval != time.Hour || w.SessionID != "thread_7" || w.Status != domain.WatchActive {
		t.Fatalf("watch = %+v", w)
	}
	for _, want := range []string{`"baseline_items":4`, `"sample":["a","b","c"]`, `"next_check":"2026-10-03 Sat 10:00"`} {
		if !strings.Contains(out, want) {
			t.Fatalf("output lacks %s: %s", want, out)
		}
	}
	out, err = runPresenceTool(t, tools["watch_create"], `{"name":"phone","kind":"web","target":"https://shop.test/p","selector":".price","mode":"immediate","every":"30m"}`)
	if err != nil || !strings.Contains(out, `"sample":["¥2,999"]`) || store.watches[1].Mode != domain.WatchModeImmediate || store.watches[1].Interval != 30*time.Minute {
		t.Fatalf("web create = %s, %v (%+v)", out, err, store.watches[1])
	}
}

func TestWatchCreateRejects(t *testing.T) {
	store, checker, tools := newWatchToolsForTest(t)
	for name, args := range map[string]string{
		"unavailable kind": `{"name":"x","kind":"email","target":"me"}`,
		"bad target":       `{"name":"x","kind":"rss","target":"https://bad.test"}`,
		"short interval":   `{"name":"x","kind":"rss","target":"https://ok.test","every":"5m"}`,
		"bad mode":         `{"name":"x","kind":"rss","target":"https://ok.test","mode":"loud"}`,
		"no name":          `{"kind":"rss","target":"https://ok.test"}`,
	} {
		if _, err := runPresenceTool(t, tools["watch_create"], args); err == nil {
			t.Errorf("%s: expected an error", name)
		}
	}
	checker.fetchErr = errors.New("HTTP 403")
	if _, err := runPresenceTool(t, tools["watch_create"], `{"name":"x","kind":"rss","target":"https://ok.test"}`); err == nil || !strings.Contains(err.Error(), "was not created: HTTP 403") {
		t.Fatalf("failed first check err = %v", err)
	}
	if len(store.watches) != 0 {
		t.Fatalf("rejected watches were stored: %+v", store.watches)
	}
}

func TestWatchUpdateAndList(t *testing.T) {
	store, checker, tools := newWatchToolsForTest(t)
	if _, err := runPresenceTool(t, tools["watch_create"], `{"name":"phone","kind":"web","target":"https://shop.test/p","selector":".price"}`); err != nil {
		t.Fatal(err)
	}
	if _, err := runPresenceTool(t, tools["watch_update"], `{"id":1,"status":"paused","every":"2h","mode":"immediate"}`); err != nil {
		t.Fatalf("pause: %v", err)
	}
	if w := store.watches[0]; w.Status != domain.WatchPaused || w.Interval != 2*time.Hour || w.Mode != domain.WatchModeImmediate {
		t.Fatalf("paused = %+v", w)
	}
	store.watches[0].Failures, store.watches[0].LastError = 3, "HTTP 500"
	if _, err := runPresenceTool(t, tools["watch_update"], `{"id":1,"status":"active"}`); err != nil {
		t.Fatal(err)
	}
	if w := store.watches[0]; w.Status != domain.WatchActive || w.Failures != 0 || !w.NextCheckAt.Equal(watchToolNow) {
		t.Fatalf("resumed = %+v", w)
	}
	if _, err := runPresenceTool(t, tools["watch_update"], `{"id":1,"selector":".sale-price"}`); err != nil {
		t.Fatal(err)
	}
	if last := checker.fetched[len(checker.fetched)-1]; last.Selector != ".sale-price" || !store.watches[0].LastCheckedAt.Equal(watchToolNow) {
		t.Fatalf("selector change must re-baseline: %+v", last)
	}
	if _, err := runPresenceTool(t, tools["watch_update"], `{"id":9,"name":"x"}`); !errors.Is(err, domain.ErrWatchNotFound) {
		t.Fatalf("missing watch err = %v", err)
	}

	store.pending = []domain.WatchItem{{WatchID: 1}, {WatchID: 1}}
	out, err := runPresenceTool(t, tools["watch_list"], `{}`)
	if err != nil || !strings.Contains(out, `"pending_for_briefing":2`) || !strings.Contains(out, `"selector":".sale-price"`) {
		t.Fatalf("list = %s, %v", out, err)
	}
}

func TestNewsSectionsAndNewsSources(t *testing.T) {
	store, _, tools := newWatchToolsForTest(t)
	if _, err := runPresenceTool(t, tools["watch_create"], `{"name":"中新网要闻","kind":"rss","target":"https://n.test/importnews.xml","mode":"news"}`); err == nil || !strings.Contains(err.Error(), "needs a section") {
		t.Fatalf("news without a section err = %v", err)
	}
	if _, err := runPresenceTool(t, tools["news_sections"], `{"action":"set","name":"国内要闻","preference":"1. 政策与民生"}`); err != nil {
		t.Fatal(err)
	}
	if _, err := runPresenceTool(t, tools["news_sections"], `{"action":"set","name":"AI"}`); err != nil {
		t.Fatal(err)
	}
	if got := store.sections; len(got) != 2 || got[0].Position != 1 || got[1].Position != 2 || got[0].Preference != "1. 政策与民生" {
		t.Fatalf("sections = %+v", got)
	}
	if _, err := runPresenceTool(t, tools["watch_create"], `{"name":"AI225","kind":"rss","target":"https://ai225.test/rss.xml","mode":"news","section":"AI","issue":true}`); err != nil {
		t.Fatal(err)
	}
	if w := store.watches[0]; w.Mode != domain.WatchModeNews || w.Section != "AI" || !w.Issue {
		t.Fatalf("news source = %+v", w)
	}
	if _, err := runPresenceTool(t, tools["watch_create"], `{"name":"x","kind":"rss","target":"https://x.test","section":"AI"}`); err == nil {
		t.Fatal("a digest watch takes no section")
	}

	out, err := runPresenceTool(t, tools["news_sections"], `{"action":"set","name":"AI","rename":"AI 与科技前沿","preference":"1. 模型与 agent\n2. 开发工具"}`)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{`"name":"AI 与科技前沿"`, `"preference":"1. 模型与 agent\n2. 开发工具"`, `"name":"AI225"`, `"issue":true`} {
		if !strings.Contains(out, want) {
			t.Fatalf("output lacks %s: %s", want, out)
		}
	}
	if store.watches[0].Section != "AI 与科技前沿" {
		t.Fatalf("the source did not move with the rename: %+v", store.watches[0])
	}
	if _, err := runPresenceTool(t, tools["news_sections"], `{"action":"remove","name":"AI 与科技前沿"}`); !errors.Is(err, domain.ErrNewsSectionInUse) {
		t.Fatalf("remove in use err = %v", err)
	}
	if _, err := runPresenceTool(t, tools["news_sections"], `{"action":"set","name":"体育","rename":"运动"}`); !errors.Is(err, domain.ErrNewsSectionNotFound) {
		t.Fatalf("rename missing err = %v", err)
	}

	if _, err := runPresenceTool(t, tools["watch_update"], `{"id":1,"mode":"digest"}`); err != nil {
		t.Fatal(err)
	}
	if w := store.watches[0]; w.Mode != domain.WatchModeDigest || w.Section != "" || w.Issue {
		t.Fatalf("a digest watch keeps no section: %+v", w)
	}
	if _, err := runPresenceTool(t, tools["watch_update"], `{"id":1,"section":"国内要闻"}`); err == nil {
		t.Fatal("a digest watch cannot take a section")
	}
	if _, err := runPresenceTool(t, tools["watch_update"], `{"id":1,"mode":"news","section":"国内要闻","issue":false}`); err != nil {
		t.Fatal(err)
	}
	if w := store.watches[0]; w.Mode != domain.WatchModeNews || w.Section != "国内要闻" || w.Issue {
		t.Fatalf("back to news = %+v", w)
	}
	if _, err := runPresenceTool(t, tools["news_sections"], `{"action":"remove","name":"AI 与科技前沿"}`); err != nil {
		t.Fatalf("remove an empty section: %v", err)
	}
	if _, err := runPresenceTool(t, tools["news_sections"], `{"action":"drop"}`); err == nil {
		t.Fatal("an unknown action must fail")
	}
}

func TestNewsSearchListsStoriesWithTheirItems(t *testing.T) {
	loc, err := time.LoadLocation("Asia/Shanghai")
	if err != nil {
		t.Fatal(err)
	}
	searcher := &toolNewsSearcher{stories: []domain.NewsStory{{
		Title: "停火谈判", Section: "国际", Score: 5, Summary: "双方在开罗谈判。", Development: "进入第二轮。",
		FirstSeen: watchToolNow.Add(-48 * time.Hour), UpdatedAt: watchToolNow.Add(-time.Hour),
		Items: []domain.NewsStoryItem{
			{WatchItem: domain.WatchItem{Title: "停火谈判进入第二轮", URL: "https://bbc.test/1", SeenAt: watchToolNow.Add(-2 * time.Hour)}, Source: "BBC", Score: 5},
		},
	}}}
	store := &toolWatchStore{sections: []domain.NewsSection{{Name: "国际"}, {Name: "AI"}}}
	tool, err := buildNewsSearchTool(WatchToolDeps{Store: store, News: searcher, Clock: func() time.Time { return watchToolNow }, Settings: settings.Fixed(core.Settings{Location: loc})})
	if err != nil {
		t.Fatal(err)
	}
	out, err := runPresenceTool(t, tool, `{"query":"停火","section":"国际"}`)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{`"title":"停火谈判"`, `"development":"进入第二轮。"`, `"first_seen":"2026-10-01 Thu 09:00"`, `"source":"BBC"`, `"url":"https://bbc.test/1"`, `"published":"2026-10-03 Sat 07:00"`} {
		if !strings.Contains(out, want) {
			t.Fatalf("news_search output lacks %s: %s", want, out)
		}
	}
	if q := searcher.queries[0]; q.Text != "停火" || q.Section != "国际" || q.Limit != 10 || !q.Since.Equal(watchToolNow.Add(-72*time.Hour)) {
		t.Fatalf("query = %+v", q)
	}
	if _, err := runPresenceTool(t, tool, `{"days":14,"limit":30}`); err != nil || !searcher.queries[1].Since.Equal(watchToolNow.Add(-14*24*time.Hour)) || searcher.queries[1].Section != "" {
		t.Fatalf("widest search: %v %+v", err, searcher.queries[1])
	}
	for input, want := range map[string]string{
		`{"section":"体育"}`: "the sections are 国际, AI",
		`{"days":15}`:      "days 15 must be from 1 to 14",
		`{"limit":31}`:     "limit 31 must be from 1 to 30",
	} {
		if _, err := runPresenceTool(t, tool, input); err == nil || !strings.Contains(err.Error(), want) {
			t.Fatalf("%s err = %v", input, err)
		}
	}
	if len(searcher.queries) != 2 {
		t.Fatalf("rejected searches reached the store: %+v", searcher.queries)
	}
}

func TestFeedDiscoverListsTheFeedsFound(t *testing.T) {
	loc, err := time.LoadLocation("Asia/Shanghai")
	if err != nil {
		t.Fatal(err)
	}
	discoverer := &toolFeedDiscoverer{found: webaccess.FeedDiscovery{Tried: 9, Feeds: []webaccess.DiscoveredFeed{
		{URL: "https://blog.test/feed", FoundBy: "link", Title: "Blog", Entries: 20, PerDay: 2.346, Latest: watchToolNow, Samples: []string{"a", "b"}},
		{URL: "https://blog.test/old.xml", FoundBy: "path", Entries: 128, PerDay: 0.0291},
	}}}
	tool, err := buildFeedDiscoverTool(WatchToolDeps{Feeds: discoverer, Settings: settings.Fixed(core.Settings{Location: loc})})
	if err != nil {
		t.Fatal(err)
	}
	out, err := runPresenceTool(t, tool, `{"url":" https://blog.test/ "}`)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{`"url":"https://blog.test/feed","found_by":"link","title":"Blog","entries":20,"per_day":2.35,"latest":"2026-10-03 Sat 09:00","samples":["a","b"]`, `"entries":128,"per_day":0.03`, `"tried":9`} {
		if !strings.Contains(out, want) {
			t.Fatalf("feed_discover output lacks %s: %s", want, out)
		}
	}
	if strings.Contains(out, "note") || discoverer.pages[0] != "https://blog.test/" {
		t.Fatalf("output %s, pages %v", out, discoverer.pages)
	}
	discoverer.found = webaccess.FeedDiscovery{Tried: 12}
	if out, err := runPresenceTool(t, tool, `{"url":"https://nofeed.test"}`); err != nil || !strings.Contains(out, `"feeds":[]`) || strings.Contains(out, "RSSHub") || !strings.Contains(out, "skill package trigger") {
		t.Fatalf("no feed without RSSHub: %s, %v", out, err)
	}
	if _, err := runPresenceTool(t, tool, `{"url":"rsshub:/zhihu/hot"}`); err == nil || !strings.Contains(err.Error(), "watch.rsshub_base_url is not set") {
		t.Fatalf("a route without RSSHub err = %v", err)
	}

	tool, err = buildFeedDiscoverTool(WatchToolDeps{Feeds: discoverer, RSSHub: "http://127.0.0.1:1200/", Settings: settings.Fixed(core.Settings{Location: loc})})
	if err != nil {
		t.Fatal(err)
	}
	if out, err := runPresenceTool(t, tool, `{"url":"https://nofeed.test"}`); err != nil || !strings.Contains(out, "check rsshub:/route with feed_discover") {
		t.Fatalf("no feed with RSSHub: %s, %v", out, err)
	}
	discoverer.found = webaccess.FeedDiscovery{Tried: 1, Feeds: []webaccess.DiscoveredFeed{{URL: "http://127.0.0.1:1200/zhihu/hot", FoundBy: "page", Entries: 30}}}
	out, err = runPresenceTool(t, tool, `{"url":"rsshub:/zhihu/hot"}`)
	if err != nil || !strings.Contains(out, `"url":"rsshub:/zhihu/hot","found_by":"page"`) || discoverer.pages[len(discoverer.pages)-1] != "http://127.0.0.1:1200/zhihu/hot" {
		t.Fatalf("route = %s, %v, pages %v", out, err, discoverer.pages)
	}
}

func TestWatchCreateFollowsATriggerWithoutFetching(t *testing.T) {
	store, checker, tools := newWatchToolsForTest(t)
	store.sections = []domain.NewsSection{{Name: "热榜"}}
	out, err := runPresenceTool(t, tools["watch_create"], `{"name":"知乎热榜","kind":"trigger","target":"hot-lists/zhihu","mode":"news","section":"热榜"}`)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, `"kind":"trigger"`) || !strings.Contains(out, `"baseline_items":0`) || !strings.Contains(out, "next output is the baseline") {
		t.Fatalf("output = %s", out)
	}
	if len(checker.fetched) != 0 || len(store.watches) != 1 || !store.watches[0].LastCheckedAt.IsZero() {
		t.Fatalf("fetched %v, watches %+v", checker.fetched, store.watches)
	}
	for input, want := range map[string]string{
		`{"name":"x","kind":"trigger","target":"hot-lists/weibo","mode":"news","section":"热榜"}`:              `"hot-lists/weibo" is not a trigger of a skill in use; the triggers are hot-lists/zhihu`,
		`{"name":"x","kind":"trigger","target":"hot-lists/zhihu"}`:                                           "a trigger source is a news source",
		`{"name":"x","kind":"trigger","target":"hot-lists/zhihu","mode":"news","section":"热榜","issue":true}`: "a trigger source is a news source",
	} {
		if _, err := runPresenceTool(t, tools["watch_create"], input); err == nil || !strings.Contains(err.Error(), want) {
			t.Fatalf("%s err = %v", input, err)
		}
	}
}

func TestNewsSourcesStartOnTrialAndStopOnlyThroughNewsSource(t *testing.T) {
	store, _, tools := newWatchToolsForTest(t)
	store.sections = []domain.NewsSection{{Name: "国际"}}
	run := func(tool, input string) (string, error) { return runPresenceTool(t, tools[tool], input) }
	out, err := run("watch_create", `{"name":"BBC","kind":"rss","target":"https://bbc.test/feed","mode":"news","section":"国际"}`)
	if err != nil || !strings.Contains(out, `"trial":true`) || !strings.Contains(out, "starts on trial") {
		t.Fatalf("create = %s, %v", out, err)
	}
	if _, err := run("watch_update", `{"id":1,"status":"paused"}`); err != nil {
		t.Fatalf("pausing a trial source: %v", err)
	}
	if _, err := run("news_source", `{"action":"promote","id":1}`); err == nil || !strings.Contains(err.Error(), "reason is required") {
		t.Fatalf("promote without reason err = %v", err)
	}
	out, err = run("news_source", `{"action":"promote","id":1,"reason":"一周 40 条，5 条独家"}`)
	if err != nil || strings.Contains(out, `"trial"`) || !strings.Contains(out, `"status":"active"`) {
		t.Fatalf("promote = %s, %v", out, err)
	}
	for _, input := range []string{`{"id":1,"status":"paused"}`, `{"id":1,"mode":"digest"}`} {
		if _, err := run("watch_update", input); err == nil || !strings.Contains(err.Error(), "use news_source stop") {
			t.Fatalf("watch_update %s err = %v", input, err)
		}
	}
	if _, err := run("watch_update", `{"id":1,"every":"2h"}`); err != nil {
		t.Fatalf("other changes stay open: %v", err)
	}
	if out, err := run("news_source", `{"action":"stop","id":1,"reason":"一周只被引用一次"}`); err != nil || !strings.Contains(out, `"status":"paused"`) {
		t.Fatalf("stop = %s, %v", out, err)
	}
	for input, want := range map[string]string{
		`{"action":"stop","id":1,"reason":"x"}`:    "is not in the briefing",
		`{"action":"promote","id":1,"reason":"x"}`: "is not on trial",
		`{"action":"drop","id":1,"reason":"x"}`:    "must be promote or stop",
	} {
		if _, err := run("news_source", input); err == nil || !strings.Contains(err.Error(), want) {
			t.Fatalf("news_source %s err = %v", input, err)
		}
	}
	if _, err := run("watch_create", `{"name":"blog","kind":"rss","target":"https://blog.test/feed"}`); err != nil {
		t.Fatal(err)
	}
	if out, err := run("news_source", `{"action":"promote","id":2,"reason":"x"}`); err == nil || !strings.Contains(err.Error(), "not a news source") {
		t.Fatalf("promoting a digest watch = %s, %v", out, err)
	}
	if out, err := run("watch_update", `{"id":2,"mode":"news","section":"国际"}`); err != nil || !strings.Contains(out, `"trial":true`) {
		t.Fatalf("a watch switched to news = %s, %v", out, err)
	}
}

func TestNewsSourceApprovalSaysWhatTheOwnerDecides(t *testing.T) {
	store := &toolWatchStore{watches: []domain.Watch{{ID: 1, Name: "知乎热榜", Kind: domain.WatchRSS, Mode: domain.WatchModeNews, Section: "热榜", Trial: true}}}
	describe := ApprovalDescriber{News: store}
	ctx := context.Background()
	for args, want := range map[string]string{
		`{"action":"promote","id":1,"reason":"一周 70 条，3 条 4 分以上"}`: "把新闻源「知乎热榜」（板块：热榜）转正，从下一份早安卡起采用它。理由：一周 70 条，3 条 4 分以上",
		`{"action":"stop","id":1,"reason":"一周只被引用一次"}`:             "停用新闻源「知乎热榜」（板块：热榜），早安卡不再采用它。理由：一周只被引用一次",
		`{"action":"drop","id":1,"reason":"x"}`:                    "对新闻源「知乎热榜」（板块：热榜）的动作 \"drop\" 既不是 promote 也不是 stop，这次调用会失败。理由：x",
		`{"action":"promote","id":7,"reason":"x"}`:                 "新闻源 #7 不存在，这次调用会失败。",
	} {
		if got, err := describe.DescribeApproval(ctx, "news_source", args); err != nil || got != want {
			t.Fatalf("%s = %q, %v", args, got, err)
		}
	}
	if _, err := describe.DescribeApproval(ctx, "shell", `{}`); err == nil {
		t.Fatal("a tool the owner does not decide on was described")
	}
}

func TestNewsSectionsApprovalShowsTheChange(t *testing.T) {
	store := &toolWatchStore{sections: []domain.NewsSection{
		{Name: "国际与财经", Position: 2, Preference: "1. 大国关系"},
		{Name: "AI", Position: 3},
	}}
	describe := ApprovalDescriber{News: store}
	ctx := context.Background()
	for args, want := range map[string]string{
		`{"action":"set","name":"国际与财经","preference":"1. 大国关系\n2. 小国央行少报","reason":"两次少报小国央行"}`: "板块「国际与财经」的偏好改为：\n1. 大国关系\n2. 小国央行少报\n原来是：\n1. 大国关系\n理由：两次少报小国央行",
		`{"action":"set","name":"AI","preference":"1. 模型","position":1}`:                        "板块「AI」的偏好改为：\n1. 模型\n原来是：\n（没有偏好）\n板块「AI」的顺序从 3 改为 1。",
		`{"action":"set","name":"AI","rename":"AI 与科技"}`:                                        "把板块「AI」改名为「AI 与科技」。",
		`{"action":"set","name":"AI","preference":""}`:                                          "板块「AI」没有变化。",
		`{"action":"set","name":"体育","preference":"1. 只报决赛"}`:                                   "新增板块「体育」。\n偏好：\n1. 只报决赛",
		`{"action":"remove","name":"AI","reason":"一个月没有反馈"}`:                                    "删除板块「AI」。\n理由：一个月没有反馈",
		`{"action":"remove","name":"体育"}`:                                                       "板块「体育」不存在，这次调用会失败。",
		`{"action":"set"}`:                                                                      "没有给出板块名，这次调用会失败。",
		`{"action":"drop","name":"AI"}`:                                                         "对板块「AI」的动作 \"drop\" 既不是 set 也不是 remove，这次调用会失败。",
	} {
		if got, err := describe.DescribeApproval(ctx, "news_sections", args); err != nil || got != want {
			t.Errorf("%s = %q, %v", args, got, err)
		}
	}
	if _, err := describe.DescribeApproval(ctx, "news_sections", `{`); err == nil {
		t.Fatal("unreadable arguments were described")
	}
}

// A source news_source stopped comes back through watch_update only on
// trial; it re-enters the briefing through news_source promote.
func TestResumingAStoppedNewsSourceRestartsItsTrial(t *testing.T) {
	store, _, tools := newWatchToolsForTest(t)
	store.sections = []domain.NewsSection{{Name: "国际"}}
	run := func(tool, input string) (string, error) { return runPresenceTool(t, tools[tool], input) }
	for _, call := range [][2]string{
		{"watch_create", `{"name":"BBC","kind":"rss","target":"https://bbc.test/feed","mode":"news","section":"国际"}`},
		{"news_source", `{"action":"promote","id":1,"reason":"一周 40 条"}`},
		{"news_source", `{"action":"stop","id":1,"reason":"一周只被引用一次"}`},
	} {
		if _, err := run(call[0], call[1]); err != nil {
			t.Fatalf("%s %s: %v", call[0], call[1], err)
		}
	}
	out, err := run("watch_update", `{"id":1,"status":"active"}`)
	if err != nil || !strings.Contains(out, `"status":"active"`) || !strings.Contains(out, `"trial":true`) {
		t.Fatalf("resume = %s, %v; want an active source on trial", out, err)
	}
	if out, err := run("news_source", `{"action":"promote","id":1,"reason":"又有独家了"}`); err != nil || strings.Contains(out, `"trial"`) {
		t.Fatalf("promote after resume = %s, %v", out, err)
	}
}
