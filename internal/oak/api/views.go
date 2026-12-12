package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

	kernel "github.com/ycvk/acorn/internal/api"
	"github.com/ycvk/acorn/internal/core"
	"github.com/ycvk/acorn/internal/oak/domain"
	"github.com/ycvk/acorn/internal/oak/views"
)

// viewStore keeps the views runs showed in a thread and the actions the
// owner sends from them.
type viewStore interface {
	ThreadViews(ctx context.Context, sessionID string) ([]domain.ThreadView, error)
	ThreadView(ctx context.Context, sessionID, viewID string) (domain.ThreadView, error)
	SendViewAction(ctx context.Context, in domain.ViewActionWrite) (core.SessionMessageRecord, domain.ViewAction, error)
	PinThreadView(ctx context.Context, sessionID, viewID string) (domain.ThreadView, error)
	UnpinThreadView(ctx context.Context, sessionID, viewID string) (domain.ThreadView, error)
}

// ViewService shows the views runs showed with the thread's messages, pins
// them to the now page and sends what the owner does in them.
type ViewService struct {
	threads *kernel.ThreadService
	runs    *kernel.RunService
	views   viewStore
}

func NewViewService(threads *kernel.ThreadService, runs *kernel.RunService, views viewStore) (*ViewService, error) {
	if threads == nil || runs == nil || views == nil {
		return nil, errors.New("view service: threads, runs and views are required")
	}
	return &ViewService{threads: threads, runs: runs, views: views}, nil
}

// Message is a thread message with the views the run behind an assistant
// message showed the owner.
type Message struct {
	kernel.Message
	Views []domain.ViewData
}

// ListMessages lists the thread's messages as the threads service does,
// with each run's views on its assistant message. A run that showed views
// but stored no reply gets the assistant message without text the threads
// service gives a run that sent files, after its input and dated by the
// last thing it handed over.
func (s *ViewService) ListMessages(ctx context.Context, threadID string, limit int) ([]Message, error) {
	listed, err := s.threads.ListMessages(ctx, threadID, limit)
	if err != nil {
		return nil, err
	}
	threadViews, err := s.views.ThreadViews(ctx, threadID)
	if err != nil {
		return nil, err
	}
	shown := map[string][]domain.ViewData{}
	for _, view := range threadViews {
		shown[view.RunID] = append(shown[view.RunID], domain.ViewDataOf(view))
	}
	answered := map[string]bool{}
	for _, message := range listed {
		if message.Role == "assistant" && message.RunID != "" {
			answered[message.RunID] = true
		}
	}
	out := make([]Message, 0, len(listed))
	for _, message := range listed {
		views := shown[message.RunID]
		switch {
		case message.Role == "assistant" && message.RunID != "":
			if message.ID == message.RunID && len(views) > 0 && views[len(views)-1].CreatedAt.After(message.CreatedAt) {
				message.CreatedAt = views[len(views)-1].CreatedAt
			}
			out = append(out, Message{Message: message, Views: views})
		case runInput(message) && !answered[message.RunID] && len(views) > 0:
			out = append(out, Message{Message: message}, Message{Message: kernel.UnrepliedRunMessage(message.ThreadID, message.RunID, views[len(views)-1].CreatedAt), Views: views})
		default:
			out = append(out, Message{Message: message})
		}
	}
	return out, nil
}

// runInput reports a message a run started on.
func runInput(message kernel.Message) bool {
	return (message.Role == "user" || message.Role == core.MessageRoleWake) && message.RunID != ""
}

// PinView pins a view of the thread to the now page as a panel.
func (s *ViewService) PinView(ctx context.Context, threadID, viewID string) (domain.ViewData, error) {
	view, err := s.views.PinThreadView(ctx, threadID, viewID)
	if err != nil {
		return domain.ViewData{}, err
	}
	return domain.ViewDataOf(view), nil
}

// UnpinView takes a view off the now page; it stays in its conversation.
func (s *ViewService) UnpinView(ctx context.Context, threadID, viewID string) (domain.ViewData, error) {
	view, err := s.views.UnpinThreadView(ctx, threadID, viewID)
	if err != nil {
		return domain.ViewData{}, err
	}
	return domain.ViewDataOf(view), nil
}

// SendViewAction sends what the owner pressed or chose in a view of the
// thread as their message and starts a run on it. The action is resolved
// against the stored view, and each action of a view is sent once.
func (s *ViewService) SendViewAction(ctx context.Context, threadID, viewID string, req views.ActionRequest) (*ViewActionResult, error) {
	view, err := s.views.ThreadView(ctx, threadID, viewID)
	if err != nil {
		return nil, err
	}
	action, err := views.ResolveAction(view.Components, view.Data, req)
	if err != nil {
		return nil, err
	}
	carried, err := json.Marshal(action.Context)
	if err != nil {
		return nil, fmt.Errorf("view action context: %w", err)
	}
	write := domain.ViewActionWrite{ViewID: view.ID, SessionID: threadID, Key: action.Key, ComponentID: action.ComponentID, Scope: action.Scope, Name: action.Name, Text: action.Text, Context: carried}
	for _, option := range action.Selected {
		write.Selected = append(write.Selected, domain.ViewOption{ID: option.ID, Label: option.Label})
	}
	message, _, err := s.views.SendViewAction(ctx, write)
	if err != nil {
		return nil, err
	}
	run, err := s.runs.StartRun(ctx, message, nil)
	if err != nil {
		return nil, err
	}
	sent, err := s.views.ThreadView(ctx, threadID, viewID)
	if err != nil {
		return nil, err
	}
	return &ViewActionResult{Run: *run, Text: message.Content, View: domain.ViewDataOf(sent)}, nil
}

// ViewActionResult is the run a view action started, the owner's message it
// sent, and the view with the action marked as sent.
type ViewActionResult struct {
	Run  kernel.Run
	Text string
	View domain.ViewData
}
