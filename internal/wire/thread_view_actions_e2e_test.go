package wire

import (
	"context"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/ycvk/acorn/acorntest"
	"github.com/ycvk/acorn/api"
	"github.com/ycvk/acorn/internal/oak/domain"
	"github.com/ycvk/acorn/internal/oak/views"
)

// TestViewActionsComeBackAsTheOwnersMessage has the agent offer a button and
// a choice in a view. The owner presses the button: their message says its
// label, a run starts on it, and the model sees which view and action sent
// it; that run updates the view. The same button cannot be sent twice, and
// actions the view does not offer are refused.
func TestViewActionsComeBackAsTheOwnersMessage(t *testing.T) {
	next := map[string]any{"title": "读完之后", "components": []any{
		map[string]any{"id": "root", "component": "Column", "children": []any{"note", "pick"}},
		map[string]any{"id": "note", "component": "Button", "label": "整理成笔记", "action": map[string]any{"name": "save_note", "context": map[string]any{"url": map[string]any{"path": "/article"}}}},
		map[string]any{"id": "pick", "component": "ChoicePicker", "options": map[string]any{"path": "/next"}, "submit": "就这个", "action": map[string]any{"name": "next_step"}},
	}, "data": map[string]any{
		"article": "https://example.com/long-read",
		"next":    []any{map[string]any{"id": "a", "label": "写摘要"}, map[string]any{"id": "b", "label": "设个提醒"}},
	}}
	provider := newModel(
		acorntest.Call("offer", "show_view", next),
		acorntest.Answer("读完了，接下来想怎么处理？"),
	)
	server := httptest.NewServer(provider)
	defer server.Close()
	cfg := writeTestConfig(t, server.URL, "")
	c, err := NewContainer(context.Background(), cfg, Options{})
	if err != nil {
		t.Fatalf("container: %v", err)
	}
	defer c.Close()
	ctx := context.Background()
	thread, err := c.threads.CreateThread(ctx, "长文", "")
	if err != nil {
		t.Fatal(err)
	}

	first := sendMessage(t, c, thread.ID, "读一下这篇长文", sendStarted)
	waitRunStatus(t, c, first.Run.ID, "completed")
	shownViews, err := c.store.ThreadViews(ctx, thread.ID)
	if err != nil || len(shownViews) != 1 {
		t.Fatalf("views = %+v, %v", shownViews, err)
	}
	viewID := shownViews[0].ID
	// The run the button starts updates the view the first run showed.
	provider.Add(
		acorntest.Call("mark", "update_view", map[string]any{"view_id": viewID, "title": "读完之后（已整理）"}),
		acorntest.Answer("整理好了"),
	)
	runs := c.Services().Views
	press := func(viewID string, req views.ActionRequest) error {
		_, err := runs.SendViewAction(ctx, thread.ID, viewID, req)
		return err
	}

	sent, err := runs.SendViewAction(ctx, thread.ID, viewID, views.ActionRequest{ComponentID: "note"})
	if err != nil {
		t.Fatalf("send view action: %v", err)
	}
	if sent.Text != "整理成笔记" || sent.Run.ID == "" || len(sent.View.Actions) != 1 || sent.View.Actions[0].ComponentID != "note" {
		t.Fatalf("sent = %+v", sent)
	}
	waitRunStatus(t, c, sent.Run.ID, "completed")

	// The model sees the owner's words and, beside them, which view and action sent them.
	input := lastOwnerInput(provider.Request(2))
	for _, want := range []string{"整理成笔记", `[Sent from your view "读完之后" (` + viewID + `) through note: action save_note]`, `Context: {"url":"https://example.com/long-read"}`} {
		if !strings.Contains(input, want) {
			t.Fatalf("model input %q\nwant it to contain %q", input, want)
		}
	}

	wantErr(t, "press the button again", press(viewID, views.ActionRequest{ComponentID: "note"}), domain.ErrViewActionTaken)
	wantErr(t, "press a component that is not there", press(viewID, views.ActionRequest{ComponentID: "delete_everything"}), views.ErrInvalidAction)
	wantErr(t, "choose an option that is not there", press(viewID, views.ActionRequest{ComponentID: "pick", Selected: []string{"z"}}), views.ErrInvalidAction)
	wantErr(t, "choose two options of a single choice", press(viewID, views.ActionRequest{ComponentID: "pick", Selected: []string{"a", "b"}}), views.ErrInvalidAction)
	wantErr(t, "press a button of an unknown view", press("view_00000000000000000000000000000000", views.ActionRequest{ComponentID: "note"}), domain.ErrThreadViewNotFound)

	listed := listMessages(t, c, thread.ID)
	roles := make([]string, len(listed.Items))
	for i, item := range listed.Items {
		roles[i] = item.Role + ":" + item.Content.Text
	}
	if !slices.Equal(roles, []string{"user:读一下这篇长文", "assistant:读完了，接下来想怎么处理？", "user:整理成笔记", "assistant:整理好了"}) {
		t.Fatalf("messages = %v", roles)
	}
	shown := listed.Items[1].Views
	if len(shown) != 1 || shown[0].Title != "读完之后（已整理）" || len(shown[0].Actions) != 1 || shown[0].Actions[0].ComponentID != "note" {
		t.Fatalf("the view as listed = %+v", shown)
	}

	detail := runDetail(t, c, sent.Run.ID)
	if !slices.ContainsFunc(detail.Events, func(e api.RunEvent) bool { return e.Type == "view.updated" }) {
		t.Fatalf("the action's run has no view.updated event: %+v", detail.Events)
	}
}
