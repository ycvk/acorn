package wire

import (
	"context"
	"encoding/json"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/ycvk/acorn/acorntest"
)

// TestViewsShowUnderTheReply has the agent get a view rejected with what to
// fix, show the fixed one and reply; the view tools are among the run's
// tools from its first model call. The thread lists the view under the
// reply, the run's events announce it, and deleting the thread deletes it.
func TestViewsShowUnderTheReply(t *testing.T) {
	broken := map[string]any{"title": "eino 最近的版本", "components": []any{
		map[string]any{"id": "root", "component": "Table", "columns": []any{"版本"}, "rows": map[string]any{"path": "/missing"}},
	}}
	fixed := map[string]any{"title": "eino 最近的版本", "components": []any{
		map[string]any{"id": "root", "component": "Column", "children": []any{"table"}},
		map[string]any{"id": "table", "component": "Table", "columns": []any{"版本", "要点"}, "rows": map[string]any{"path": "/releases"}},
	}, "data": map[string]any{"releases": []any{[]any{"v0.9.21", "summarization 可以只清理不压缩"}}}}
	provider := newModel(
		acorntest.Call("broken_view", "show_view", broken),
		acorntest.Call("fixed_view", "show_view", fixed),
		acorntest.Answer("整理成了一张表"),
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
	thread, err := c.threads.CreateThread(ctx, "eino", "")
	if err != nil {
		t.Fatal(err)
	}

	run := sendMessage(t, c, thread.ID, "比较一下 eino 最近几个版本", sendStarted)
	waitRunStatus(t, c, run.Run.ID, "completed")

	if tools := acorntest.Tools(provider.Request(0)); !slices.Contains(tools, "show_view") || !slices.Contains(tools, "update_view") || slices.Contains(tools, "tool_search") {
		t.Fatalf("the run's tools = %v", tools)
	}
	if rejected := toolResult(t, provider.Request(1), "broken_view"); !strings.Contains(rejected, "/missing") || !strings.Contains(rejected, "finds nothing") {
		t.Fatalf("the model saw %q for the broken view", rejected)
	}

	listed := listMessages(t, c, thread.ID)
	if len(listed.Items) != 2 {
		t.Fatalf("messages = %+v", listed.Items)
	}
	reply := listed.Items[1]
	if reply.Content.Text != "整理成了一张表" || len(reply.Views) != 1 {
		t.Fatalf("reply = %+v", reply)
	}
	view := reply.Views[0]
	if view.Title != "eino 最近的版本" || view.Catalog != "acorn.views.v1" || !strings.Contains(string(view.Data), "v0.9.21") || !strings.Contains(string(view.Components), `"component":"Table"`) {
		t.Fatalf("view = %+v (components %s, data %s)", view, view.Components, view.Data)
	}

	detail := runDetail(t, c, run.Run.ID)
	var announced []string
	for _, event := range detail.Events {
		if event.Type != "view.shown" {
			continue
		}
		raw, err := json.Marshal(event.Data)
		if err != nil {
			t.Fatal(err)
		}
		var data struct {
			View struct {
				ID string `json:"id"`
			} `json:"view"`
		}
		if err := json.Unmarshal(raw, &data); err != nil {
			t.Fatal(err)
		}
		announced = append(announced, data.View.ID)
	}
	if len(announced) != 1 || announced[0] != view.ID {
		t.Fatalf("view.shown events announce %v, want [%s]", announced, view.ID)
	}

	deleteThread(t, c, thread.ID)
	if views, err := c.store.ThreadViews(ctx, thread.ID); err != nil || len(views) != 0 {
		t.Fatalf("views after the thread was deleted = %+v, %v", views, err)
	}
}
