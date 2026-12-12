package wire

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/ycvk/acorn/internal/core"
	oakconfig "github.com/ycvk/acorn/internal/oak/config"
	"github.com/ycvk/acorn/internal/oak/domain"
	"github.com/ycvk/acorn/internal/oak/notify"
	"github.com/ycvk/acorn/internal/oak/settings"
)

type testClock struct {
	mu  sync.Mutex
	now time.Time
}

func (c *testClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *testClock) Set(now time.Time) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.now = now
}

// fakePusher records every notification the sender hands it.
type fakePusher struct {
	mu       sync.Mutex
	messages []notify.Message
}

func (f *fakePusher) Send(_ context.Context, msg notify.Message) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.messages = append(f.messages, msg)
	return nil
}

func (f *fakePusher) sent() []notify.Message {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]notify.Message(nil), f.messages...)
}

type pushHarness struct {
	clock  *testClock
	pusher *fakePusher
	opts   buildOptions
}

// newPushHarness builds containers on a test clock that hand notifications
// to a fake pusher.
func newPushHarness(start time.Time) *pushHarness {
	clock := &testClock{now: start}
	pusher := &fakePusher{}
	return &pushHarness{clock: clock, pusher: pusher, opts: buildOptions{clock: clock.Now, pusher: pusher}}
}

func (h *pushHarness) open(t *testing.T, cfg *oakconfig.Config) *Container {
	t.Helper()
	c, err := buildContainer(context.Background(), cfg, h.opts)
	if err != nil {
		t.Fatalf("container: %v", err)
	}
	return c
}

// briefingOff keeps the morning briefing out of tests about commitments.
var briefingOff = ownerSettings{settings.KeyBriefingAt: `""`, settings.KeyNightAt: `""`}

func toolCallChunk(callID, name string, args any) string {
	encoded, err := json.Marshal(args)
	if err != nil {
		panic(err)
	}
	chunk, err := json.Marshal(map[string]any{
		"id": "c", "object": "chat.completion.chunk", "created": 1, "model": "fake",
		"choices": []any{map[string]any{
			"index": 0,
			"delta": map[string]any{"role": "assistant", "tool_calls": []any{map[string]any{
				"index": 0, "id": callID, "type": "function",
				"function": map[string]any{"name": name, "arguments": string(encoded)},
			}}},
			"finish_reason": nil,
		}},
	})
	if err != nil {
		panic(err)
	}
	return sseChunks(string(chunk), toolCallsFinish)
}

func textReply(text string) string {
	chunk, err := json.Marshal(map[string]any{
		"id": "c", "object": "chat.completion.chunk", "created": 1, "model": "fake",
		"choices": []any{map[string]any{"index": 0, "delta": map[string]any{"role": "assistant", "content": text}, "finish_reason": nil}},
	})
	if err != nil {
		panic(err)
	}
	return sseChunks(string(chunk), stopFinish)
}

func requestMessages(request map[string]any) []map[string]any {
	raw, _ := request["messages"].([]any)
	out := make([]map[string]any, 0, len(raw))
	for _, item := range raw {
		msg, _ := item.(map[string]any)
		out = append(out, msg)
	}
	return out
}

func (f *fakeOpenAI) requestCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.requests)
}

