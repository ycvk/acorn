package store

import (
	"context"
	"encoding/json"
	"errors"
	"testing"

	"github.com/ycvk/acorn/internal/core"
	"github.com/ycvk/acorn/internal/oak/domain"
)

func TestThreadViewsAreListedOldestFirstAndLeaveWithTheirThread(t *testing.T) {
	ctx := context.Background()
	s, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	for _, id := range []string{"eino", "other"} {
		if _, err := s.CreateSession(ctx, id, id); err != nil {
			t.Fatal(err)
		}
	}
	write := func(session, title string) domain.ThreadView {
		t.Helper()
		view, err := s.SaveThreadView(ctx, domain.ThreadViewWrite{
			SessionID:  session,
			RunID:      "run_1",
			Title:      title,
			Catalog:    "acorn.views.v1",
			Components: json.RawMessage(`[{"component":"Text","id":"root","text":{"path":"/v"}}]`),
			Data:       json.RawMessage(`{"v":"五个版本"}`),
		})
		if err != nil {
			t.Fatal(err)
		}
		return view
	}
	first := write("eino", "first")
	second := write("eino", "second")
	elsewhere := write("other", "elsewhere")

	views, err := s.ThreadViews(ctx, "eino")
	if err != nil {
		t.Fatal(err)
	}
	if len(views) != 2 || views[0].ID != first.ID || views[1].ID != second.ID {
		t.Fatalf("views = %+v", views)
	}
	if string(views[0].Data) != `{"v":"五个版本"}` || views[0].RunID != "run_1" || views[0].Catalog != "acorn.views.v1" || !views[0].CreatedAt.Equal(first.CreatedAt) {
		t.Fatalf("stored view = %+v", views[0])
	}

	if _, err := s.SaveThreadView(ctx, domain.ThreadViewWrite{SessionID: "missing", RunID: "run_1", Title: "t", Catalog: "c", Components: json.RawMessage(`[]`), Data: json.RawMessage(`{}`)}); !errors.Is(err, core.ErrSessionNotFound) {
		t.Fatalf("missing thread err = %v", err)
	}
	if _, err := s.SaveThreadView(ctx, domain.ThreadViewWrite{SessionID: "eino", Title: "t", Catalog: "c", Components: json.RawMessage(`[]`), Data: json.RawMessage(`{}`)}); err == nil {
		t.Fatal("a view without its run was saved")
	}

	// The owner presses a button once; the action comes with their message.
	press := domain.ViewActionWrite{ViewID: first.ID, SessionID: "eino", Key: "save/1", ComponentID: "save", Scope: []int{1}, Name: "save_note",
		Text: "整理成笔记", Selected: []domain.ViewOption{{ID: "a", Label: "写摘要"}}, Context: json.RawMessage(`{"url":"https://example.com"}`)}
	message, action, err := s.SendViewAction(ctx, press)
	if err != nil {
		t.Fatal(err)
	}
	if message.Content != "整理成笔记" || message.Role != "user" || message.ID == 0 || action.MessageID != message.ID || action.Key != "save/1" {
		t.Fatalf("message = %+v action = %+v", message, action)
	}
	// Its run never started, so the press is taken again, with the same
	// message, for the run to start this time.
	again, againAction, err := s.SendViewAction(ctx, press)
	if err != nil || again.ID != message.ID || again.Content != "整理成笔记" || again.TurnIndex != message.TurnIndex || againAction.Key != "save/1" || againAction.MessageID != message.ID {
		t.Fatalf("press while its run never started = %+v %+v, %v", again, againAction, err)
	}
	if err := s.CreateRun(ctx, core.RunCreateParams{RunID: "run_press", SessionID: "eino", TurnIndex: message.TurnIndex, Input: message.Content}); err != nil {
		t.Fatal(err)
	}
	if err := s.BindUserMessageRunIDByID(ctx, message.ID, "run_press"); err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.SendViewAction(ctx, press); !errors.Is(err, domain.ErrViewActionTaken) {
		t.Fatalf("press once its message has a run err = %v, want ErrViewActionTaken", err)
	}
	if _, _, err := s.FinishRun(ctx, core.RunEnd{RunID: "run_press", Status: core.RunStatusSucceeded, Output: "好", Event: "run.completed", Payload: map[string]any{"message": "好"}}); err != nil {
		t.Fatal(err)
	}
	if listed, err := s.ListSessionMessages(ctx, "eino", 50); err != nil || len(listed) != 1 {
		t.Fatalf("messages after three presses = %+v, %v", listed, err)
	}
	if _, _, err := s.SendViewAction(ctx, domain.ViewActionWrite{ViewID: elsewhere.ID, SessionID: "eino", Key: "x", ComponentID: "x", Name: "x", Text: "x"}); !errors.Is(err, domain.ErrThreadViewNotFound) {
		t.Fatalf("a view of another thread err = %v", err)
	}

	// Replacing the view's content keeps what the owner already sent.
	updated, err := s.UpdateThreadView(ctx, domain.ThreadViewUpdate{SessionID: "eino", ViewID: first.ID, Title: "renamed", Components: first.Components, Data: json.RawMessage(`{"v":"六个版本"}`)})
	if err != nil {
		t.Fatal(err)
	}
	if updated.Title != "renamed" || string(updated.Data) != `{"v":"六个版本"}` || len(updated.Actions) != 1 || updated.Actions[0].Selected[0].Label != "写摘要" || string(updated.Actions[0].Context) != `{"url":"https://example.com"}` {
		t.Fatalf("updated = %+v", updated)
	}
	if _, err := s.UpdateThreadView(ctx, domain.ThreadViewUpdate{SessionID: "other", ViewID: first.ID, Title: "t", Components: first.Components, Data: first.Data}); !errors.Is(err, domain.ErrThreadViewNotFound) {
		t.Fatalf("update from another thread err = %v", err)
	}
	if views, err := s.ThreadViews(ctx, "eino"); err != nil || len(views[0].Actions) != 1 || len(views[1].Actions) != 0 {
		t.Fatalf("views with actions = %+v, %v", views, err)
	}

	if err := s.DeleteThread(ctx, "eino"); err != nil {
		t.Fatal(err)
	}
	if views, err := s.ThreadViews(ctx, "eino"); err != nil || len(views) != 0 {
		t.Fatalf("views of the deleted thread = %+v, %v", views, err)
	}
	if actions, err := s.ViewActions(ctx, "eino"); err != nil || len(actions) != 0 {
		t.Fatalf("actions of the deleted thread = %+v, %v", actions, err)
	}
	if views, err := s.ThreadViews(ctx, "other"); err != nil || len(views) != 1 || views[0].ID != elsewhere.ID {
		t.Fatalf("views of the other thread = %+v, %v", views, err)
	}
}

