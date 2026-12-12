package api

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/ycvk/acorn/internal/core"
	"github.com/ycvk/acorn/internal/skills"
)

func TestGetSkillNotFound(t *testing.T) {
	service := newTestSkillService(t, testSkillFixture{name: "read-file", description: "Reads files"})
	if _, err := service.Page(t.Context(), "missing"); !errors.Is(err, core.ErrSkillNotFound) {
		t.Fatalf("missing skill err = %v", err)
	}
}

// TestSkillListShowsEverySkillTheOwnerHas lists retired skills and a skill
// stored with a manifest that no longer parses, which shows as a problem
// without failing the list or its page.
func TestSkillListShowsEverySkillTheOwnerHas(t *testing.T) {
	env := newSkillTestEnv(t)
	env.importSkill(t, core.SkillFile{Path: skills.SkillFileName, Content: []byte(skillMarkdown("notes", "Write notes.", "Write them."))})
	at := time.Date(2026, 10, 17, 8, 0, 0, 0, time.UTC)
	if _, err := env.db.WriteSkill(t.Context(), core.SkillWrite{
		ID:       "fetch",
		Markdown: skillMarkdown("fetch", "Fetch pages.", "Use the fetch tools."),
		Files:    []core.SkillFile{{Path: skills.ManifestFileName, Content: []byte("mcp:\n  command: uvx\n  args: [mcp-server-fetch]\n  secrets: [FETCH_TOKEN]\n")}},
		Retired:  true,
		Author:   core.SkillAuthorAgent,
		RunID:    "run-fetch",
		At:       at,
	}); err != nil {
		t.Fatal(err)
	}
	retired := env.importSkill(t, core.SkillFile{Path: skills.SkillFileName, Content: []byte(skillMarkdown("old-way", "An old way.", "Do it the old way."))})
	if _, err := env.library.RetireForOwner(t.Context(), "old-way", retired.Revision); err != nil {
		t.Fatal(err)
	}
	ctx := t.Context()

	list, err := env.service.Overview(ctx)
	if err != nil {
		t.Fatal(err)
	}
	byName := map[string]SkillSummaryDTO{}
	for _, item := range list {
		byName[item.Name] = item
	}
	fetch, notes, old := byName["fetch"], byName["notes"], byName["old-way"]
	if len(list) != 3 || !fetch.Retired || !fetch.HasManifest || fetch.Eligible || !strings.Contains(fetch.Problem, "field secrets not found") || fetch.Author != "agent" || !fetch.UpdatedAt.Equal(at) {
		t.Fatalf("fetch = %+v", fetch)
	}
	if !notes.Eligible || notes.Retired || notes.Author != "owner" || notes.Revision != 1 || notes.Problem != "" || notes.Description != "Write notes." {
		t.Fatalf("notes = %+v", notes)
	}
	if !old.Retired || old.Eligible || old.Revision != 2 || old.Author != "owner" {
		t.Fatalf("old-way = %+v", old)
	}

	page, err := env.service.Page(ctx, "fetch")
	if err != nil {
		t.Fatal(err)
	}
	if page.Problem == "" || page.Package != nil || page.RunID != "run-fetch" || len(page.Files) != 1 || page.Files[0].Content == nil {
		t.Fatalf("fetch page = %+v", page)
	}
	if _, err := env.service.Restore(ctx, "fetch", 1); !errors.Is(err, core.ErrSkillInvalid) {
		t.Fatalf("restoring a package whose manifest does not parse err = %v", err)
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

	page, err := env.service.Page(ctx, "orders")
	if err != nil || page.Revision != 3 || page.RunID != "" || !strings.Contains(page.Markdown, "Read the latest order.") || len(page.Files) != 1 || page.Files[0].Path != "references/sites.md" {
		t.Fatalf("page after rollback = %+v, %v", page, err)
	}
	history, err = env.service.Revisions(ctx, "orders")
	if err != nil || len(history) != 3 || history[0].SHA256 != history[2].SHA256 || history[0].SHA256 == history[1].SHA256 || history[0].SHA256 != page.SHA256 {
		t.Fatalf("history after rollback = %+v, %v", history, err)
	}
	second, err := env.service.Revision(ctx, "orders", 2)
	if err != nil || second.Revision != 2 || !strings.Contains(second.Markdown, "Read every order.") || second.Instruction == "" || len(second.Files) != 1 || second.Files[0].Path != "scripts/fetch.sh" {
		t.Fatalf("revision 2 = %+v, %v", second, err)
	}
	if _, err := env.service.Revision(ctx, "orders", 9); !errors.Is(err, core.ErrSkillNotFound) {
		t.Fatalf("missing revision err = %v", err)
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

// TestSkillRetireAndRestoreCheckTheRevision retires and restores a skill as
// the owner's revisions, each based on the revision the owner read.
func TestSkillRetireAndRestoreCheckTheRevision(t *testing.T) {
	env := newSkillTestEnv(t)
	env.importSkill(t, core.SkillFile{Path: skills.SkillFileName, Content: []byte(skillMarkdown("orders", "Check orders.", "Open the orders page."))})
	ctx := t.Context()

	for _, tc := range []struct {
		change      func(context.Context, string, int64) (SkillSummaryDTO, error)
		name        string
		what        string
		base        int64
		want        error
		wantMessage string
	}{
		{env.service.Retire, "orders", "retire", 2, core.ErrSkillConflict, ""},
		{env.service.Restore, "orders", "restore", 1, core.ErrSkillInvalid, ""},
		{env.service.Retire, "orders", "retire", 0, core.ErrSkillInvalid, "base_revision"},
		{env.service.Retire, "orders", "retire", 1, nil, ""},
		{env.service.Retire, "orders", "retire", 2, core.ErrSkillInvalid, "already retired"},
		{env.service.Restore, "orders", "restore", 1, core.ErrSkillConflict, ""},
		{env.service.Restore, "orders", "restore", 2, nil, ""},
		{env.service.Retire, "missing", "retire", 1, core.ErrSkillNotFound, ""},
	} {
		got, err := tc.change(ctx, tc.name, tc.base)
		if !errors.Is(err, tc.want) || (err != nil && !strings.Contains(err.Error(), tc.wantMessage)) {
			t.Fatalf("%s %s on %d err = %v, want %v", tc.what, tc.name, tc.base, err, tc.want)
		}
		if tc.want == nil && (got.Retired != (tc.what == "retire") || got.Revision != tc.base+1) {
			t.Fatalf("%s %s on %d = %+v", tc.what, tc.name, tc.base, got)
		}
	}
	revisions, err := env.library.Revisions(ctx, "orders")
	if err != nil {
		t.Fatal(err)
	}
	if len(revisions) != 3 || revisions[0].Retired || !revisions[1].Retired || revisions[0].Author != core.SkillAuthorOwner || revisions[1].Author != core.SkillAuthorOwner {
		t.Fatalf("revisions = %+v", revisions)
	}
}

// TestSkillSecretsAreWriteOnly sets and clears the secrets a package
// declares: what the service returns names the secrets that are set and
// never holds a value.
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
	keep(env.service.Page(ctx, "github"))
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
	keep(env.service.Overview(ctx))
	keep(env.service.Revision(ctx, "github", 1))
	values, err := env.db.SkillSecrets(ctx, "github")
	if err != nil || values["GITHUB_TOKEN"] != value {
		t.Fatalf("stored secrets = %v, %v", values, err)
	}
	detail, err := env.service.Page(ctx, "github")
	keep(detail, err)
	if pkg := detail.Package; pkg == nil || pkg.MCP == nil || pkg.MCP.CommandLine != "npx github-mcp" || pkg.MCP.State != "missing_secrets" || !slices.Equal(pkg.Secrets, []SkillSecretDTO{{Name: "GITHUB_TOKEN", Set: true}, {Name: "GITHUB_ORG", Set: false}}) || detail.Eligible || !slices.Equal(detail.DisabledReasons, []string{"missing_secrets:GITHUB_ORG"}) {
		t.Fatalf("package = %+v", detail)
	}

	cleared, err := env.service.ClearSecret(ctx, "github", "GITHUB_TOKEN")
	keep(cleared, err)
	if cleared[0].Set {
		t.Fatalf("after clearing = %+v", cleared)
	}
	if values, err := env.db.SkillSecrets(ctx, "github"); err != nil || len(values) != 0 {
		t.Fatalf("stored secrets after clearing = %v, %v", values, err)
	}
	for i, answer := range answers {
		if body, err := json.Marshal(answer); err != nil || strings.Contains(string(body), value) {
			t.Fatalf("answer %d holds the value: %s, %v", i, body, err)
		}
	}
}
