package notify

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
)

// memNotifications is an in-memory domain.NotificationStore.
type memNotifications struct {
	mu    sync.Mutex
	notes []domain.Notification
}

func (m *memNotifications) QueueNotification(_ context.Context, n domain.Notification, perHour int) (domain.Notification, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	made := 0
	for _, note := range m.notes {
		if !note.CreatedAt.Before(n.CreatedAt.Add(-time.Hour)) {
			made++
		}
	}
	if made >= perHour {
		return domain.Notification{}, domain.ErrNotificationCapReached
	}
	n.ID, n.Status = int64(len(m.notes)+1), domain.NotificationQueued
	m.notes = append(m.notes, n)
	return n, nil
}

func (m *memNotifications) ListDueNotifications(_ context.Context, now time.Time) ([]domain.Notification, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	var out []domain.Notification
	for _, n := range m.notes {
		if n.Status == domain.NotificationQueued && !n.SendAfter.After(now) {
			out = append(out, n)
		}
	}
	return out, nil
}

func (m *memNotifications) FinishNotification(_ context.Context, id int64, status domain.NotificationStatus, errText string, at time.Time) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.notes[id-1].Status, m.notes[id-1].Error, m.notes[id-1].SentAt = status, errText, at
	return nil
}

// recordingPusher records the title of every message it shows, or fails
// with err when set.
type recordingPusher struct {
	mu   sync.Mutex
	sent []string
	err  error
}

func (p *recordingPusher) Send(_ context.Context, msg Message) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.err != nil {
		return p.err
	}
	p.sent = append(p.sent, msg.Title)
	return nil
}

type senderHarness struct {
	store    *memNotifications
	pusher   *recordingPusher
	sender   *Sender
	now      time.Time
	settings domain.Settings
	actions  map[string]core.PendingActionStatus
}

func (h *senderHarness) Settings(context.Context) (domain.Settings, error) { return h.settings, nil }

func (h *senderHarness) LoadPendingAction(_ context.Context, actionID string) (*core.PendingActionRecord, error) {
	status, ok := h.actions[actionID]
	if !ok {
		return nil, fmt.Errorf("%w: %s", core.ErrPendingActionNotFound, actionID)
	}
	return &core.PendingActionRecord{ActionID: actionID, Status: status}, nil
}

func newSenderHarness(t *testing.T, quiet domain.QuietHours) *senderHarness {
	t.Helper()
	loc, err := time.LoadLocation("Asia/Shanghai")
	if err != nil {
		t.Fatal(err)
	}
	h := &senderHarness{
		store:    &memNotifications{},
		pusher:   &recordingPusher{},
		now:      time.Date(2026, 10, 5, 4, 0, 0, 0, time.UTC), // 12:00 Shanghai
		settings: domain.Settings{Location: loc, MaxPushesPerHour: 2, QuietHours: quiet},
		actions:  map[string]core.PendingActionStatus{},
	}
	h.sender, err = NewSender(SenderConfig{
		Store: h.store, Actions: h, Pusher: h.pusher, Clock: func() time.Time { return h.now }, Settings: h,
	})
	if err != nil {
		t.Fatal(err)
	}
	return h
}

var overnight = domain.QuietHours{Start: 23 * time.Hour, End: 8 * time.Hour}

func TestNotifySendsNowAndEnforcesHourlyCap(t *testing.T) {
	h := newSenderHarness(t, overnight)
	ctx := context.Background()
	for i := range 2 {
		n, err := h.sender.Notify(ctx, domain.Notification{Title: "t", Body: "b", ThreadID: "thread_1"})
		if err != nil || n.Status != domain.NotificationSent {
			t.Fatalf("notify %d: %+v err=%v", i, n, err)
		}
	}
	if _, err := h.sender.Notify(ctx, domain.Notification{Title: "t", Body: "b"}); !errors.Is(err, domain.ErrNotificationCapReached) {
		t.Fatalf("third notify = %v, want rate limited", err)
	}
	h.settings.MaxPushesPerHour = 3
	if _, err := h.sender.Notify(ctx, domain.Notification{Title: "t", Body: "b"}); err != nil {
		t.Fatalf("notify after the owner raised the cap: %v", err)
	}
	h.now = h.now.Add(61 * time.Minute)
	if _, err := h.sender.Notify(ctx, domain.Notification{Title: "t", Body: "b"}); err != nil {
		t.Fatalf("notify after an hour: %v", err)
	}
}