// TestPinnedViewsArePanelsFedOnlyWhilePinned pins views to the now page, lists
// them as panels with their thread's title, and feeds data only to pinned
// views of the trigger that still have the components the data was checked
// against.
func TestPinnedViewsArePanelsFedOnlyWhilePinned(t *testing.T) {
	ctx := context.Background()
	s, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if _, err := s.CreateSession(ctx, "repos", "仓库版本"); err != nil {
		t.Fatal(err)
	}
	components := json.RawMessage(`[{"component":"Text","id":"root","text":{"path":"/v"}}]`)
	write := func(title, source string) domain.ThreadView {
		t.Helper()
		view, err := s.SaveThreadView(ctx, domain.ThreadViewWrite{SessionID: "repos", RunID: "run_1", Title: title, Catalog: "acorn.views.v1",
			Components: components, Data: json.RawMessage(`{"v":"v1.0"}`), Source: source})
		if err != nil {
			t.Fatal(err)
		}
		return view
	}
	fed := write("eino 最新版本", "repo-releases/check")
	plain := write("书单", "")
	unpinned := write("另一个视图", "repo-releases/check")
	if !fed.UpdatedAt.Equal(fed.CreatedAt) || fed.Source != "repo-releases/check" {
		t.Fatalf("saved view = %+v", fed)
	}

	for _, view := range []domain.ThreadView{plain, fed} {
		pinned, err := s.PinThreadView(ctx, "repos", view.ID)
		if err != nil || pinned.PinnedAt.IsZero() {
			t.Fatalf("pin %s = %+v, %v", view.ID, pinned, err)
		}
	}
	first, err := s.PinThreadView(ctx, "repos", plain.ID)
	if err != nil {
		t.Fatal(err)
	}
	panels, err := s.Panels(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(panels) != 2 || panels[0].View.ID != plain.ID || panels[1].View.ID != fed.ID || panels[0].ThreadTitle != "仓库版本" || !panels[0].View.PinnedAt.Equal(first.PinnedAt) {
		t.Fatalf("panels = %+v", panels)
	}
	if _, err := s.PinThreadView(ctx, "other", fed.ID); !errors.Is(err, domain.ErrThreadViewNotFound) {
		t.Fatalf("pin from another thread err = %v", err)
	}

	sources, err := s.FedPanels(ctx, "repo-releases/check")
	if err != nil || len(sources) != 1 || sources[0].ID != fed.ID {
		t.Fatalf("fed panels = %+v, %v", sources, err)
	}
	if ok, err := s.FeedThreadView(ctx, fed.ID, components, json.RawMessage(`{"v":"v1.1"}`)); err != nil || !ok {
		t.Fatalf("feed = %v, %v", ok, err)
	}
	if ok, err := s.FeedThreadView(ctx, unpinned.ID, components, json.RawMessage(`{"v":"v1.1"}`)); err != nil || ok {
		t.Fatalf("feed an unpinned view = %v, %v", ok, err)
	}
	if ok, err := s.FeedThreadView(ctx, fed.ID, json.RawMessage(`[]`), json.RawMessage(`{"v":"v1.2"}`)); err != nil || ok {
		t.Fatalf("feed against other components = %v, %v", ok, err)
	}
	current, err := s.ThreadView(ctx, "repos", fed.ID)
	if err != nil || string(current.Data) != `{"v":"v1.1"}` || !current.UpdatedAt.After(current.CreatedAt) {
		t.Fatalf("fed view = %+v, %v", current, err)
	}

	if unpinnedNow, err := s.UnpinThreadView(ctx, "repos", fed.ID); err != nil || !unpinnedNow.PinnedAt.IsZero() {
		t.Fatalf("unpin = %+v, %v", unpinnedNow, err)
	}
	if sources, err := s.FedPanels(ctx, "repo-releases/check"); err != nil || len(sources) != 0 {
		t.Fatalf("fed panels after unpin = %+v, %v", sources, err)
	}
	if err := s.DeleteThread(ctx, "repos"); err != nil {
		t.Fatal(err)
	}
	if panels, err := s.Panels(ctx); err != nil || len(panels) != 0 {
		t.Fatalf("panels after the thread was deleted = %+v, %v", panels, err)
	}
}

func TestSendViewActionTakesTheNextTurnAndTouchesTheThread(t *testing.T) {
	ctx := context.Background()
	s, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if _, err := s.CreateSession(ctx, "eino", "eino"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.AppendSessionMessage(ctx, "eino", 3, "user", "earlier", ""); err != nil {
		t.Fatal(err)
	}
	view, err := s.SaveThreadView(ctx, domain.ThreadViewWrite{SessionID: "eino", RunID: "run_1", Title: "t", Catalog: "acorn.views.v1",
		Components: json.RawMessage(`[{"component":"Text","id":"root","text":"x"}]`), Data: json.RawMessage(`{}`)})
	if err != nil {
		t.Fatal(err)
	}
	message, _, err := s.SendViewAction(ctx, domain.ViewActionWrite{ViewID: view.ID, SessionID: "eino", Key: "go", ComponentID: "go", Name: "go", Text: "继续"})
	if err != nil {
		t.Fatal(err)
	}
	if message.TurnIndex != 4 || message.SessionID != "eino" {
		t.Fatalf("message = %+v, want turn 4 in eino", message)
	}
	session, err := s.LoadSession(ctx, "eino")
	if err != nil {
		t.Fatal(err)
	}
	if !session.UpdatedAt.Equal(message.CreatedAt) {
		t.Fatalf("thread updated at %v, want the message time %v", session.UpdatedAt, message.CreatedAt)
	}
}
