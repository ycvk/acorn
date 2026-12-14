package api

import (
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/ycvk/acorn/core"
	"github.com/ycvk/acorn/skills"
)

func TestGetSkillNotFound(t *testing.T) {
	service := newTestSkillService(t, testSkillFixture{name: "read-file", description: "Reads files"})
	if _, err := service.Get(t.Context(), "missing"); !errors.Is(err, core.ErrSkillNotFound) {
		t.Fatalf("missing skill err = %v", err)
	}
}

// TestSkillRollbackIsTheOwnersRevision rolls back the agent's change as a
// new owner revision based on the revision the owner read; a stale base is
// a conflict that writes nothing.
func TestSkillRollbackIsTheOwnersRevision(t *testing.T) {
	env := newSkillTestEnv(t)
	env.importSkill(t,
		core.SkillFile{Path: skills.SkillFileName, Content: []byte(skillMarkdown("orders", "Check orders.", "Open the orders page.\nRead the latest order."))},
		core.SkillFile{Path: "references/sites.md", Content: []byte("shop.example\n")},
	)
	if _, err := env.library.Write(t.Context(), skills.WriteRequest{
		Markdown:     skillMarkdown("orders", "Check orders.", "Open the orders page.\nRead every order."),
		Put:          map[string]string{"scripts/fetch.sh": "#!/bin/sh\necho orders\n"},
		Delete:       []string{"references/sites.md"},
		BaseRevision: 1,
		RunID:        "run-agent",
	}); err != nil {
		t.Fatal(err)
	}
	ctx := t.Context()

	history, err := env.service.Revisions(ctx, "orders")
	if err != nil || len(history) != 2 || history[0].Revision != 2 || history[0].Author != "agent" || history[0].RunID != "run-agent" || history[1].Author != "owner" {
		t.Fatalf("history = %+v, %v", history, err)
	}

	if _, err := env.service.Rollback(ctx, "orders", 1, 1); !errors.Is(err, core.ErrSkillConflict) {
		t.Fatalf("rollback on a stale base err = %v", err)
	}
	if _, err := env.service.Rollback(ctx, "orders", 1, 0); !errors.Is(err, core.ErrSkillInvalid) {
		t.Fatalf("rollback without a base err = %v", err)
	}
	rolled, err := env.service.Rollback(ctx, "orders", 1, 2)
	if err != nil || rolled.Revision != 3 || rolled.Author != "owner" || rolled.Retired || !rolled.Eligible {
		t.Fatalf("rollback = %+v, %v", rolled, err)
	}

	history, err = env.service.Revisions(ctx, "orders")
	if err != nil || len(history) != 3 || history[0].SHA256 != history[2].SHA256 || history[0].SHA256 == history[1].SHA256 {
		t.Fatalf("history after rollback = %+v, %v", history, err)
	}
	if diff, err := env.service.Diff(ctx, "orders", 1, 3); err != nil || len(diff.Files) != 0 {
		t.Fatalf("rollback content against revision 1 = %+v, %v", diff.Files, err)
	}
	if _, err := env.service.Diff(ctx, "orders", 1, 9); !errors.Is(err, core.ErrSkillNotFound) {
		t.Fatalf("diff to a missing revision err = %v", err)
	}
}

