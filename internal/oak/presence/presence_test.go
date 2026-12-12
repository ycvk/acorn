package presence

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/ycvk/acorn/internal/core"
	"github.com/ycvk/acorn/internal/oak/domain"
)

var t0 = time.Date(2026, 10, 5, 1, 0, 0, 0, time.UTC) // 09:00 Monday in Shanghai

func shanghai(t *testing.T) *time.Location {
	t.Helper()
	loc, err := time.LoadLocation("Asia/Shanghai")
	if err != nil {
		t.Fatalf("load location: %v", err)
	}
	return loc
}

func runeCount(s string) (int, error) { return utf8.RuneCountInString(s), nil }

func mustRender(t *testing.T, in RenderInput) string {
	t.Helper()
	out, err := Render(in)
	if err != nil {
		t.Fatalf("render: %v", err)
	}
	return out
}

func TestRenderOrdersSectionsInOwnerTime(t *testing.T) {
	in := RenderInput{Now: t0, Location: shanghai(t), Wake: "commitment #3", Count: runeCount, MaxTokens: 10000,
		Commitments: []domain.Commitment{{ID: 2, State: "scheduled", Content: "later", WakeAt: t0.Add(48 * time.Hour), Recurrence: "0 9 * * *"}, {ID: 3, State: "due", Content: "提醒 owner 看 X", WakeAt: t0}, {ID: 5, State: "scheduled", Content: "sooner", WakeAt: t0.Add(time.Hour)}},
		Occurrences: []core.CommitmentOccurrence{{ID: 30, CommitmentID: 3, State: "due", DueAt: t0}},
		Thoughts:    []domain.MemoryRecord{{ID: "thought", Kind: "thought", State: "open", Content: "owner 在读论文", UpdatedAt: t0}},
		Concerns:    []domain.MemoryConcern{{ID: "concern", State: "active", Title: "准备面试", Revision: 2, UpdatedAt: t0}, {ID: "asked", State: "active", Title: "Qwen 4 发布了吗", Question: true, Revision: 1, UpdatedAt: t0}}}
	out := mustRender(t, in)
	for _, want := range []string{"Now: 2026-10-05 Mon 09:00 (Asia/Shanghai)", "#3 occurrence #30", `repeats "0 9 * * *"`, "owner 在读论文", "concern rev 2 [active] 准备面试", "asked rev 1 [active; watched question] Qwen 4 发布了吗"} {
		if !strings.Contains(out, want) {
			t.Fatalf("missing %q: %s", want, out)
		}
	}
	last := -1
	for _, marker := range []string{"Due commitments", "#5 [", "#2 [", "Concerns", "Open thoughts"} {
		i := strings.Index(out, marker)
		if i <= last {
			t.Fatalf("section order: %s", out)
		}
		last = i
	}
}

// The conversation's goal leads the present, followed by its follow-ups and
// what they wait for.
func TestRenderShowsTheConversationsGoalAndFollowUps(t *testing.T) {
	in := RenderInput{Now: t0, Location: shanghai(t), Wake: "goal #2", Count: runeCount, MaxTokens: 10000,
		Goal: &domain.Goal{ID: 2, Objective: "下完整本书并整理进知识库", Runs: 3, MaxRuns: 10, CreatedAt: t0},
		FollowUps: []domain.FollowUp{
			{ID: 4, Task: "下载完就整理", JobID: "job-00000001", DeadlineAt: t0.Add(24 * time.Hour)},
			{ID: 5, Task: "服务起来就测", JobID: "job-00000002", OutputContains: "ready", DeadlineAt: t0.Add(time.Hour)},
			{ID: 6, Task: "书到了就读", Path: "book.epub", DeadlineAt: t0.Add(2 * time.Hour)},
		},
		Occurrences: []core.CommitmentOccurrence{{ID: 30, CommitmentID: 3, State: "due", DueAt: t0}},
		Commitments: []domain.Commitment{{ID: 3, State: "due", Content: "提醒", WakeAt: t0}}}
	out := mustRender(t, in)
	last := -1
	for _, marker := range []string{
		"## Goal of this conversation\n- #2 [3 of 10 runs taken] 下完整本书并整理进知识库",
		"## Due commitments",
		"## Follow-ups of this conversation",
		`#5 [when job job-00000002 prints "ready"; until 2026-10-05 Mon 10:00] 服务起来就测`,
		"#4 [when job job-00000001 ends; until 2026-10-06 Tue 09:00] 下载完就整理",
	} {
		i := strings.Index(out, marker)
		if i <= last {
			t.Fatalf("missing or out of order %q: %s", marker, out)
		}
		last = i
	}
	if !strings.Contains(out, "#6 [when book.epub is ready; until 2026-10-05 Mon 11:00] 书到了就读") {
		t.Fatalf("path follow-up missing: %s", out)
	}
}

