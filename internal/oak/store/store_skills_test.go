package store

import (
	"context"
	"testing"
	"time"

	"github.com/ycvk/acorn/internal/core"
)

// SkillLoadsSince counts the skill loads of every run but the night
// reflection's.
func TestSkillLoadsSinceCountsSkillToolCalls(t *testing.T) {
	s := openTestStore(t)
	ctx := context.Background()
	if err := s.CreateRun(ctx, core.RunCreateParams{RunID: "run_s", Input: "orders"}); err != nil {
		t.Fatal(err)
	}
	before := time.Now().UTC().Add(-time.Second)
	for _, payload := range []map[string]any{
		{"tool_name": "skill", "arguments": `{"skill":"orders"}`},
		{"tool_name": "skill", "arguments": `{"skill":"orders"}`},
		{"tool_name": "skill", "arguments": `{"skill":"link-to-note"}`},
		{"tool_name": "skill", "arguments": `not json`},
		{"tool_name": "shell", "arguments": `{"skill":"orders"}`},
	} {
		if _, err := s.AppendEvent(ctx, "run_s", "tool.call.started", payload); err != nil {
			t.Fatal(err)
		}
	}
	loads, err := s.SkillLoadsSince(ctx, before)
	if err != nil || len(loads) != 2 || loads["orders"] != 2 || loads["link-to-note"] != 1 {
		t.Fatalf("loads = %v, %v", loads, err)
	}
	if later, err := s.SkillLoadsSince(ctx, time.Now().UTC().Add(time.Second)); err != nil || len(later) != 0 {
		t.Fatalf("loads after = %v, %v", later, err)
	}
	// A night reflection loads the skills it reviews; those loads are not
	// counted, or every skill would come back the next night.
	if err := s.CreateRun(ctx, core.RunCreateParams{RunID: "run_night", Input: "[night 2026-11-13] night reflection"}); err != nil {
		t.Fatal(err)
	}
	if err := s.ClaimRoutine(ctx, "night", "2026-11-13", before); err != nil {
		t.Fatal(err)
	}
	if _, err := s.CreateSession(ctx, "thoughts", "Thoughts"); err != nil {
		t.Fatal(err)
	}
	if err := s.SetRoutineRun(ctx, "night", "2026-11-13", "thoughts", "run_night"); err != nil {
		t.Fatal(err)
	}
	for _, skill := range []string{"orders", "views"} {
		if _, err := s.AppendEvent(ctx, "run_night", "tool.call.started", map[string]any{"tool_name": "skill", "arguments": `{"skill":"` + skill + `"}`}); err != nil {
			t.Fatal(err)
		}
	}
	if loads, err := s.SkillLoadsSince(ctx, before); err != nil || len(loads) != 2 || loads["orders"] != 2 || loads["views"] != 0 {
		t.Fatalf("loads with a night reflection's own = %v, %v", loads, err)
	}
}

func TestSchemaFiveSkillsAdoptTheAgentSkillsFormat(t *testing.T) {
	dir := t.TempDir()
	raw := openRaw(t, dir)
	old := "---\nid: skill.shop_orders\nsummary: Look up recent orders.\ntrigger_hints: [订单, orders]\nrequires:\n  tools: [shell]\n---\n\n# Shop orders\n\n1. Open the page.\n"
	at := "2026-10-01T00:00:00.000000000Z"
	if _, err := raw.Exec(readLayout(t, 5)+`PRAGMA user_version = 5;
INSERT INTO skills (id, markdown, revision, retired, seed_sha256, created_at, updated_at) VALUES ('skill.shop_orders', ?, 2, 1, '', ?, ?);
INSERT INTO skill_revisions (id, revision, markdown, markdown_sha256, retired, author, run_id, at) VALUES ('skill.shop_orders', 1, ?, 'x', 0, 'agent', 'run_1', ?), ('skill.shop_orders', 2, ?, 'x', 1, 'agent', 'run_2', ?);`,
		old, at, at, old, at, old, at); err != nil {
		t.Fatal(err)
	}
	if err := raw.Close(); err != nil {
		t.Fatal(err)
	}
	s, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	got, err := s.Skill(context.Background(), "shop-orders")
	if err != nil || got.Revision != 3 || !got.Retired || got.Author != core.SkillAuthorRelease {
		t.Fatalf("adopted = %+v, %v", got, err)
	}
	want := "---\nname: shop-orders\ndescription: 'Look up recent orders. Use for: 订单; orders.'\nmetadata:\n    acorn-requires-tools: shell\n---\n# Shop orders\n\n1. Open the page.\n"
	if got.Markdown != want {
		t.Fatalf("markdown = %q", got.Markdown)
	}
	var revisions int
	if err := s.db.QueryRow(`SELECT COUNT(*) FROM skill_revisions WHERE id = 'shop-orders'`).Scan(&revisions); err != nil || revisions != 3 {
		t.Fatalf("revisions = %d, %v", revisions, err)
	}
}
