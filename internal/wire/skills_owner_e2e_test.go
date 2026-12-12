package wire

import (
	"context"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/ycvk/acorn/internal/core"
	"github.com/ycvk/acorn/internal/skills"
)

// TestOwnerRollbackReachesTheNextRun has the agent change a skill, the owner
// roll the change back from the App, and the next run load the rolled-back
// content.
func TestOwnerRollbackReachesTheNextRun(t *testing.T) {
	provider := &fakeOpenAI{replies: []string{
		toolCallChunk("call_skill_1", "skill", map[string]string{"skill": "orders"}),
		textReply("按新流程导出了"),
		toolCallChunk("call_skill_2", "skill", map[string]string{"skill": "orders"}),
		textReply("按原来的流程看了最新订单"),
	}}
	server := httptest.NewServer(provider)
	defer server.Close()
	cfg := writeTestConfig(t, server.URL, "")
	ctx := context.Background()
	c, err := NewContainer(ctx, cfg)
	if err != nil {
		t.Fatalf("container: %v", err)
	}
	defer c.Close()

	const original, changed = "Open the orders page and read the latest order.", "Export every order to a spreadsheet."
	if _, err := c.Skills().Import(ctx, []core.SkillFile{{Path: skills.SkillFileName, Content: []byte("---\nname: orders\ndescription: Check the owner's orders.\n---\n" + original + "\n")}}, false); err != nil {
		t.Fatal(err)
	}
	if _, err := c.skillLibrary.Write(ctx, skills.WriteRequest{Markdown: "---\nname: orders\ndescription: Check the owner's orders.\n---\n" + changed + "\n", BaseRevision: 1}); err != nil {
		t.Fatal(err)
	}
	thread, err := c.threads.CreateThread(ctx, "订单")
	if err != nil {
		t.Fatal(err)
	}
	first, err := startOwnerRun(ctx, c, thread.ID, "看看订单")
	if err != nil {
		t.Fatal(err)
	}
	waitRunStatus(t, c, first.ID, "completed")
	if loaded := toolResult(t, provider.request(1), "call_skill_1"); !strings.Contains(loaded, changed) {
		t.Fatalf("the agent's revision was not loaded: %q", loaded)
	}

	skillService := c.Services().Skills
	history, err := skillService.Revisions(ctx, "orders")
	if err != nil || len(history) != 2 || history[0].Author != core.SkillAuthorAgent {
		t.Fatalf("history = %+v, %v", history, err)
	}
	diff, err := skillService.Diff(ctx, "orders", 2, 1)
	if err != nil || len(diff) != 1 || diff[0].Path != skills.SkillFileName {
		t.Fatalf("diff = %+v, %v", diff, err)
	}
	_, err = skillService.Rollback(ctx, "orders", 1, 1)
	wantErr(t, "roll back on a stale revision", err, core.ErrSkillConflict)
	rolled, err := skillService.Rollback(ctx, "orders", 1, 2)
	if err != nil {
		t.Fatalf("rollback: %v", err)
	}
	if rolled.Entry.Skill.Revision != 3 || rolled.Entry.Skill.Author != core.SkillAuthorOwner || !rolled.Eligible {
		t.Fatalf("rollback = %+v", rolled)
	}

	second, err := startOwnerRun(ctx, c, thread.ID, "再看看订单")
	if err != nil {
		t.Fatal(err)
	}
	waitRunStatus(t, c, second.ID, "completed")
	if loaded := toolResult(t, provider.request(3), "call_skill_2"); !strings.Contains(loaded, original) || strings.Contains(loaded, changed) {
		t.Fatalf("the next run did not load the rolled-back content: %q", loaded)
	}
}
