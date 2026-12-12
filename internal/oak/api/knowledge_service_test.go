package api

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	kernel "github.com/ycvk/acorn/internal/api"
	"github.com/ycvk/acorn/internal/core"
	"github.com/ycvk/acorn/internal/oak/domain"
	"github.com/ycvk/acorn/internal/oak/knowledge"
)

type knowledgeFake struct {
	query, prefix string
	limit         int
	steps         []string
	deleteErr     error
}

var knowledgeFakeTime = time.Date(2026, 10, 3, 1, 0, 0, 0, time.UTC)

func (k *knowledgeFake) Search(_ context.Context, query string, limit int) ([]domain.KnowledgeHit, error) {
	k.query, k.limit = query, limit
	return []domain.KnowledgeHit{{Path: "inbox/tokio.md", Title: "Tokio", Snippet: "…runtime…", UpdatedAt: knowledgeFakeTime}}, nil
}

func (k *knowledgeFake) Recent(_ context.Context, prefix string, limit int) ([]domain.KnowledgeHit, error) {
	k.prefix, k.limit = prefix, limit
	return nil, nil
}

func (k *knowledgeFake) Read(_ context.Context, path string) (domain.KnowledgeNote, error) {
	if _, err := knowledge.CleanNotePath(path); err != nil {
		return domain.KnowledgeNote{}, err
	}
	if path != "inbox/tokio.md" {
		return domain.KnowledgeNote{}, fmt.Errorf("%w: %s", domain.ErrKnowledgeNoteNotFound, path)
	}
	return domain.KnowledgeNote{Path: path, Title: "Tokio", Source: "https://tokio.rs", Revision: 3, CreatedAt: knowledgeFakeTime, UpdatedAt: knowledgeFakeTime, Body: "Async runtime."}, nil
}

func (k *knowledgeFake) ForgetNoteForOwner(_ context.Context, path, title string) (core.MemoryForgotten, error) {
	k.steps = append(k.steps, "forget "+path+" "+title)
	return core.MemoryForgotten{Exclusion: core.MemoryExclusion{Epoch: 7}}, nil
}

func (k *knowledgeFake) barrier(_ context.Context, exclusion core.MemoryExclusion, _ string) error {
	k.steps = append(k.steps, fmt.Sprintf("barrier %d", exclusion.Epoch))
	return nil
}

func (k *knowledgeFake) Delete(_ context.Context, path string, revision int64) error {
	k.steps = append(k.steps, fmt.Sprintf("delete %s %d", path, revision))
	return k.deleteErr
}

func newKnowledgeTestService(t *testing.T) (*knowledgeFake, *KnowledgeService) {
	t.Helper()
	kf := &knowledgeFake{}
	knowledgeService, err := NewKnowledgeService(kf, kf, kf.barrier)
	if err != nil {
		t.Fatal(err)
	}
	return kf, knowledgeService
}

func TestKnowledgeNotesAreListedSearchedAndRead(t *testing.T) {
	ctx := t.Context()
	kf, notes := newKnowledgeTestService(t)
	found, err := notes.ListNotes(ctx, "tokio", "", 5)
	if err != nil || kf.query != "tokio" || kf.limit != 5 {
		t.Fatalf("search query %q limit %d: %v", kf.query, kf.limit, err)
	}
	if len(found.Notes) != 1 || found.Notes[0].Tags == nil || !found.Notes[0].UpdatedAt.Equal(knowledgeFakeTime) {
		t.Fatalf("search = %+v", found)
	}
	listed, err := notes.ListNotes(ctx, "", "inbox/", defaultKnowledgeListLimit)
	if err != nil || kf.prefix != "inbox/" || kf.limit != defaultKnowledgeListLimit || listed.Notes == nil || len(listed.Notes) != 0 {
		t.Fatalf("list prefix %q limit %d = %+v, %v", kf.prefix, kf.limit, listed, err)
	}
	for _, limit := range []int{0, maxKnowledgeListLimit + 1} {
		if _, err := notes.ListNotes(ctx, "", "", limit); !errors.Is(err, kernel.ErrInvalidRequest) {
			t.Fatalf("limit %d err = %v", limit, err)
		}
	}

	note, err := notes.GetNote(ctx, "inbox/tokio.md")
	if err != nil || note.Body != "Async runtime." || !note.CreatedAt.Equal(knowledgeFakeTime) {
		t.Fatalf("read = %+v, %v", note, err)
	}
	if _, err := notes.GetNote(ctx, "inbox/missing.md"); !errors.Is(err, domain.ErrKnowledgeNoteNotFound) {
		t.Fatalf("missing note err = %v", err)
	}
	if _, err := notes.GetNote(ctx, "../x.md"); !errors.Is(err, knowledge.ErrInvalidPath) {
		t.Fatalf("escaping path err = %v", err)
	}
}

func TestDeleteKnowledgeNoteForgetsItBeforeRemovingIt(t *testing.T) {
	kf, notes := newKnowledgeTestService(t)
	if err := notes.DeleteNote(t.Context(), "inbox/tokio.md"); err != nil {
		t.Fatal(err)
	}
	want := []string{"forget inbox/tokio.md Tokio", "barrier 7", "delete inbox/tokio.md 3"}
	if strings.Join(kf.steps, "|") != strings.Join(want, "|") {
		t.Fatalf("steps = %q, want %q", kf.steps, want)
	}
}

func TestDeleteKnowledgeNoteReportsMissingInvalidAndChangedNotes(t *testing.T) {
	for _, tc := range []struct {
		path      string
		deleteErr error
		want      error
	}{
		{path: "inbox/missing.md", want: domain.ErrKnowledgeNoteNotFound},
		{path: "../secrets.md", want: knowledge.ErrInvalidPath},
		{path: "inbox/tokio.md", deleteErr: fmt.Errorf("%w: inbox/tokio.md is at revision 4, not 3", domain.ErrKnowledgeConflict), want: domain.ErrKnowledgeConflict},
	} {
		kf, notes := newKnowledgeTestService(t)
		kf.deleteErr = tc.deleteErr
		if err := notes.DeleteNote(t.Context(), tc.path); !errors.Is(err, tc.want) {
			t.Fatalf("%s: err = %v, want %v", tc.path, err, tc.want)
		}
		if tc.deleteErr == nil && len(kf.steps) != 0 {
			t.Fatalf("%s: a note that cannot be read must not be forgotten: %q", tc.path, kf.steps)
		}
	}
}
