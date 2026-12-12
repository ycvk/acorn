package wire

import (
	"context"
	"fmt"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/ycvk/acorn/acorntest"
	"github.com/ycvk/acorn/core"
	"github.com/ycvk/acorn/internal/oak/domain"
	"github.com/ycvk/acorn/internal/oak/settings"
)

func withUsage(reply string, total int) string {
	chunk := fmt.Sprintf("data: {\"id\":\"c\",\"object\":\"chat.completion.chunk\",\"created\":1,\"model\":\"fake\",\"choices\":[],\"usage\":{\"prompt_tokens\":%d,\"completion_tokens\":5,\"total_tokens\":%d}}\n\n", total-5, total)
	return strings.Replace(reply, "data: [DONE]", chunk+"data: [DONE]", 1)
}

func TestThinkingNightRevisesThoughtWithEvidenceAndRecordsUsage(t *testing.T) {
	ctx := context.Background()
	start := time.Date(2026, 10, 9, 19, 0, 0, 0, time.UTC)
	h := newPushHarness(start)
	provider := newModel()
	server := httptest.NewServer(provider)
	defer server.Close()
	cfg := writeTestConfig(t, server.URL, "", ownerSettings{settings.KeyTimezone: `"Asia/Shanghai"`, settings.KeyBriefingAt: `""`, settings.KeyNightAt: `"03:00"`})
	c := h.open(t, cfg)
	defer c.Close()
	source, err := c.store.RegisterMemorySource(ctx, core.MemorySource{ID: "night-origin", Kind: "fixture", ObjectID: "night-origin", Version: "1", Speaker: "owner", Body: "review this idea", RecordedAt: start.Add(-72 * time.Hour)})
	if err != nil {
		t.Fatal(err)
	}
	records, err := c.store.CommitMemory(ctx, domain.MemoryMutation{Now: start, Changes: []domain.MemoryChange{{Draft: domain.MemoryDraft{Kind: "thought", Content: "obsolete idea", Evidence: []domain.MemoryEvidence{{SourceID: source.ID, Quote: source.Content, Relation: "supports"}}}, Reason: "question"}}})
	if err != nil {
		t.Fatal(err)
	}
	provider.Add(
		withUsage(acorntest.Call("skill", "skill", map[string]string{"skill": "night-reflection"}), 20),
		withUsage(acorntest.Call("release", "think", map[string]any{"id": records[0].ID, "revision": records[0].Revision, "state": "released", "content": "obsolete idea", "source_id": "message:1", "quote": "night reflection", "reason": "reviewed and no longer useful"}), 20),
		withUsage(acorntest.Answer("已放下这个念头。"), 20),
	)
	if err := c.wake.Tick(ctx); err != nil {
		t.Fatal(err)
	}
	thread, err := c.store.LatestRoutineThread(ctx, "night")
	if err != nil || thread == "" {
		t.Fatalf("thread=%q err=%v", thread, err)
	}
	run := waitNewRun(t, c, thread, "")
	read, err := c.store.ReadMemory(ctx, records[0].ID)
	if err != nil || read.Record.State != "released" || read.Record.Revision != 2 {
		t.Fatalf("thought=%+v err=%v", read.Record, err)
	}
	events, err := c.store.LoadEvents(ctx, run.RunID)
	if err != nil {
		t.Fatal(err)
	}
	calls, wakes := 0, 0
	for _, event := range events {
		if event.Kind == core.EventModelUsage {
			calls++
			payload := event.Payload.(map[string]any)
			if payload["total_tokens"] != float64(20) || payload["reported"] != true {
				t.Fatalf("usage=%v", payload)
			}
		}
		if event.Kind == domain.EventWakeFired {
			wakes++
		}
	}
	if calls != 3 || wakes != 1 {
		t.Fatalf("model calls=%d wakes=%d", calls, wakes)
	}
	if err := c.wake.Tick(ctx); err != nil {
		t.Fatal(err)
	}
	if len(provider.Requests()) != 3 || len(h.pusher.sent()) != 0 {
		t.Fatal("night repeated or pushed")
	}
}

