package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/ycvk/acorn/internal/oak/domain"
)

// pushInstallationsTable is the table registerPushByInstallation adds; each
// row held the Firebase installation ID FCM delivered a device's pushes to.
const pushInstallationsTable = `CREATE TABLE IF NOT EXISTS push_installations (
    device_id TEXT PRIMARY KEY,
    fid TEXT NOT NULL,
    updated_at TEXT NOT NULL
);`

// registerPushByInstallation (17 to 18) replaces push_tokens with
// push_installations. FCM addresses an app by its Firebase installation ID,
// which a registration token is not, so the tokens are dropped; each app
// registers its installation ID again when it next starts.
func registerPushByInstallation(ctx context.Context, tx *sql.Tx) error {
	for _, statement := range []string{`DROP TABLE push_tokens`, pushInstallationsTable} {
		if _, err := tx.ExecContext(ctx, statement); err != nil {
			return err
		}
	}
	return nil
}

const notificationColumns = `id, title, body, thread_id, run_id, action_id, browser_url, status, send_after, error_text, created_at, sent_at`

func (s *Store) QueueNotification(ctx context.Context, n domain.Notification, perHour int) (domain.Notification, error) {
	if strings.TrimSpace(n.Title) == "" || strings.TrimSpace(n.Body) == "" {
		return domain.Notification{}, errors.New("queue notification: title and body are required")
	}
	if n.SendAfter.IsZero() {
		return domain.Notification{}, errors.New("queue notification: send_after is required")
	}
	if n.CreatedAt.IsZero() {
		return domain.Notification{}, errors.New("queue notification: created_at is required")
	}
	n.Status = domain.NotificationQueued
	result, err := s.db.ExecContext(ctx,
		`INSERT INTO notifications(title, body, thread_id, run_id, action_id, browser_url, status, send_after, created_at)
		 SELECT ?, ?, ?, ?, ?, ?, ?, ?, ? WHERE (SELECT COUNT(*) FROM notifications WHERE created_at >= ?) < ?`,
		n.Title, n.Body, n.ThreadID, n.RunID, n.ActionID, n.BrowserURL, string(n.Status), formatTimestamp(n.SendAfter), formatTimestamp(n.CreatedAt),
		formatTimestamp(n.CreatedAt.Add(-time.Hour)), perHour)
	if err != nil {
		return domain.Notification{}, fmt.Errorf("queue notification: %w", err)
	}
	inserted, err := result.RowsAffected()
	if err != nil {
		return domain.Notification{}, fmt.Errorf("queue notification: %w", err)
	}
	if inserted == 0 {
		return domain.Notification{}, domain.ErrNotificationCapReached
	}
	if n.ID, err = result.LastInsertId(); err != nil {
		return domain.Notification{}, fmt.Errorf("queue notification id: %w", err)
	}
	return n, nil
}

func (s *Store) ListDueNotifications(ctx context.Context, now time.Time) ([]domain.Notification, error) {
	rows, err := s.db.QueryContext(ctx,
		`SELECT `+notificationColumns+` FROM notifications WHERE status = ? AND send_after <= ? ORDER BY send_after ASC, id ASC`,
		string(domain.NotificationQueued), formatTimestamp(now))
	if err != nil {
		return nil, fmt.Errorf("list due notifications: %w", err)
	}
	var out []domain.Notification
	err = scanRows(rows, func(scan func(...any) error) error {
		var (
			n                          domain.Notification
			status, sendAfter, created string
			sentAt                     string
		)
		if err := scan(&n.ID, &n.Title, &n.Body, &n.ThreadID, &n.RunID, &n.ActionID, &n.BrowserURL, &status, &sendAfter, &n.Error, &created, &sentAt); err != nil {
			return err
		}
		n.Status = domain.NotificationStatus(status)
		var err error
		if n.SendAfter, err = parseTimestamp(sendAfter, "notifications.send_after"); err != nil {
			return err
		}
		if n.CreatedAt, err = parseTimestamp(created, "notifications.created_at"); err != nil {
			return err
		}
		if n.SentAt, err = parseOptionalTime(sentAt, "notifications.sent_at"); err != nil {
			return err
		}
		out = append(out, n)
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("list due notifications: %w", err)
	}
	return out, nil
}

func (s *Store) FinishNotification(ctx context.Context, id int64, status domain.NotificationStatus, errText string, at time.Time) error {
	switch status {
	case domain.NotificationSent, domain.NotificationFailed, domain.NotificationDropped:
	default:
		return fmt.Errorf("finish notification %d: unsupported status %q", id, status)
	}
	result, err := s.db.ExecContext(ctx,
		`UPDATE notifications SET status = ?, error_text = ?, sent_at = ? WHERE id = ?`,
		string(status), errText, formatTimestamp(at), id)
	if err != nil {
		return fmt.Errorf("finish notification %d: %w", id, err)
	}
	affected, err := result.RowsAffected()
	if err != nil {
		return fmt.Errorf("finish notification %d rows affected: %w", id, err)
	}
	if affected == 0 {
		return fmt.Errorf("finish notification %d: not found", id)
	}
	return nil
}

// RunNotifiedOwner reports whether a run pushed something of its own to the
// owner; the pushes that announce its pending actions do not count.
func (s *Store) RunNotifiedOwner(ctx context.Context, runID string) (bool, error) {
	var notified bool
	if err := s.db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM notifications WHERE run_id = ? AND action_id = '')`, runID).Scan(&notified); err != nil {
		return false, fmt.Errorf("notifications of run %s: %w", runID, err)
	}
	return notified, nil
}