func TestRenderPreservesDueOccurrenceAndEnforcesBudget(t *testing.T) {
	in := RenderInput{Now: t0, Location: time.UTC, Wake: "owner message", Count: runeCount,
		Commitments: []domain.Commitment{{ID: 1, State: "due", Content: "must stay", WakeAt: t0}}, Occurrences: []core.CommitmentOccurrence{{ID: 10, CommitmentID: 1, State: "due", DueAt: t0}},
		Thoughts: []domain.MemoryRecord{{ID: "old", Kind: "thought", State: "open", Content: strings.Repeat("x", 200), UpdatedAt: t0.Add(-time.Hour)}, {ID: "new", Kind: "thought", State: "open", Content: "recent thought", UpdatedAt: t0}}}
	full := mustRender(t, in)
	in.MaxTokens = utf8.RuneCountInString(full) - 120
	out := mustRender(t, in)
	if len([]rune(out)) > in.MaxTokens || strings.Contains(out, "old rev") || !strings.Contains(out, "new rev") || !strings.Contains(out, "must stay") {
		t.Fatalf("budgeted=%s", out)
	}
	in.MaxTokens = 1
	if _, err := Render(in); err == nil {
		t.Fatal("mandatory context overflow accepted")
	}
}

type memoryPersonaStore struct{ revisions []domain.PersonaRevision }

func (m *memoryPersonaStore) WritePersona(_ context.Context, w domain.PersonaWrite) (domain.PersonaRevision, error) {
	if int64(len(m.revisions)) != w.BaseRevision {
		return domain.PersonaRevision{}, domain.ErrPersonaConflict
	}
	r := domain.PersonaRevision{Revision: w.BaseRevision + 1, Content: w.Content, Author: w.Author, DeviceID: w.DeviceID, At: w.At}
	m.revisions = append(m.revisions, r)
	return r, nil
}

func (m *memoryPersonaStore) Persona(context.Context) (domain.PersonaRevision, error) {
	if len(m.revisions) == 0 {
		return domain.PersonaRevision{}, domain.ErrPersonaNotFound
	}
	return m.revisions[len(m.revisions)-1], nil
}

func (m *memoryPersonaStore) PersonaRevisions(context.Context) ([]domain.PersonaRevision, error) {
	return m.revisions, nil
}

func (m *memoryPersonaStore) PersonaRevision(_ context.Context, revision int64) (domain.PersonaRevision, error) {
	if revision < 1 || revision > int64(len(m.revisions)) {
		return domain.PersonaRevision{}, domain.ErrPersonaNotFound
	}
	return m.revisions[revision-1], nil
}

func TestSeedPersonaWritesTheDefaultOnceAndKeepsTheOwners(t *testing.T) {
	store := &memoryPersonaStore{}
	if err := SeedPersona(t.Context(), store, t0); err != nil {
		t.Fatal(err)
	}
	if len(store.revisions) != 1 || store.revisions[0].Author != domain.PersonaAuthorRelease || store.revisions[0].Content != strings.TrimSpace(DefaultPersona) {
		t.Fatalf("seeded = %+v", store.revisions)
	}
	if _, err := SavePersona(t.Context(), store, domain.PersonaWrite{Content: "你是 Acorn。", Author: domain.PersonaAuthorOwner, At: t0, BaseRevision: 1}); err != nil {
		t.Fatal(err)
	}
	if err := SeedPersona(t.Context(), store, t0); err != nil {
		t.Fatal(err)
	}
	if len(store.revisions) != 2 || store.revisions[1].Content != "你是 Acorn。" {
		t.Fatalf("seed over the owner's persona: %+v", store.revisions)
	}
}

func TestSavePersonaTrimsAndBoundsTheContent(t *testing.T) {
	store := &memoryPersonaStore{}
	saved, err := SavePersona(t.Context(), store, domain.PersonaWrite{Content: "\n  Be brief.  \n", Author: domain.PersonaAuthorOwner, At: t0})
	if err != nil || saved.Content != "Be brief." {
		t.Fatalf("saved = %+v, %v", saved, err)
	}
	for _, content := range []string{" \n\t", strings.Repeat("x", MaxPersonaBytes+1)} {
		if _, err := SavePersona(t.Context(), store, domain.PersonaWrite{Content: content, Author: domain.PersonaAuthorOwner, At: t0, BaseRevision: 1}); !errors.Is(err, domain.ErrPersonaInvalid) {
			t.Fatalf("persona of %d bytes: err = %v", len(content), err)
		}
	}
	if len(store.revisions) != 1 {
		t.Fatalf("rejected personas were written: %+v", store.revisions)
	}
}
