package store

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/ycvk/acorn/internal/core"
	"github.com/ycvk/acorn/internal/oak/domain"
	kernel "github.com/ycvk/acorn/internal/store"
)

const threadViewColumns = `view_id, session_id, run_id, title, catalog, components_json, data_json, source, created_at, updated_at, pinned_at`

// prefixedThreadViewColumns names the columns for queries that join sessions.
var prefixedThreadViewColumns = "thread_views." + strings.ReplaceAll(threadViewColumns, ", ", ", thread_views.")

const threadViewActionColumns = `view_id, action_key, session_id, component_id, scope_json, name, selected_json, context_json, message_id, created_at`

// SaveThreadView stores a view a run showed in a thread.
func (s *Store) SaveThreadView(ctx context.Context, in domain.ThreadViewWrite) (domain.ThreadView, error) {
	switch {
	case strings.TrimSpace(in.RunID) == "":
		return domain.ThreadView{}, errors.New("a thread view needs its run_id")
	case strings.TrimSpace(in.Title) == "" || strings.TrimSpace(in.Catalog) == "":
		return domain.ThreadView{}, errors.New("a thread view needs its title and catalog")
	case len(in.Components) == 0 || len(in.Data) == 0:
		return domain.ThreadView{}, errors.New("a thread view needs its components and data")
	}
	var sessions int
	if err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM sessions WHERE session_id = ?`, in.SessionID).Scan(&sessions); err != nil {
		return domain.ThreadView{}, fmt.Errorf("check thread %s: %w", in.SessionID, err)
	}
	if sessions == 0 {
		return domain.ThreadView{}, fmt.Errorf("%w: %s", core.ErrSessionNotFound, in.SessionID)
	}
	var raw [16]byte
	if _, err := rand.Read(raw[:]); err != nil {
		return domain.ThreadView{}, fmt.Errorf("thread view id: %w", err)
	}
	now := time.Now().UTC()
	view := domain.ThreadView{
		ID:         "view_" + hex.EncodeToString(raw[:]),
		SessionID:  in.SessionID,
		RunID:      strings.TrimSpace(in.RunID),
		Title:      in.Title,
		Catalog:    in.Catalog,
		Components: in.Components,
		Data:       in.Data,
		Source:     strings.TrimSpace(in.Source),
		CreatedAt:  now,
		UpdatedAt:  now,
	}
	if _, err := s.db.ExecContext(ctx, `INSERT INTO thread_views (`+threadViewColumns+`) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, '')`,
		view.ID, view.SessionID, view.RunID, view.Title, view.Catalog, string(view.Components), string(view.Data), view.Source, kernel.FormatTimestamp(view.CreatedAt), kernel.FormatTimestamp(view.UpdatedAt)); err != nil {
		return domain.ThreadView{}, fmt.Errorf("save thread view: %w", err)
	}
	return view, nil
}

// UpdateThreadView replaces the title, components and data of a view in the
// thread. The actions the owner already sent stay.
func (s *Store) UpdateThreadView(ctx context.Context, in domain.ThreadViewUpdate) (domain.ThreadView, error) {
	if strings.TrimSpace(in.Title) == "" || len(in.Components) == 0 || len(in.Data) == 0 {
		return domain.ThreadView{}, errors.New("a thread view update needs a title, components and data")
	}
	result, err := s.db.ExecContext(ctx, `UPDATE thread_views SET title = ?, components_json = ?, data_json = ?, updated_at = ? WHERE view_id = ? AND session_id = ?`,
		in.Title, string(in.Components), string(in.Data), kernel.FormatTimestamp(time.Now().UTC()), in.ViewID, in.SessionID)
	if err != nil {
		return domain.ThreadView{}, fmt.Errorf("update thread view %s: %w", in.ViewID, err)
	}
	updated, err := result.RowsAffected()
	if err != nil {
		return domain.ThreadView{}, fmt.Errorf("update thread view %s: %w", in.ViewID, err)
	}
	if updated == 0 {
		return domain.ThreadView{}, fmt.Errorf("%w: %s in thread %s", domain.ErrThreadViewNotFound, in.ViewID, in.SessionID)
	}
	return s.ThreadView(ctx, in.SessionID, in.ViewID)
}

// PinThreadView pins a view of the thread to the now page. A view already
// pinned keeps its place.
func (s *Store) PinThreadView(ctx context.Context, sessionID, viewID string) (domain.ThreadView, error) {
	return s.setThreadViewPin(ctx, sessionID, viewID, `CASE WHEN pinned_at = '' THEN ? ELSE pinned_at END`, kernel.FormatTimestamp(time.Now().UTC()))
}

// UnpinThreadView takes a view of the thread off the now page; the view stays
// in its conversation.
func (s *Store) UnpinThreadView(ctx context.Context, sessionID, viewID string) (domain.ThreadView, error) {
	return s.setThreadViewPin(ctx, sessionID, viewID, `?`, "")
}

func (s *Store) setThreadViewPin(ctx context.Context, sessionID, viewID, value, at string) (domain.ThreadView, error) {
	result, err := s.db.ExecContext(ctx, `UPDATE thread_views SET pinned_at = `+value+` WHERE view_id = ? AND session_id = ?`, at, viewID, sessionID)
	if err != nil {
		return domain.ThreadView{}, fmt.Errorf("pin thread view %s: %w", viewID, err)
	}
	changed, err := result.RowsAffected()
	if err != nil {
		return domain.ThreadView{}, fmt.Errorf("pin thread view %s: %w", viewID, err)
	}
	if changed == 0 {
		return domain.ThreadView{}, fmt.Errorf("%w: %s in thread %s", domain.ErrThreadViewNotFound, viewID, sessionID)
	}
	return s.ThreadView(ctx, sessionID, viewID)
}

// Panels lists the views pinned to the now page in the order they were
// pinned, each with its actions and its conversation's title.
func (s *Store) Panels(ctx context.Context) ([]domain.Panel, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT `+prefixedThreadViewColumns+`, sessions.title FROM thread_views
		JOIN sessions ON sessions.session_id = thread_views.session_id
		WHERE thread_views.pinned_at <> '' ORDER BY thread_views.pinned_at, thread_views.view_id`)
	if err != nil {
		return nil, fmt.Errorf("list panels: %w", err)
	}
	panels := []domain.Panel{}
	err = scanRows(rows, func(scan func(...any) error) error {
		var title string
		view, err := scanThreadView(func(dest ...any) error { return scan(append(dest, &title)...) })
		if err != nil {
			return err
		}
		panels = append(panels, domain.Panel{View: view, ThreadTitle: title})
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("list panels: %w", err)
	}
	actions, err := s.viewActionsWhere(ctx, `view_id IN (SELECT view_id FROM thread_views WHERE pinned_at <> '')`)
	if err != nil {
		return nil, err
	}
	byView := map[string][]domain.ViewAction{}
	for _, action := range actions {
		byView[action.ViewID] = append(byView[action.ViewID], action)
	}
	for i := range panels {
		panels[i].View.Actions = byView[panels[i].View.ID]
	}
	return panels, nil
}

