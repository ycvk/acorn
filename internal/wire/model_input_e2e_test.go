package wire

import (
	"context"
	"fmt"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/ycvk/acorn/internal/core"
	oakapi "github.com/ycvk/acorn/internal/oak/api"
	"github.com/ycvk/acorn/internal/oak/domain"
	"github.com/ycvk/acorn/internal/oak/settings"
	"github.com/ycvk/acorn/internal/oak/views"
)

// TestModelInputMatchesTheRecordedInput keeps what the model receives in two
// runs of a thread with memory, a portrait, a commitment, a concern, a
// thought, the owner's name and persona, the second started from a view
// action of the first, and in a run of a coding thread: every request's
// messages in order and its tools. ACORN_RECORD_MODEL_INPUT=1 records
// testdata/model_input.golden.
func TestModelInputMatchesTheRecordedInput(t *testing.T) {
	ctx := context.Background()
	start := time.Date(2026, 10, 11, 8, 0, 0, 0, time.UTC)
	clock := &testClock{now: start}
	provider := &fakeOpenAI{}
	server := httptest.NewServer(provider)
	defer server.Close()
	cfg := writeTestConfig(t, server.URL, "", briefingOff, ownerSettings{settings.KeyTimezone: `"Asia/Shanghai"`})
	c, err := buildContainer(ctx, cfg, buildOptions{clock: clock.Now})
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()

	if _, err := c.store.SetOwnerName(ctx, "温遥", start); err != nil {
		t.Fatal(err)
	}
	seeded, err := c.Persona().Current(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := c.Persona().Save(ctx, "你是小橡，说话简短。", seeded.Revision); err != nil {
		t.Fatal(err)
	}
	const thread = "thread_model_input"
	if _, err := c.store.CreateSession(ctx, thread, "早餐"); err != nil {
		t.Fatal(err)
	}
	habit, err := c.store.RegisterMemorySource(ctx, core.MemorySource{ID: "habit", Kind: "fixture", ObjectID: "habit", Version: "1", Speaker: "owner", Body: "我每天早上喝咖啡", RecordedAt: start.Add(-48 * time.Hour)})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := c.store.CommitMemory(ctx, domain.MemoryMutation{Now: start.Add(-47 * time.Hour), Changes: []domain.MemoryChange{
		{Draft: domain.MemoryDraft{Kind: "fact", Content: "温遥每天早上喝咖啡", Entities: []string{"咖啡"}, Evidence: []domain.MemoryEvidence{{SourceID: habit.ID, Quote: habit.Body, Relation: "supports"}}}, Reason: "owner statement"},
		{Draft: domain.MemoryDraft{Kind: "thought", Content: "温遥也许想换一种咖啡豆", Evidence: []domain.MemoryEvidence{{SourceID: habit.ID, Quote: habit.Body, Relation: "supports"}}}, Reason: "idle thought"},
	}}); err != nil {
		t.Fatal(err)
	}
	if _, err := c.store.SaveConcern(ctx, domain.MemoryConcern{Title: "找一款不酸的咖啡豆", Outcome: "三款候选", State: "active", Reason: "owner asked", SourceID: habit.ID, ThreadID: thread, ReviewAt: start.Add(24 * time.Hour), CreatedAt: start.Add(-46 * time.Hour), UpdatedAt: start.Add(-46 * time.Hour)}, 0); err != nil {
		t.Fatal(err)
	}
	if _, err := c.store.AddCommitment(ctx, domain.Commitment{State: "scheduled", Content: "提醒温遥买咖啡豆", SessionID: thread, WakeAt: start.Add(2 * time.Hour), CreatedAt: start.Add(-45 * time.Hour)}); err != nil {
		t.Fatal(err)
	}
	if err := c.store.QueuePortrait(ctx, "day:2026-10-10", start.Add(-44*time.Hour)); err != nil {
		t.Fatal(err)
	}
	job, err := c.store.ClaimMemoryJob(ctx, start.Add(-44*time.Hour), time.Minute, domain.PortraitOperation)
	if err != nil || job == nil {
		t.Fatalf("claim portrait = %+v, %v", job, err)
	}
	if err := c.store.CommitPortrait(ctx, domain.PortraitMutation{Lease: *job, Now: start.Add(-44 * time.Hour), Lines: []domain.PortraitDraft{{Content: "早上习惯喝咖啡", SourceIDs: []string{habit.ID}}}}); err != nil {
		t.Fatal(err)
	}

	view := map[string]any{"title": "早餐", "components": []any{
		map[string]any{"id": "root", "component": "Column", "children": []any{"ask"}},
		map[string]any{"id": "ask", "component": "Button", "label": "我是不是每天早上喝咖啡？", "action": map[string]any{"name": "ask_habit", "context": map[string]any{"drink": map[string]any{"path": "/drink"}}}},
	}, "data": map[string]any{"drink": "咖啡"}}
	provider.add(toolCallChunk("call_view", "show_view", view), textReply("早上好。"))
	first, err := startOwnerRun(ctx, c, thread, "早上好")
	if err != nil {
		t.Fatal(err)
	}
	waitRunStatus(t, c, first.ID, "completed")
	shown, err := c.store.ThreadViews(ctx, thread)
	if err != nil || len(shown) != 1 {
		t.Fatalf("views = %+v, %v", shown, err)
	}
	clock.Set(start.Add(5 * time.Minute))
	provider.add(toolCallChunk("call_recall", "recall", map[string]any{"query": "早上喝咖啡", "from": "2026-10-01T00:00:00Z", "to": "2026-10-12T00:00:00Z", "as_of": "2026-10-11T08:05:00Z", "known_at": "2026-10-11T08:05:00Z"}), textReply("是的，你每天早上喝咖啡。"))
	pressed, err := c.Services().Views.SendViewAction(ctx, thread, shown[0].ID, views.ActionRequest{ComponentID: "ask"})
	if err != nil {
		t.Fatal(err)
	}
	second := pressed.Run
	waitRunStatus(t, c, second.ID, "completed")

	repo := newGitRepo(t)
	coded, err := c.Services().Coding.OpenThread(ctx, oakapi.OpenThreadRequest{Repo: repo})
	if err != nil {
		t.Fatal(err)
	}
	provider.add(textReply("先看看 README。"))
	third, err := startOwnerRun(ctx, c, coded.Thread.ID, "给 README 加一段安装说明")
	if err != nil {
		t.Fatal(err)
	}
	waitRunStatus(t, c, third.ID, "completed")

	provider.mu.Lock()
	requests := append([]map[string]any(nil), provider.requests...)
	provider.mu.Unlock()
	if len(requests) != 5 {
		t.Fatalf("model requests %d, want 5", len(requests))
	}
	var b strings.Builder
	for i, request := range requests {
		fmt.Fprintf(&b, "=== request %d\n", i+1)
		var tools []string
		list, _ := request["tools"].([]any)
		for _, item := range list {
			tool, _ := item.(map[string]any)
			function, _ := tool["function"].(map[string]any)
			name, _ := function["name"].(string)
			tools = append(tools, name)
		}
		fmt.Fprintf(&b, "tools: %s\n", strings.Join(tools, " "))
		for _, msg := range requestMessages(request) {
			text := ""
			if msg["content"] != nil {
				text = chatContentText(msg["content"])
			}
			fmt.Fprintf(&b, "--- %v\n%s\n", msg["role"], text)
			calls, _ := msg["tool_calls"].([]any)
			for _, call := range calls {
				function, _ := call.(map[string]any)["function"].(map[string]any)
				fmt.Fprintf(&b, "[call %v %v]\n", function["name"], function["arguments"])
			}
		}
	}
	// Messages are stamped with the wall clock, not the test clock.
	wall := regexp.MustCompile(time.Now().UTC().Format("2006-01-02") + `T[0-9:.]+Z`)
	got := wall.ReplaceAllString(strings.NewReplacer(first.ID, "<run 1>", second.ID, "<run 2>", third.ID, "<run 3>", shown[0].ID, "<view>",
		coded.Thread.WorkDir, "<worktree>", coded.Repo, "<repo>", coded.Branch, "<branch>", coded.BaseCommit, "<commit>", coded.Thread.ID, "<thread 3>").Replace(b.String()), "<wall clock>")
	golden := filepath.Join("testdata", "model_input.golden")
	if os.Getenv("ACORN_RECORD_MODEL_INPUT") == "1" {
		if err := os.WriteFile(golden, []byte(got), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	want, err := os.ReadFile(golden)
	if err != nil {
		t.Fatal(err)
	}
	if got != string(want) {
		t.Fatalf("model input differs from %s; got:\n%s", golden, got)
	}
}