func TestNotifyReadsTheQuietHoursTheOwnerSavedLast(t *testing.T) {
	h := newSenderHarness(t, overnight)
	ctx := context.Background()
	h.settings.QuietHours = domain.QuietHours{Start: 11 * time.Hour, End: 13 * time.Hour}
	n, err := h.sender.Notify(ctx, domain.Notification{Title: "午间", Body: "b"})
	if err != nil || n.Status != domain.NotificationQueued {
		t.Fatalf("notify at 12:00 inside the new window = %+v err=%v", n, err)
	}
	if want := time.Date(2026, 10, 5, 5, 0, 0, 0, time.UTC); !n.SendAfter.Equal(want) {
		t.Fatalf("send after = %v, want 13:00 Shanghai %v", n.SendAfter, want)
	}
	h.settings.Location = time.UTC
	n, err = h.sender.Notify(ctx, domain.Notification{Title: "UTC", Body: "b"})
	if err != nil || n.Status != domain.NotificationSent {
		t.Fatalf("notify at 04:00 UTC outside the window = %+v err=%v", n, err)
	}
}

func TestNotifyQueuesInsideQuietHoursAndFlushesAfter(t *testing.T) {
	h := newSenderHarness(t, overnight)
	ctx := context.Background()
	h.now = time.Date(2026, 10, 5, 16, 30, 0, 0, time.UTC) // 00:30 Shanghai
	n, err := h.sender.Notify(ctx, domain.Notification{Title: "夜里", Body: "b"})
	if err != nil || n.Status != domain.NotificationQueued {
		t.Fatalf("notify = %+v err=%v", n, err)
	}
	if want := time.Date(2026, 10, 6, 0, 0, 0, 0, time.UTC); !n.SendAfter.Equal(want) {
		t.Fatalf("send after = %v, want 08:00 Shanghai %v", n.SendAfter, want)
	}
	if err := h.sender.FlushDue(ctx); err != nil || len(h.pusher.sent) != 0 {
		t.Fatalf("flushed during quiet hours: sent=%v err=%v", h.pusher.sent, err)
	}
	h.now = time.Date(2026, 10, 6, 0, 0, 0, 0, time.UTC)
	if err := h.sender.FlushDue(ctx); err != nil || len(h.pusher.sent) != 1 {
		t.Fatalf("flush after quiet hours: sent=%v err=%v", h.pusher.sent, err)
	}
	if h.store.notes[0].Status != domain.NotificationSent {
		t.Fatalf("status = %s", h.store.notes[0].Status)
	}
}

// What the owner is waiting for goes out inside quiet hours. The hourly cap
// applies to it like to any push.
func TestNotifyAwaitedIsSentInsideQuietHours(t *testing.T) {
	h := newSenderHarness(t, overnight)
	ctx := context.Background()
	h.now = time.Date(2026, 10, 5, 16, 56, 0, 0, time.UTC) // 00:56 Shanghai
	h.actions["a1"] = core.PendingActionStatusPending
	n, err := h.sender.NotifyAwaited(ctx, domain.Notification{Title: "Approve skill_write", Body: "b", ThreadID: "thread_1", ActionID: "a1"})
	if err != nil || n.Status != domain.NotificationSent || !n.SendAfter.Equal(h.now) {
		t.Fatalf("awaited inside quiet hours = %+v err=%v", n, err)
	}
	if len(h.pusher.sent) != 1 {
		t.Fatalf("pushed = %v", h.pusher.sent)
	}
	if n, err := h.sender.Notify(ctx, domain.Notification{Title: "夜里", Body: "b"}); err != nil || n.Status != domain.NotificationQueued {
		t.Fatalf("another push inside quiet hours = %+v err=%v", n, err)
	}
	if _, err := h.sender.NotifyAwaited(ctx, domain.Notification{Title: "Approve skill_write", Body: "b", ActionID: "a1"}); !errors.Is(err, domain.ErrNotificationCapReached) {
		t.Fatalf("awaited over the hourly cap = %v, want rate limited", err)
	}
}