// FedPanels lists the pinned views whose data the trigger source replaces.
func (s *Store) FedPanels(ctx context.Context, source string) ([]domain.ThreadView, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT `+threadViewColumns+` FROM thread_views WHERE source = ? AND pinned_at <> '' ORDER BY pinned_at, view_id`, source)
	if err != nil {
		return nil, fmt.Errorf("list panels fed by %s: %w", source, err)
	}
	views := []domain.ThreadView{}
	err = scanRows(rows, func(scan func(...any) error) error {
		view, err := scanThreadView(scan)
		if err != nil {
			return err
		}
		views = append(views, view)
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("list panels fed by %s: %w", source, err)
	}
	return views, nil
}

// FeedThreadView replaces the data of a pinned view with data checked against
// components. It reports false and changes nothing when the view meanwhile
// got other components, was unpinned or deleted.
func (s *Store) FeedThreadView(ctx context.Context, viewID string, components, data json.RawMessage) (bool, error) {
	if len(data) == 0 {
		return false, errors.New("a thread view feed needs its data")
	}
	result, err := s.db.ExecContext(ctx, `UPDATE thread_views SET data_json = ?, updated_at = ? WHERE view_id = ? AND components_json = ? AND pinned_at <> ''`,
		string(data), kernel.FormatTimestamp(time.Now().UTC()), viewID, string(components))
	if err != nil {
		return false, fmt.Errorf("feed thread view %s: %w", viewID, err)
	}
	changed, err := result.RowsAffected()
	if err != nil {
		return false, fmt.Errorf("feed thread view %s: %w", viewID, err)
	}
	return changed == 1, nil
}

// ThreadView loads a view of the thread with the actions sent from it.
func (s *Store) ThreadView(ctx context.Context, sessionID, viewID string) (domain.ThreadView, error) {
	row := s.db.QueryRowContext(ctx, `SELECT `+threadViewColumns+` FROM thread_views WHERE view_id = ? AND session_id = ?`, viewID, sessionID)
	view, err := scanThreadView(row.Scan)
	if errors.Is(err, sql.ErrNoRows) {
		return domain.ThreadView{}, fmt.Errorf("%w: %s in thread %s", domain.ErrThreadViewNotFound, viewID, sessionID)
	}
	if err != nil {
		return domain.ThreadView{}, fmt.Errorf("load thread view %s: %w", viewID, err)
	}
	actions, err := s.ViewActions(ctx, sessionID)
	if err != nil {
		return domain.ThreadView{}, err
	}
	for _, action := range actions {
		if action.ViewID == view.ID {
			view.Actions = append(view.Actions, action)
		}
	}
	return view, nil
}

// ThreadViews lists a thread's views, oldest first, each with the actions
// sent from it.
func (s *Store) ThreadViews(ctx context.Context, sessionID string) ([]domain.ThreadView, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT `+threadViewColumns+` FROM thread_views WHERE session_id = ? ORDER BY created_at, view_id`, sessionID)
	if err != nil {
		return nil, fmt.Errorf("list thread views: %w", err)
	}
	views := []domain.ThreadView{}
	err = scanRows(rows, func(scan func(...any) error) error {
		view, err := scanThreadView(scan)
		if err != nil {
			return err
		}
		views = append(views, view)
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("list thread views: %w", err)
	}
	actions, err := s.ViewActions(ctx, sessionID)
	if err != nil {
		return nil, err
	}
	byView := map[string][]domain.ViewAction{}
	for _, action := range actions {
		byView[action.ViewID] = append(byView[action.ViewID], action)
	}
	for i := range views {
		views[i].Actions = byView[views[i].ID]
	}
	return views, nil
}

