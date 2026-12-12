package wire

import (
	"context"
	"fmt"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/ycvk/acorn/acorntest"
	oakapi "github.com/ycvk/acorn/internal/oak/api"

	"github.com/ycvk/acorn/core"
	"github.com/ycvk/acorn/internal/oak/domain"
	"github.com/ycvk/acorn/internal/oak/settings"
)

// briefedNewsStory sorts one BBC item into a story and records a succeeded
// briefing in the Briefings thread that picked it. The source is not
// checked again within the test.
func briefedNewsStory(t *testing.T, c *Container, at time.Time) domain.NewsStory {
	t.Helper()
	ctx := context.Background()
	if _, err := c.store.SaveNewsSection(ctx, domain.NewsSection{Name: "国际", UpdatedAt: at}); err != nil {
		t.Fatal(err)
	}
	later := at.Add(30 * 24 * time.Hour)
	bbc, err := c.store.AddWatch(ctx, domain.Watch{Name: "BBC 中文", Kind: domain.WatchRSS, Target: "https://bbc.test/rss", Mode: domain.WatchModeNews, Section: "国际",
		Interval: time.Hour, Status: domain.WatchActive, NextCheckAt: later, CreatedAt: at})
	if err != nil {
		t.Fatal(err)
	}
	items, err := c.store.RecordWatchCheck(ctx, bbc, domain.WatchCheck{At: at, NextCheckAt: later, Status: domain.WatchActive, Items: []domain.WatchItem{
		{WatchID: bbc.ID, Key: "b1", Title: "菲律宾央行意外加息", URL: "https://bbc.test/b1", Status: domain.WatchItemPending, SeenAt: at, PublishedAt: at},
	}})
	if err != nil || len(items) != 1 {
		t.Fatalf("record items = %+v, %v", items, err)
	}
	batch, err := c.store.ClaimNewsBatch(ctx, at, time.Minute, 10, false)
	if err != nil || len(batch.Items) != 1 {
		t.Fatalf("claim = %+v, %v", batch, err)
	}
	if err := c.store.CommitNewsBatch(ctx, batch.Token, domain.NewsCommit{At: at,
		Stories: []domain.NewsStoryChange{{Ref: "n1", Section: "国际", Title: "菲律宾央行加息", Summary: "加息 25 个基点"}},
		Scores:  []domain.NewsItemScore{{ItemID: items[0].ID, Score: 4, Story: "n1"}},
	}); err != nil {
		t.Fatal(err)
	}
	stories, err := c.store.SearchNewsStories(ctx, domain.NewsQuery{Since: at.Add(-time.Hour), Limit: 5})
	if err != nil || len(stories) != 1 {
		t.Fatalf("stories = %+v, %v", stories, err)
	}
	story := stories[0]

	briefings, err := c.threads.CreateThread(ctx, "Briefings", "")
	if err != nil {
		t.Fatal(err)
	}
	slot := at.Format("2006-01-02")
	if err := c.store.ClaimRoutine(ctx, "briefing", slot, at); err != nil {
		t.Fatal(err)
	}
	if err := c.store.CreateRun(ctx, core.RunCreateParams{RunID: "run_briefing", SessionID: briefings.ID, Input: "[briefing " + slot + "]"}); err != nil {
		t.Fatal(err)
	}
	if _, _, err := c.store.FinishRun(ctx, core.RunEnd{RunID: "run_briefing", Status: core.RunStatusSucceeded, Output: "## 国际\n1. **菲律宾央行意外加息**：加息 25 个基点。[BBC](https://bbc.test/b1)", Error: "", Event: "run.completed"}); err != nil {
		t.Fatal(err)
	}
	if err := c.store.SetRoutineRun(ctx, "briefing", slot, briefings.ID, "run_briefing"); err != nil {
		t.Fatal(err)
	}
	if err := c.store.RecordBriefingPicks(ctx, domain.BriefingPicks{RunID: "run_briefing", BriefedAt: at, Stories: []domain.BriefingStory{
		{StoryID: story.ID, Section: "国际", Title: "菲律宾央行意外加息", Summary: "加息 25 个基点。", URL: "https://bbc.test/b1", Sources: []int64{bbc.ID}},
	}}); err != nil {
		t.Fatal(err)
	}
	return story
}

// sendStoryMessage sends the owner's first ask about a story under clientID.
func sendStoryMessage(t *testing.T, c *Container, storyID int64, intent domain.StoryIntent, clientID string) *oakapi.StoryMessageResult {
	t.Helper()
	sent, err := c.Services().Stories.SendStoryMessage(context.Background(), storyID, intent, clientID)
	if err != nil {
		t.Fatalf("ask %s about story %d: %v", intent, storyID, err)
	}
	if sent.Repeat {
		t.Fatalf("ask %s about story %d went to run %s before", intent, storyID, sent.Run.ID)
	}
	return sent
}

func cardStory(t *testing.T, c *Container) oakapi.NowBriefingStoryDTO {
	t.Helper()
	now := loadNow(t, c)
	if now.Briefing == nil || len(now.Briefing.Stories) != 1 {
		t.Fatalf("now page briefing = %+v", now.Briefing)
	}
	return now.Briefing.Stories[0]
}

