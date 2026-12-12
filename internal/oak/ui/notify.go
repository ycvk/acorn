package ui

import (
	"context"

	"github.com/egoist/mygo"

	"github.com/ycvk/acorn/internal/oak/notify"
)

// Notifier shows the owner's notifications in the system's Notification
// Center.
type Notifier struct{}

// Send implements notify.Pusher. A notification's ID is its thread's,
// then the pending action or run it is about, so that each stays and a
// click names its thread.
func (Notifier) Send(ctx context.Context, msg notify.Message) error {
	about := msg.ActionID
	if about == "" {
		about = msg.RunID
	}
	return mygo.NewNotification(mygo.NotificationOptions{
		ID:    msg.ThreadID + "/" + about,
		Group: msg.ThreadID,
		Title: msg.Title,
		Body:  msg.Body,
	}).ShowContext(ctx)
}