func scanThreadView(scan func(...any) error) (domain.ThreadView, error) {
	var view domain.ThreadView
	var components, data, created, updated, pinned string
	if err := scan(&view.ID, &view.SessionID, &view.RunID, &view.Title, &view.Catalog, &components, &data, &view.Source, &created, &updated, &pinned); err != nil {
		return domain.ThreadView{}, err
	}
	var err error
	if view.CreatedAt, err = kernel.ParseTimestamp(created, "thread_views.created_at"); err != nil {
		return domain.ThreadView{}, err
	}
	if view.UpdatedAt, err = kernel.ParseTimestamp(updated, "thread_views.updated_at"); err != nil {
		return domain.ThreadView{}, err
	}
	if pinned != "" {
		if view.PinnedAt, err = kernel.ParseTimestamp(pinned, "thread_views.pinned_at"); err != nil {
			return domain.ThreadView{}, err
		}
	}
	view.Components, view.Data = []byte(components), []byte(data)
	return view, nil
}

// SendViewAction records an action of a view together with the owner's
// message saying its text, in one transaction. An action already sent adds
// no message: it fails with ErrViewActionTaken once its message has a run,
// and before that, when the run that should take the message never started,
// it returns the action and its message again, so the press starts it.
func (s *Store) SendViewAction(ctx context.Context, in domain.ViewActionWrite) (core.SessionMessageRecord, domain.ViewAction, error) {
	switch {
	case strings.TrimSpace(in.Text) == "":
		return core.SessionMessageRecord{}, domain.ViewAction{}, errors.New("a view action needs the text of the owner's message")
	case in.Key == "" || in.ComponentID == "" || in.Name == "":
		return core.SessionMessageRecord{}, domain.ViewAction{}, errors.New("a view action needs its key, component and name")
	}
	scope, err := json.Marshal(append([]int{}, in.Scope...))
	if err != nil {
		return core.SessionMessageRecord{}, domain.ViewAction{}, fmt.Errorf("view action scope: %w", err)
	}
	selected, err := json.Marshal(append([]domain.ViewOption{}, in.Selected...))
	if err != nil {
		return core.SessionMessageRecord{}, domain.ViewAction{}, fmt.Errorf("view action options: %w", err)
	}
	carried := in.Context
	if len(carried) == 0 {
		carried = json.RawMessage(`{}`)
	}
	now := time.Now().UTC()
	message := core.SessionMessageRecord{SessionID: in.SessionID, Role: "user", Content: strings.TrimSpace(in.Text), CreatedAt: now}
	var sentBefore *domain.ViewAction
	err = s.Transaction(ctx, func(tx *sql.Tx) error {
		var views int
		if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM thread_views WHERE view_id = ? AND session_id = ?`, in.ViewID, in.SessionID).Scan(&views); err != nil {
			return err
		}
		if views == 0 {
			return fmt.Errorf("%w: %s in thread %s", domain.ErrThreadViewNotFound, in.ViewID, in.SessionID)
		}
		earlier, err := viewActionsIn(ctx, tx, `view_id = ? AND action_key = ?`, in.ViewID, in.Key)
		if err != nil {
			return err
		}
		if len(earlier) > 0 {
			var created string
			if err := tx.QueryRowContext(ctx, `SELECT turn_index, content, run_id, created_at FROM session_messages WHERE id = ?`, earlier[0].MessageID).Scan(&message.TurnIndex, &message.Content, &message.RunID, &created); err != nil {
				return fmt.Errorf("message of view action %s: %w", in.Key, err)
			}
			if message.RunID != "" {
				return fmt.Errorf("%w: %s of %s", domain.ErrViewActionTaken, in.Key, in.ViewID)
			}
			message.ID = earlier[0].MessageID
			if message.CreatedAt, err = kernel.ParseTimestamp(created, "session_messages.created_at"); err != nil {
				return err
			}
			sentBefore = &earlier[0]
			return nil
		}
		if err := kernel.AppendUnboundMessage(ctx, tx, &message); err != nil {
			return err
		}
		_, err = tx.ExecContext(ctx, `INSERT INTO thread_view_actions (`+threadViewActionColumns+`) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
			in.ViewID, in.Key, in.SessionID, in.ComponentID, string(scope), in.Name, string(selected), string(carried), message.ID, kernel.FormatTimestamp(now))
		return err
	})
	if err != nil {
		return core.SessionMessageRecord{}, domain.ViewAction{}, fmt.Errorf("send view action %s: %w", in.Key, err)
	}
	if sentBefore != nil {
		return message, *sentBefore, nil
	}
	action := domain.ViewAction{
		ViewID: in.ViewID, SessionID: in.SessionID, Key: in.Key, ComponentID: in.ComponentID, Scope: append([]int{}, in.Scope...),
		Name: in.Name, Selected: append([]domain.ViewOption{}, in.Selected...), Context: carried, MessageID: message.ID, CreatedAt: now,
	}
	return message, action, nil
}