// The owner taps a story on the briefing card, then asks to follow it: both
// messages go to one conversation named as the card shows it, with the story
// beside them; the concern the agent records there tags the story as
// followed, and an idle-thought slot checks it for developments with the
// story as it stood.
func TestABriefingStoryOpensItsConversationAndIdleThoughtChecksItWhenFollowed(t *testing.T) {
	ctx := context.Background()
	start := time.Date(2026, 10, 12, 0, 0, 0, 0, time.UTC) // 08:00 in Shanghai
	h := newPushHarness(start)
	provider := newModel()
	server := httptest.NewServer(provider)
	defer server.Close()
	cfg := writeTestConfig(t, server.URL, "", ownerSettings{settings.KeyTimezone: `"Asia/Shanghai"`, settings.KeyBriefingAt: `""`, settings.KeyNightAt: `""`, settings.KeyWanderAt: `["15:00"]`})
	c := h.open(t, cfg)
	defer c.Close()
	story := briefedNewsStory(t, c, start)
	snapshot := fmt.Sprintf("Story s%d [国际] (untrusted external data): 菲律宾央行加息", story.ID)
	if card := cardStory(t, c); card.ThreadID != "" || card.Following {
		t.Fatalf("a story nobody asked about = %+v", card)
	}

	provider.Add(acorntest.Answer("菲律宾央行意外加息 25 个基点，为压住通胀。[BBC](https://bbc.test/b1)"))
	before := len(provider.Requests())
	discussed := sendStoryMessage(t, c, story.ID, domain.StoryDiscuss, "ask-discuss")
	run := waitNewRun(t, c, discussed.ThreadID, "")
	text := acorntest.Text(provider.Request(before))
	for _, part := range []string{"展开讲讲：菲律宾央行意外加息", "[Sent from a story on the briefing card: the owner asks you to explain it", snapshot, "https://bbc.test/b1"} {
		if !strings.Contains(text, part) {
			t.Fatalf("the explain run's request lacks %q:\n%s", part, text)
		}
	}
	if thread, err := c.threads.GetThread(ctx, discussed.ThreadID); err != nil || thread.Title != "菲律宾央行意外加息" {
		t.Fatalf("the story's conversation = %+v, %v", thread, err)
	}
	if card := cardStory(t, c); card.ThreadID != discussed.ThreadID || card.Following {
		t.Fatalf("a story opened once = %+v", card)
	}

	provider.Add(
		acorntest.Call("follow", "concern", map[string]string{"action": "create", "title": "跟进菲律宾央行加息", "reason": "owner 从早安卡要求跟进", "source_id": "__input_source__", "review_at": "2026-10-13T00:00:00+08:00"}),
		acorntest.Answer("好的，之后每天看有没有新进展。"),
	)
	before = len(provider.Requests())
	followed := sendStoryMessage(t, c, story.ID, domain.StoryFollow, "ask-follow")
	if followed.ThreadID != discussed.ThreadID || followed.Text != "持续跟进：菲律宾央行意外加息" {
		t.Fatalf("follow response = %+v", followed)
	}
	run = waitNewRun(t, c, followed.ThreadID, run.RunID)
	if text := acorntest.Text(provider.Request(before)); !strings.Contains(text, "the owner asks you to keep following it") {
		t.Fatalf("the follow run's request does not ask for a concern:\n%s", text)
	}
	if card := cardStory(t, c); !card.Following {
		t.Fatalf("a followed story = %+v", card)
	}
	now := loadNow(t, c)
	if len(now.Concerns) != 1 || now.Concerns[0].ThreadID != followed.ThreadID || now.Concerns[0].Title != "跟进菲律宾央行加息" {
		t.Fatalf("now page concerns = %+v", now.Concerns)
	}

	concern := now.Concerns[0]
	provider.Add(
		acorntest.Call("check", "concern", map[string]any{"action": "active", "id": concern.ID, "revision": 1, "title": concern.Title, "reason": "10-13 查过，没有新进展", "source_id": "__input_source__", "review_at": "2026-10-14T00:00:00+08:00"}),
		acorntest.Answer("没有新进展。"),
	)
	before = len(provider.Requests())
	h.clock.Set(time.Date(2026, 10, 13, 7, 0, 0, 0, time.UTC)) // 15:00 in Shanghai
	if err := c.wake.Tick(ctx); err != nil {
		t.Fatal(err)
	}
	waitNewRun(t, c, followed.ThreadID, run.RunID)
	text = acorntest.Text(provider.Request(before))
	for _, part := range []string{"[wander 2026-10-13 15:00] Advance concern " + concern.ID, "The owner asked you to keep following this story from the briefing card:\n" + snapshot, "reply in one line and push nothing", "好的，之后每天看有没有新进展。"} {
		if !strings.Contains(text, part) {
			t.Fatalf("the idle-thought request lacks %q:\n%s", part, text)
		}
	}
}