func TestFlushDropsQueuedPushesForDecidedActions(t *testing.T) {
	h := newSenderHarness(t, overnight)
	h.settings.MaxPushesPerHour = 5
	ctx := context.Background()
	h.now = time.Date(2026, 10, 5, 16, 30, 0, 0, time.UTC) // 00:30 Shanghai
	store := announceStore{
		run: core.RunRecord{RunID: "run_1", SessionID: "thread_1"},
		actions: []core.PendingActionRecord{
			{ActionID: "a1", Kind: core.PendingActionKindToolApproval, Subject: "发送邮件", PayloadJSON: `{"message":"给张三"}`, Status: core.PendingActionStatusPending},
			{ActionID: "a2", Kind: core.PendingActionKindOperatorQuestion, PayloadJSON: `{"question":"周几方便？"}`, Status: core.PendingActionStatusPending},
		},
	}
	h.actions["a1"], h.actions["a2"] = core.PendingActionStatusPending, core.PendingActionStatusPending
	announcer, err := NewPendingActionAnnouncer(store, h.sender)
	if err != nil {
		t.Fatal(err)
	}
	if err := announcer.AnnounceRun(ctx, "run_1"); err != nil {
		t.Fatalf("announce: %v", err)
	}
	if _, err := h.sender.Notify(ctx, domain.Notification{Title: "夜里", Body: "b"}); err != nil {
		t.Fatalf("notify: %v", err)
	}
	h.actions["a1"] = core.PendingActionStatusRejected

	h.now = time.Date(2026, 10, 6, 0, 0, 0, 0, time.UTC) // 08:00 Shanghai
	if err := h.sender.FlushDue(ctx); err != nil {
		t.Fatalf("flush: %v", err)
	}
	if want := []string{"operator_question", "夜里"}; strings.Join(h.pusher.sent, ",") != strings.Join(want, ",") {
		t.Fatalf("sent = %v, want %v", h.pusher.sent, want)
	}
	if n := h.store.notes[0]; n.Status != domain.NotificationDropped || !strings.Contains(n.Error, "rejected") {
		t.Fatalf("push for the decided action = %+v, want dropped", n)
	}
	for _, n := range h.store.notes[1:] {
		if n.Status != domain.NotificationSent {
			t.Fatalf("push %d = %+v, want sent", n.ID, n)
		}
	}
}

func TestQuietHoursWindows(t *testing.T) {
	loc := time.UTC
	at := func(h, m int) time.Time { return time.Date(2026, 10, 5, h, m, 0, 0, loc) }
	for _, tc := range []struct {
		q       domain.QuietHours
		t       time.Time
		quiet   bool
		endHour int
	}{
		{overnight, at(23, 0), true, 8},
		{overnight, at(7, 59), true, 8},
		{overnight, at(8, 0), false, 0},
		{domain.QuietHours{Start: 13 * time.Hour, End: 14 * time.Hour}, at(13, 30), true, 14},
		{domain.QuietHours{Start: 13 * time.Hour, End: 14 * time.Hour}, at(14, 0), false, 0},
		{domain.QuietHours{}, at(3, 0), false, 0},
	} {
		end, quiet := quietEnd(tc.q, tc.t)
		if quiet != tc.quiet || (quiet && end.Hour() != tc.endHour) {
			t.Fatalf("%v at %v: quiet=%v end=%v", tc.q, tc.t, quiet, end)
		}
	}
}

// A message the pusher could not show is recorded as failed with why, and
// whoever asked for it gets the error.
func TestNotifyRecordsAFailedSend(t *testing.T) {
	h := newSenderHarness(t, domain.QuietHours{})
	h.pusher.err = errors.New("notification center refused")
	_, err := h.sender.Notify(context.Background(), domain.Notification{Title: "t", Body: "b"})
	if err == nil || !strings.Contains(err.Error(), "notification center refused") {
		t.Fatalf("failed notify = %v", err)
	}
	if last := h.store.notes[len(h.store.notes)-1]; last.Status != domain.NotificationFailed || !strings.Contains(last.Error, "notification center refused") {
		t.Fatalf("failed notification = %+v", last)
	}
}

type announceStore struct {
	run       core.RunRecord
	actions   []core.PendingActionRecord
	ownerLast time.Time
}

func (s announceStore) LoadRun(context.Context, string) (*core.RunRecord, error) { return &s.run, nil }
func (s announceStore) ListPendingActionsByRun(context.Context, string) ([]core.PendingActionRecord, error) {
	return s.actions, nil
}
func (s announceStore) LatestOwnerMessageAt(context.Context, string) (time.Time, error) {
	return s.ownerLast, nil
}