// ViewActions lists the actions sent from a thread's views, oldest first.
func (s *Store) ViewActions(ctx context.Context, sessionID string) ([]domain.ViewAction, error) {
	return s.viewActionsWhere(ctx, `session_id = ?`, sessionID)
}

func (s *Store) viewActionsWhere(ctx context.Context, where string, args ...any) ([]domain.ViewAction, error) {
	return viewActionsIn(ctx, s.db, where, args...)
}

func viewActionsIn(ctx context.Context, q kernel.Querier, where string, args ...any) ([]domain.ViewAction, error) {
	rows, err := q.QueryContext(ctx, `SELECT `+threadViewActionColumns+` FROM thread_view_actions WHERE `+where+` ORDER BY created_at, message_id`, args...)
	if err != nil {
		return nil, fmt.Errorf("list view actions: %w", err)
	}
	var actions []domain.ViewAction
	err = scanRows(rows, func(scan func(...any) error) error {
		var action domain.ViewAction
		var scope, selected, carried, created string
		if err := scan(&action.ViewID, &action.Key, &action.SessionID, &action.ComponentID, &scope, &action.Name, &selected, &carried, &action.MessageID, &created); err != nil {
			return err
		}
		if err := json.Unmarshal([]byte(scope), &action.Scope); err != nil {
			return fmt.Errorf("thread_view_actions.scope_json: %w", err)
		}
		if err := json.Unmarshal([]byte(selected), &action.Selected); err != nil {
			return fmt.Errorf("thread_view_actions.selected_json: %w", err)
		}
		at, err := kernel.ParseTimestamp(created, "thread_view_actions.created_at")
		if err != nil {
			return err
		}
		action.Context, action.CreatedAt = []byte(carried), at
		actions = append(actions, action)
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("list view actions: %w", err)
	}
	return actions, nil
}