func TestThinkingBriefingReplyReachesNowAndPush(t *testing.T) {
	ctx := context.Background()
	start := time.Date(2026, 10, 9, 23, 0, 0, 0, time.UTC)
	h := newPushHarness(start)
	provider := newModel(
		acorntest.Call("push", "notify_owner", map[string]string{"title": "早安", "body": "今天要交电费"}),
		acorntest.Answer("## 今天\n- 18:00 交电费"),
	)
	server := httptest.NewServer(provider)
	defer server.Close()
	cfg := writeTestConfig(t, server.URL, watchTestConfig, watchTestSettings, ownerSettings{settings.KeyNightAt: `""`})
	c := h.open(t, cfg)
	defer c.Close()
	thread, err := c.threads.CreateThread(ctx, "bills", "")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := c.store.AddCommitment(ctx, domain.Commitment{State: "scheduled", Content: "交电费", SessionID: thread.ID, WakeAt: start.Add(11 * time.Hour), CreatedAt: start}); err != nil {
		t.Fatal(err)
	}
	h.clock.Set(start.Add(time.Hour))
	if err := c.wake.Tick(ctx); err != nil {
		t.Fatal(err)
	}
	brief, err := c.store.LatestRoutineThread(ctx, "briefing")
	if err != nil {
		t.Fatal(err)
	}
	waitNewRun(t, c, brief, "")
	msgs := acorntest.Messages(provider.Request(0))
	input := acorntest.ContentText(msgs[len(msgs)-4]["content"])
	if !strings.Contains(input, "Commitments today") || !strings.Contains(input, "交电费") {
		t.Fatalf("briefing=%s", input)
	}
	if out, err := c.store.LatestRoutineOutput(ctx, "briefing"); err != nil || out.ThreadID != brief || !strings.Contains(out.Text, "交电费") {
		t.Fatalf("briefing reply = %+v %v", out, err)
	}
	if notes, err := c.store.CountKnowledgeNotes(ctx); err != nil || notes != 0 {
		t.Fatalf("the briefing wrote %d notes, %v", notes, err)
	}
	if len(h.pusher.sent()) != 1 {
		t.Fatalf("pushes=%v", h.pusher.sent())
	}
}

func TestThinkingTokenBudgetAcrossOwnerDays(t *testing.T) {
	ctx := context.Background()
	now := time.Now().UTC()
	start := time.Date(now.Year(), now.Month(), now.Day(), 1, 0, 0, 0, time.UTC)
	h := newPushHarness(start)
	provider := newModel(withUsage(acorntest.Answer("first wake"), 150), withUsage(acorntest.Answer("## 今天\n- 交电费"), 150), withUsage(acorntest.Answer("next day"), 150))
	server := httptest.NewServer(provider)
	defer server.Close()
	cfg := writeTestConfig(t, server.URL, "", ownerSettings{settings.KeyWakeDailyTokens: `100`, settings.KeyBriefingAt: `"08:00"`, settings.KeyNightAt: `""`})
	c := h.open(t, cfg)
	defer c.Close()
	thread, err := c.threads.CreateThread(ctx, "budget", "")
	if err != nil {
		t.Fatal(err)
	}
	add := func(text string) {
		t.Helper()
		if _, err := c.store.AddCommitment(ctx, domain.Commitment{State: "scheduled", Content: text, SessionID: thread.ID, WakeAt: h.clock.Now(), CreatedAt: start}); err != nil {
			t.Fatal(err)
		}
	}
	add("first")
	if err := c.wake.Tick(ctx); err != nil {
		t.Fatal(err)
	}
	first := waitNewRun(t, c, thread.ID, "")
	add("second")
	if err := c.wake.Tick(ctx); err != nil {
		t.Fatal(err)
	}
	if len(provider.Requests()) != 1 {
		t.Fatal("budget did not stop the second wake")
	}
	h.clock.Set(start.Add(7 * time.Hour))
	if err := c.wake.Tick(ctx); err != nil {
		t.Fatal(err)
	}
	brief, err := c.store.LatestRoutineThread(ctx, "briefing")
	if err != nil {
		t.Fatal(err)
	}
	waitNewRun(t, c, brief, "")
	h.clock.Set(start.Add(24 * time.Hour))
	if err := c.wake.Tick(ctx); err != nil {
		t.Fatal(err)
	}
	waitNewRun(t, c, thread.ID, first.RunID)
	if len(provider.Requests()) != 3 {
		t.Fatalf("calls=%d", len(provider.Requests()))
	}
}