// TestSkillDiffComesFromTheServer diffs two revisions file by file: SKILL.md
// by lines with context, then the other files by path.
func TestSkillDiffComesFromTheServer(t *testing.T) {
	env := newSkillTestEnv(t)
	body := "Step 1.\nStep 2.\nStep 3.\nStep 4.\nStep 5.\nStep 6.\nStep 7.\nStep 8.\nStep 9.\nStep 10."
	env.importSkill(t,
		core.SkillFile{Path: skills.SkillFileName, Content: []byte(skillMarkdown("steps", "Follow steps.", body))},
		core.SkillFile{Path: "references/a.md", Content: []byte("keep\n")},
		core.SkillFile{Path: "references/b.md", Content: []byte("gone\n")},
		core.SkillFile{Path: "assets/logo.png", Content: []byte{0x89, 'P', 'N', 'G', 0, 1}},
	)
	if _, err := env.library.Write(t.Context(), skills.WriteRequest{
		Markdown:     skillMarkdown("steps", "Follow steps.", strings.Replace(body, "Step 2.", "Step two.", 1)),
		Put:          map[string]string{"references/c.md": "new\nfile\n", "assets/logo.png": "\x89PNG\x00\x02"},
		Delete:       []string{"references/b.md"},
		BaseRevision: 1,
	}); err != nil {
		t.Fatal(err)
	}
	diff, err := env.service.Diff(t.Context(), "steps", 1, 2)
	if err != nil {
		t.Fatal(err)
	}
	var paths []string
	for _, f := range diff.Files {
		paths = append(paths, f.Path+":"+f.Change)
	}
	if !slices.Equal(paths, []string{"SKILL.md:modified", "assets/logo.png:modified", "references/b.md:removed", "references/c.md:added"}) || diff.From != 1 || diff.To != 2 {
		t.Fatalf("diff files = %v", paths)
	}
	markdown := diff.Files[0]
	if len(markdown.Hunks) != 1 || markdown.Binary {
		t.Fatalf("SKILL.md hunks = %+v", markdown)
	}
	var lines []string
	for _, l := range markdown.Hunks[0].Lines {
		lines = append(lines, l.Kind+" "+l.Text)
	}
	if !slices.Equal(lines, []string{"same ---", "same ", "same Step 1.", "removed Step 2.", "added Step two.", "same Step 3.", "same Step 4.", "same Step 5."}) || markdown.Hunks[0].OldStart != 4 || markdown.Hunks[0].NewStart != 4 {
		t.Fatalf("SKILL.md hunk = %+v: %q", markdown.Hunks[0], lines)
	}
	if logo := diff.Files[1]; !logo.Binary || len(logo.Hunks) != 0 {
		t.Fatalf("binary diff = %+v", logo)
	}
	if added := diff.Files[3]; len(added.Hunks) != 1 || len(added.Hunks[0].Lines) != 2 || added.Hunks[0].Lines[0].Kind != "added" || added.Hunks[0].OldStart != 1 {
		t.Fatalf("added file diff = %+v", added)
	}
	if diff, err = env.service.Diff(t.Context(), "steps", 2, 2); err != nil || len(diff.Files) != 0 {
		t.Fatalf("a revision against itself = %+v", diff.Files)
	}
}

// TestSkillSecretsAreWriteOnly sets the secrets a package declares: what
// the service returns names the secrets that are set and never holds a
// value.
func TestSkillSecretsAreWriteOnly(t *testing.T) {
	env := newSkillTestEnv(t)
	env.importSkill(t,
		core.SkillFile{Path: skills.SkillFileName, Content: []byte(skillMarkdown("github", "Read issues.", "Use the tools."))},
		core.SkillFile{Path: skills.ManifestFileName, Content: []byte("mcp:\n  command: npx\n  args: [github-mcp]\nsecrets: [GITHUB_TOKEN, GITHUB_ORG]\n")},
	)
	env.importSkill(t, core.SkillFile{Path: skills.SkillFileName, Content: []byte(skillMarkdown("notes", "Write notes.", "Write them."))})
	ctx := t.Context()
	const value = "ghp_secret_value_8c1f"

	var answers []any
	keep := func(answer any, err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
		answers = append(answers, answer)
	}
	set, err := env.service.SetSecret(ctx, "github", "GITHUB_TOKEN", value)
	keep(set, err)
	if !slices.Equal(set, []SkillSecretDTO{{Name: "GITHUB_TOKEN", Set: true}, {Name: "GITHUB_ORG", Set: false}}) {
		t.Fatalf("after setting = %+v", set)
	}
	for _, refused := range []struct {
		skill, secret, value string
		want                 error
	}{
		{"github", "OTHER_TOKEN", value, core.ErrSkillInvalid},
		{"github", "GITHUB_ORG", "", core.ErrSkillInvalid},
		{"github", "GITHUB_ORG", strings.Repeat("x", skills.MaxSecretBytes+1), core.ErrSkillInvalid},
		{"notes", "GITHUB_TOKEN", value, core.ErrSkillInvalid},
		{"missing", "GITHUB_TOKEN", value, core.ErrSkillNotFound},
	} {
		if _, err := env.service.SetSecret(ctx, refused.skill, refused.secret, refused.value); !errors.Is(err, refused.want) {
			t.Fatalf("set %s of %s err = %v, want %v", refused.secret, refused.skill, err, refused.want)
		}
	}
	keep(env.service.Revisions(ctx, "github"))
	keep(env.service.List(ctx, 0))
	values, err := env.db.SkillSecrets(ctx, "github")
	if err != nil || values["GITHUB_TOKEN"] != value {
		t.Fatalf("stored secrets = %v, %v", values, err)
	}
	for i, answer := range answers {
		if body, err := json.Marshal(answer); err != nil || strings.Contains(string(body), value) {
			t.Fatalf("answer %d holds the value: %s, %v", i, body, err)
		}
	}
}
