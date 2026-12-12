// Package notify records owner notifications, holds them through quiet
// hours and the hourly cap, and hands them to a Pusher.
package notify

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/ycvk/acorn/internal/core"
	"github.com/ycvk/acorn/internal/oak/domain"
)

// Message is one notification to the owner. ThreadID and RunID name the
// conversation it comes from, and BrowserURL a page in the agent's browser.
// A message with ActionID announces a pending action.
type Message struct {
	Title      string
	Body       string
	ThreadID   string
	RunID      string
	ActionID   string
	BrowserURL string
}

// Pusher shows one message to the owner.
type Pusher interface {
	Send(ctx context.Context, msg Message) error
}

// quietEnd returns when the quiet window q containing t ends, and whether t
// is inside a quiet window at all.
func quietEnd(q domain.QuietHours, t time.Time) (time.Time, bool) {
	if q.Start == q.End {
		return time.Time{}, false
	}
	midnight := core.Midnight(t, t.Location())
	offset := t.Sub(midnight)
	switch {
	case q.Start < q.End && offset >= q.Start && offset < q.End:
		return midnight.Add(q.End), true
	case q.Start > q.End && offset >= q.Start:
		return midnight.AddDate(0, 0, 1).Add(q.End), true
	case q.Start > q.End && offset < q.End:
		return midnight.Add(q.End), true
	}
	return time.Time{}, false
}

// PendingActionReader reads the decision a pending action push asks for.
type PendingActionReader interface {
	LoadPendingAction(ctx context.Context, actionID string) (*core.PendingActionRecord, error)
}

// SenderConfig holds the sender's dependencies; every field is required.
// Each notification reads the owner's time zone, quiet hours and hourly cap
// from Settings.
type SenderConfig struct {
	Store    domain.NotificationStore
	Actions  PendingActionReader
	Pusher   Pusher
	Clock    func() time.Time
	Settings domain.SettingsReader
}

// Sender records every notification and delivers it now or, inside quiet
// hours, when the quiet window ends.
type Sender struct {
	cfg SenderConfig
}

func NewSender(cfg SenderConfig) (*Sender, error) {
	switch {
	case cfg.Store == nil:
		return nil, errors.New("notify sender: Store is required")
	case cfg.Actions == nil:
		return nil, errors.New("notify sender: Actions is required")
	case cfg.Pusher == nil:
		return nil, errors.New("notify sender: Pusher is required")
	case cfg.Clock == nil:
		return nil, errors.New("notify sender: Clock is required")
	case cfg.Settings == nil:
		return nil, errors.New("notify sender: Settings is required")
	}
	return &Sender{cfg: cfg}, nil
}

// Notify enforces the hourly cap, then sends n now or queues it until quiet
// hours end. The returned
// notification carries the resulting status.
func (s *Sender) Notify(ctx context.Context, n domain.Notification) (domain.Notification, error) {
	return s.notify(ctx, n, false)
}

// NotifyAwaited is Notify for something the owner is waiting for: quiet
// hours do not hold it.
func (s *Sender) NotifyAwaited(ctx context.Context, n domain.Notification) (domain.Notification, error) {
	return s.notify(ctx, n, true)
}

func (s *Sender) notify(ctx context.Context, n domain.Notification, awaited bool) (domain.Notification, error) {
	settings, err := s.cfg.Settings.Settings(ctx)
	if err != nil {
		return domain.Notification{}, err
	}
	now := s.cfg.Clock()
	n.CreatedAt = now
	n.SendAfter = now
	end, quiet := quietEnd(settings.QuietHours, now.In(settings.Location))
	quiet = quiet && !awaited
	if quiet {
		n.SendAfter = end
	}
	queued, err := s.cfg.Store.QueueNotification(ctx, n, settings.MaxPushesPerHour)
	if errors.Is(err, domain.ErrNotificationCapReached) {
		return domain.Notification{}, fmt.Errorf("%w (%d per hour)", err, settings.MaxPushesPerHour)
	}
	if err != nil {
		return domain.Notification{}, err
	}
	if quiet {
		return queued, nil
	}
	return s.deliver(ctx, queued)
}

// FlushDue delivers queued notifications whose time has come. A push for a
// pending action the owner already decided is dropped.
func (s *Sender) FlushDue(ctx context.Context) error {
	due, err := s.cfg.Store.ListDueNotifications(ctx, s.cfg.Clock())
	if err != nil {
		return err
	}
	var errs []error
	for _, n := range due {
		decided, err := s.decided(ctx, n)
		if err != nil {
			errs = append(errs, fmt.Errorf("notification %d: %w", n.ID, err))
			continue
		}
		if decided != "" {
			if err := s.cfg.Store.FinishNotification(ctx, n.ID, domain.NotificationDropped, decided, s.cfg.Clock()); err != nil {
				errs = append(errs, fmt.Errorf("notification %d: %w", n.ID, err))
			}
			continue
		}
		if _, err := s.deliver(ctx, n); err != nil {
			errs = append(errs, fmt.Errorf("notification %d: %w", n.ID, err))
		}
	}
	return errors.Join(errs...)
}

// decided says why n no longer needs delivering: the pending action it asks
// about has been decided. It returns "" for a push that still applies.
func (s *Sender) decided(ctx context.Context, n domain.Notification) (string, error) {
	if n.ActionID == "" {
		return "", nil
	}
	action, err := s.cfg.Actions.LoadPendingAction(ctx, n.ActionID)
	if err != nil {
		return "", err
	}
	if action.Status == core.PendingActionStatusPending {
		return "", nil
	}
	return fmt.Sprintf("pending action %s is %s", action.ActionID, action.Status), nil
}

// message is what the pusher shows for n.
func message(n domain.Notification) Message {
	return Message{Title: n.Title, Body: n.Body, ThreadID: n.ThreadID, RunID: n.RunID, ActionID: n.ActionID, BrowserURL: n.BrowserURL}
}

// deliver hands n to the pusher and records whether it went out.
func (s *Sender) deliver(ctx context.Context, n domain.Notification) (domain.Notification, error) {
	err := s.cfg.Pusher.Send(ctx, message(n))
	now := s.cfg.Clock()
	if err != nil {
		if finishErr := s.cfg.Store.FinishNotification(ctx, n.ID, domain.NotificationFailed, flatten(err), now); finishErr != nil {
			return domain.Notification{}, errors.Join(err, finishErr)
		}
		return domain.Notification{}, err
	}
	if err := s.cfg.Store.FinishNotification(ctx, n.ID, domain.NotificationSent, "", now); err != nil {
		return domain.Notification{}, err
	}
	n.Status, n.SentAt = domain.NotificationSent, now
	return n, nil
}

func flatten(err error) string {
	if err == nil {
		return ""
	}
	return strings.ReplaceAll(err.Error(), "\n", "; ")
}
