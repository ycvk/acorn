package store

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	_ "modernc.org/sqlite"

	"github.com/ycvk/acorn/internal/core"
	"github.com/ycvk/acorn/internal/oak/domain"
)

func TestNotificationQueueAndCap(t *testing.T) {
	s := openTestStore(t)
	ctx := context.Background()
	now := time.Now().UTC()
	soon, err := s.QueueNotification(ctx, domain.Notification{Title: "t", Body: "b", ThreadID: "thread_1", SendAfter: now.Add(-time.Second), CreatedAt: now}, 3)
	if err != nil {
		t.Fatalf("queue: %v", err)
	}
	if _, err := s.QueueNotification(ctx, domain.Notification{Title: "t", Body: "b", SendAfter: now.Add(time.Hour), CreatedAt: now}, 3); err != nil {
		t.Fatalf("queue later: %v", err)
	}
	due, err := s.ListDueNotifications(ctx, now)
	if err != nil || len(due) != 1 || due[0].ID != soon.ID || due[0].ThreadID != "thread_1" {
		t.Fatalf("due = %+v err=%v", due, err)
	}
	if err := s.FinishNotification(ctx, soon.ID, domain.NotificationSent, "", now); err != nil {
		t.Fatalf("finish: %v", err)
	}
	if due, _ := s.ListDueNotifications(ctx, now); len(due) != 0 {
		t.Fatalf("sent notification still due: %+v", due)
	}
	approval, err := s.QueueNotification(ctx, domain.Notification{Title: "t", Body: "b", ActionID: "action_1", SendAfter: now.Add(-time.Second), CreatedAt: now}, 3)
	if err != nil {
		t.Fatalf("queue approval: %v", err)
	}
	if err := s.FinishNotification(ctx, approval.ID, domain.NotificationDropped, "pending action action_1 is approved", now); err != nil {
		t.Fatalf("drop: %v", err)
	}
	if due, _ := s.ListDueNotifications(ctx, now); len(due) != 0 {
		t.Fatalf("dropped notification still due: %+v", due)
	}
	if err := s.FinishNotification(ctx, soon.ID, domain.NotificationQueued, "", now); err == nil {
		t.Fatal("finishing as queued must fail")
	}
	// Three were made in the last hour, sent, queued or dropped alike.
	if _, err := s.QueueNotification(ctx, domain.Notification{Title: "t", Body: "b", SendAfter: now, CreatedAt: now}, 3); !errors.Is(err, domain.ErrNotificationCapReached) {
		t.Fatalf("a fourth in the hour err = %v, want the cap", err)
	}
	if _, err := s.QueueNotification(ctx, domain.Notification{Title: "t", Body: "b", SendAfter: now, CreatedAt: now.Add(time.Hour + time.Second)}, 3); err != nil {
		t.Fatalf("an hour later err = %v", err)
	}
}

func TestNotificationsMadeAtOnceStayUnderTheCap(t *testing.T) {
	s := openTestStore(t)
	now := time.Now().UTC()
	var queued, capped atomic.Int32
	var wg sync.WaitGroup
	for range 10 {
		wg.Go(func() {
			_, err := s.QueueNotification(context.Background(), domain.Notification{Title: "t", Body: "b", SendAfter: now, CreatedAt: now}, 3)
			switch {
			case err == nil:
				queued.Add(1)
			case errors.Is(err, domain.ErrNotificationCapReached):
				capped.Add(1)
			default:
				t.Errorf("queue: %v", err)
			}
		})
	}
	wg.Wait()
	if queued.Load() != 3 || capped.Load() != 7 {
		t.Fatalf("queued %d, capped %d; want 3 and 7", queued.Load(), capped.Load())
	}
}

func TestContextSnapshotIsIdempotent(t *testing.T) {
	s := openTestStore(t)
	ctx := context.Background()
	for range 2 {
		if err := s.SaveContextSnapshot(ctx, "h1", "<presence/>"); err != nil {
			t.Fatalf("save: %v", err)
		}
	}
	var n int
	if err := s.db.QueryRow(`SELECT COUNT(*) FROM context_snapshots`).Scan(&n); err != nil || n != 1 {
		t.Fatalf("snapshots = %d err=%v", n, err)
	}
}

func TestCountWakesSince(t *testing.T) {
	s := openTestStore(t)
	ctx := context.Background()
	if err := s.CreateRun(ctx, core.RunCreateParams{RunID: "run_w", Input: "wake"}); err != nil {
		t.Fatal(err)
	}
	before := time.Now().UTC().Add(-time.Second)
	for range 2 {
		if _, err := s.AppendEvent(ctx, "run_w", domain.EventWakeFired, map[string]any{"memory_id": 1}); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := s.AppendEvent(ctx, "run_w", "run.started", map[string]any{}); err != nil {
		t.Fatal(err)
	}
	if n, err := s.CountWakesSince(ctx, before); err != nil || n != 2 {
		t.Fatalf("wakes = %d err=%v", n, err)
	}
	if n, _ := s.CountWakesSince(ctx, time.Now().UTC().Add(time.Hour)); n != 0 {
		t.Fatalf("future window counted %d", n)
	}
}
