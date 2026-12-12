package api

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/ycvk/acorn/internal/core"
	"github.com/ycvk/acorn/internal/oak/domain"
)

// A run's views come with its reply. A run that showed views and stored no
// reply gets the reply without text after its input, with the files it sent,
// dated by the last thing it handed over.
func TestMessagesCarryTheViewsOfTheirRuns(t *testing.T) {
	ctx := context.Background()
	threads, runs, started := testRuns(t, "thread_views")
	db := started.db
	service, err := NewViewService(threads, runs, db)
	if err != nil {
		t.Fatal(err)
	}
	show := func(runID, title string) domain.ThreadView {
		t.Helper()
		view, err := db.SaveThreadView(ctx, domain.ThreadViewWrite{SessionID: "thread_views", RunID: runID, Title: title, Catalog: "acorn.views.v1", Components: json.RawMessage(`[{"id":"root","component":"Text","text":"x"}]`), Data: json.RawMessage(`{}`)})
		if err != nil {
			t.Fatal(err)
		}
		return view
	}
	for i, runID := range []string{"run_replied", "run_quiet", "run_files"} {
		if err := db.CreateRun(ctx, core.RunCreateParams{RunID: runID, SessionID: "thread_views", TurnIndex: i + 1, Input: runID}); err != nil {
			t.Fatal(err)
		}
		if _, err := db.AppendSessionMessage(ctx, "thread_views", i+1, "user", "ask "+runID, runID); err != nil {
			t.Fatal(err)
		}
		if runID != "run_replied" {
			continue
		}
		if _, err := db.AppendSessionMessage(ctx, "thread_views", i+1, "assistant", "答复", runID); err != nil {
			t.Fatal(err)
		}
	}
	show("run_replied", "答复的视图")
	quiet := show("run_quiet", "没有答复的视图")
	file, err := db.SaveThreadFile(ctx, core.ThreadFileWrite{SessionID: "thread_views", RunID: "run_files", Origin: core.ThreadFileFromAgent, Name: "a.txt", Content: strings.NewReader("a"), MaxBytes: 1 << 10})
	if err != nil {
		t.Fatal(err)
	}
	last := show("run_files", "文件之后的视图")

	listed, err := service.ListMessages(ctx, "thread_views", 50)
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, m := range listed {
		line := m.Role + ":" + m.Content.Text
		for _, v := range m.Views {
			line += "|" + v.Title
		}
		got = append(got, line)
	}
	want := []string{"user:ask run_replied", "assistant:答复|答复的视图", "user:ask run_quiet", "assistant:|没有答复的视图", "user:ask run_files", "assistant:|文件之后的视图"}
	if strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Fatalf("messages =\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
	if m := listed[3]; m.ID != "run_quiet" || m.RunID != "run_quiet" || !m.CreatedAt.Equal(quiet.CreatedAt) {
		t.Fatalf("reply of the quiet run = %+v", m)
	}
	if m := listed[5]; m.ID != "run_files" || len(m.Files) != 1 || m.Files[0].ID != file.ID || !m.CreatedAt.Equal(last.CreatedAt) || last.CreatedAt.Before(file.CreatedAt) {
		t.Fatalf("reply of the run with files = %+v", m)
	}
}