// waitNewRun waits for a run in threadID other than previousRunID to finish
// and returns it.
func waitNewRun(t *testing.T, c *Container, threadID, previousRunID string) *core.RunRecord {
	t.Helper()
	deadline := time.Now().Add(15 * time.Second)
	for {
		run, err := c.store.LoadLatestRunForSession(context.Background(), threadID)
		if err != nil {
			t.Fatalf("latest run: %v", err)
		}
		if run != nil && run.RunID != previousRunID && (run.Status == core.RunStatusSucceeded || run.Status == core.RunStatusFailed) {
			if run.Status == core.RunStatusFailed {
				events, _ := c.store.LoadEvents(context.Background(), run.RunID)
				t.Fatalf("wake run failed: %s", eventKinds(events))
			}
			return run
		}
		if time.Now().After(deadline) {
			t.Fatalf("no new finished run in thread %s (latest %+v)", threadID, run)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func TestCommitmentWakesAfterRestartAndNotifiesOwner(t *testing.T) {
	start := time.Date(2026, 10, 2, 10, 0, 0, 0, time.UTC)
	harness := newPushHarness(start)
	provider := &fakeOpenAI{replies: []string{
		toolCallChunk("call_w", "schedule_wake", map[string]string{"in": "72h", "task": "提醒 owner 看 X"}),
		textReply("好的"),
		toolCallChunk("call_n", "notify_owner", map[string]string{"title": "提醒", "body": "该看 X 了"}),
		toolCallChunk("call_s", "settle", map[string]any{"id": 1, "occurrence_id": 1, "action": "done", "source_id": "__notify_source__"}),
		textReply("已提醒"),
	}}
	server := httptest.NewServer(provider)
	defer server.Close()
	cfg := writeTestConfig(t, server.URL, "", briefingOff)
	ctx := context.Background()

	first := harness.open(t, cfg)
	thread, err := first.threads.CreateThread(ctx, "x", "")
	if err != nil {
		t.Fatalf("create thread: %v", err)
	}
	run, err := startOwnerRun(ctx, first, thread.ID, "三天后提醒我看 X")
	if err != nil {
		t.Fatalf("create run: %v", err)
	}
	waitRunStatus(t, first, run.ID, "completed")
	commitments, err := first.store.ListCommitments(ctx, true)
	if err != nil {
		t.Fatalf("list memory: %v", err)
	}
	if len(commitments) != 1 || commitments[0].State != "scheduled" || !commitments[0].WakeAt.Equal(start.Add(72*time.Hour)) {
		t.Fatalf("commitments = %+v", commitments)
	}
	if err := first.Close(); err != nil {
		t.Fatalf("close first container: %v", err)
	}

	second := harness.open(t, cfg)
	defer func() { _ = second.Close() }()
	harness.clock.Set(start.Add(72*time.Hour + time.Minute))
	if err := second.WakeScheduler().Tick(ctx); err != nil {
		t.Fatalf("tick: %v", err)
	}
	woken := waitNewRun(t, second, thread.ID, run.ID)

	messages := requestMessages(provider.request(2))
	var sawWakeInput bool
	for _, msg := range messages {
		if msg["role"] == "user" && strings.Contains(fmt.Sprint(msg["content"]), "提醒 owner 看 X") {
			sawWakeInput = true
		}
	}
	if !sawWakeInput {
		t.Fatalf("wake run input missing from the model request: %v", messages)
	}
	presentMessage := messages[len(messages)-2]
	present := fmt.Sprint(presentMessage["content"])
	if presentMessage["role"] != "system" || !strings.Contains(present, "<presence>") ||
		!strings.Contains(present, "Woken by: commitment #1: 提醒 owner 看 X") ||
		!strings.Contains(present, "#1 occurrence #1") {
		t.Fatalf("the message before the persona is not the presence with the woken commitment: %v", presentMessage)
	}

	history, err := second.threads.ListMessages(ctx, thread.ID, 20)
	if err != nil {
		t.Fatalf("list messages: %v", err)
	}
	var roles []string
	for _, msg := range history {
		roles = append(roles, msg.Role)
		if msg.Role == core.MessageRoleWake && msg.RunID != woken.RunID {
			t.Fatalf("wake message bound to %q, want run %s", msg.RunID, woken.RunID)
		}
	}
	if strings.Join(roles, ",") != "user,assistant,wake,assistant" {
		t.Fatalf("thread roles = %v, want the wake input shown as wake", roles)
	}

	sent := harness.pusher.sent()
	if len(sent) != 1 {
		t.Fatalf("pushes = %+v, want 1", sent)
	}
	if got := sent[0]; got.ThreadID != thread.ID || got.RunID != woken.RunID {
		t.Fatalf("push = %+v, want thread %s run %s", got, thread.ID, woken.RunID)
	}
	item, err := second.store.LoadCommitment(ctx, 1)
	if err != nil {
		t.Fatalf("load commitment: %v", err)
	}
	if item.State != "completed" {
		t.Fatalf("commitment status = %s, want settled", item.State)
	}

	if err := second.WakeScheduler().Tick(ctx); err != nil {
		t.Fatalf("second tick: %v", err)
	}
	if wakes, err := second.store.CountWakesSince(ctx, time.Time{}); err != nil || wakes != 1 {
		t.Fatalf("wakes = %d err=%v, want exactly one", wakes, err)
	}
	if got := provider.requestCount(); got != 5 {
		t.Fatalf("model requests = %d, want 5 (no second wake run)", got)
	}
}

func TestNotificationInQuietHoursWaitsForTheirEnd(t *testing.T) {
	start := time.Date(2026, 10, 5, 23, 30, 0, 0, time.UTC)
	harness := newPushHarness(start)
	provider := &fakeOpenAI{replies: []string{
		toolCallChunk("call_n", "notify_owner", map[string]string{"title": "提醒", "body": "明早看 X"}),
		textReply("明早提醒你"),
	}}
	server := httptest.NewServer(provider)
	defer server.Close()
	cfg := writeTestConfig(t, server.URL, "", briefingOff)
	ctx := context.Background()
	c := harness.open(t, cfg)
	defer func() { _ = c.Close() }()
	thread, err := c.threads.CreateThread(ctx, "quiet", "")
	if err != nil {
		t.Fatalf("create thread: %v", err)
	}
	run, err := startOwnerRun(ctx, c, thread.ID, "明早提醒我看 X")
	if err != nil {
		t.Fatalf("create run: %v", err)
	}
	waitRunStatus(t, c, run.ID, "completed")
	if result, _ := toolMessageFor(provider.request(1), "call_n"); !strings.Contains(result, "queued") {
		t.Fatalf("notify_owner result = %q, want queued", result)
	}
	if sent := harness.pusher.sent(); len(sent) != 0 {
		t.Fatalf("sent during quiet hours: %v", sent)
	}

	harness.clock.Set(time.Date(2026, 10, 6, 8, 1, 0, 0, time.UTC))
	if err := c.WakeScheduler().Tick(ctx); err != nil {
		t.Fatalf("tick: %v", err)
	}
	sent := harness.pusher.sent()
	if len(sent) != 1 {
		t.Fatalf("pushes after quiet hours = %+v, want 1", sent)
	}
	if got := sent[0]; got.ThreadID != thread.ID {
		t.Fatalf("push = %+v, want thread %s", got, thread.ID)
	}
}

func TestCommitmentOfDeletedThreadWakesInReminders(t *testing.T) {
	start := time.Date(2026, 10, 5, 10, 0, 0, 0, time.UTC)
	provider := &fakeOpenAI{replies: []string{textReply("收到")}}
	server := httptest.NewServer(provider)
	defer server.Close()
	cfg := writeTestConfig(t, server.URL, "", briefingOff)
	clock := &testClock{now: start}
	ctx := context.Background()
	c, err := buildContainer(ctx, cfg, buildOptions{clock: clock.Now})
	if err != nil {
		t.Fatalf("container: %v", err)
	}
	defer func() { _ = c.Close() }()
	thread, err := c.threads.CreateThread(ctx, "gone", "")
	if err != nil {
		t.Fatalf("create thread: %v", err)
	}
	if _, err := c.store.AddCommitment(ctx, domain.Commitment{
		State: "scheduled", Content: "看 X",
		SessionID: thread.ID, WakeAt: start.Add(-time.Minute), CreatedAt: start.Add(-time.Hour),
	}); err != nil {
		t.Fatalf("add commitment: %v", err)
	}
	if err := c.threads.DeleteThread(ctx, thread.ID); err != nil {
		t.Fatalf("delete thread: %v", err)
	}
	if err := c.WakeScheduler().Tick(ctx); err != nil {
		t.Fatalf("tick: %v", err)
	}
	sessions, err := c.store.ListSessions(ctx, 10)
	if err != nil {
		t.Fatalf("list sessions: %v", err)
	}
	if len(sessions) != 1 || sessions[0].Title != remindersThreadTitle {
		t.Fatalf("sessions = %+v, want only the reminders thread", sessions)
	}
	woken := waitNewRun(t, c, sessions[0].SessionID, "")
	if !strings.Contains(woken.Input, "看 X") {
		t.Fatalf("reminder run input = %q", woken.Input)
	}
}