type recordingNotifier struct{ sent, awaited []domain.Notification }

func (r *recordingNotifier) Notify(_ context.Context, n domain.Notification) (domain.Notification, error) {
	r.sent = append(r.sent, n)
	return n, nil
}

func (r *recordingNotifier) NotifyAwaited(_ context.Context, n domain.Notification) (domain.Notification, error) {
	r.awaited = append(r.awaited, n)
	return n, nil
}

// An action asked within half an hour of the owner's last message in its
// conversation is something the owner is waiting for. One asked later, or in
// a conversation the owner never wrote in, is announced like any push.
func TestAnnounceRunTellsWhatTheOwnerIsWaitingFor(t *testing.T) {
	asked := time.Date(2026, 11, 10, 16, 56, 0, 0, time.UTC)
	for _, tc := range []struct {
		name      string
		ownerLast time.Time
		awaited   bool
	}{
		{"five minutes after the owner wrote", asked.Add(-5 * time.Minute), true},
		{"half an hour after", asked.Add(-30 * time.Minute), true},
		{"later than that", asked.Add(-31 * time.Minute), false},
		{"the owner never wrote here", time.Time{}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			store := announceStore{
				run: core.RunRecord{RunID: "run_1", SessionID: "thread_1"},
				actions: []core.PendingActionRecord{
					{ActionID: "a1", Kind: core.PendingActionKindToolApproval, Subject: "Approve skill_write", PayloadJSON: `{}`, Status: core.PendingActionStatusPending, CreatedAt: asked},
				},
				ownerLast: tc.ownerLast,
			}
			notifier := &recordingNotifier{}
			announcer, err := NewPendingActionAnnouncer(store, notifier)
			if err != nil {
				t.Fatal(err)
			}
			if err := announcer.AnnounceRun(context.Background(), "run_1"); err != nil {
				t.Fatalf("announce: %v", err)
			}
			got, other := notifier.sent, notifier.awaited
			if tc.awaited {
				got, other = other, got
			}
			if len(got) != 1 || len(other) != 0 || got[0].ActionID != "a1" || got[0].ThreadID != "thread_1" {
				t.Fatalf("awaited = %+v, held by quiet hours = %+v", notifier.awaited, notifier.sent)
			}
		})
	}
}

func TestAnnounceRunPushesOnlyPendingActions(t *testing.T) {
	store := announceStore{
		run: core.RunRecord{RunID: "run_1", SessionID: "thread_1"},
		actions: []core.PendingActionRecord{
			{ActionID: "a1", Kind: core.PendingActionKindToolApproval, Subject: "发送邮件", PayloadJSON: `{"message":"给张三"}`, Status: core.PendingActionStatusPending},
			{ActionID: "a2", Kind: core.PendingActionKindOperatorQuestion, PayloadJSON: `{"question":"周几方便？"}`, Status: core.PendingActionStatusPending},
			{ActionID: "a3", Kind: core.PendingActionKindToolApproval, Subject: "已经决定", PayloadJSON: `{}`, Status: core.PendingActionStatusApproved},
			// The push does not carry the payload, so one that does not parse
			// does not keep the owner from hearing of the action.
			{ActionID: "a4", Kind: core.PendingActionKindToolApproval, Subject: "写技能", PayloadJSON: `{broken`, Status: core.PendingActionStatusPending},
		},
	}
	notifier := &recordingNotifier{}
	announcer, err := NewPendingActionAnnouncer(store, notifier)
	if err != nil {
		t.Fatal(err)
	}
	if err := announcer.AnnounceRun(context.Background(), "run_1"); err != nil {
		t.Fatalf("announce: %v", err)
	}
	want := []domain.Notification{
		{Title: "发送邮件", Body: "发送邮件", ThreadID: "thread_1", RunID: "run_1", ActionID: "a1"},
		{Title: "operator_question", Body: "operator_question", ThreadID: "thread_1", RunID: "run_1", ActionID: "a2"},
		{Title: "写技能", Body: "写技能", ThreadID: "thread_1", RunID: "run_1", ActionID: "a4"},
	}
	if len(notifier.sent) != len(want) {
		t.Fatalf("sent = %+v", notifier.sent)
	}
	for i := range want {
		if notifier.sent[i] != want[i] {
			t.Fatalf("sent[%d] = %+v, want %+v", i, notifier.sent[i], want[i])
		}
	}
}
