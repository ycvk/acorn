package wire

import (
	"context"
	"net/http/httptest"
	"slices"
	"testing"
	"time"

	"github.com/ycvk/acorn/internal/oak/domain"
	"github.com/ycvk/acorn/internal/oak/knowledge"
)

func TestDeletingANoteForgetsIt(t *testing.T) {
	server := httptest.NewServer(&fakeOpenAI{})
	defer server.Close()
	c, err := NewContainer(context.Background(), writeTestConfig(t, server.URL, ""), Options{})
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	knowledgeService := c.Services().Knowledge
	ctx := context.Background()

	// Written outside a run, the note is an external source a fact may cite.
	note, err := c.vault.Write(ctx, knowledge.WriteNote{Path: "inbox/tokio.md", Title: "Tokio", Body: "Tokio 用 work stealing 调度任务。"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := c.vault.Write(ctx, knowledge.WriteNote{Path: "inbox/smol.md", Title: "smol", Body: "smol 是一个小运行时。", RunID: "run-note"}); err != nil {
		t.Fatal(err)
	}
	records, err := c.store.CommitMemory(ctx, domain.MemoryMutation{Now: time.Now(), Changes: []domain.MemoryChange{{
		Draft:  domain.MemoryDraft{Kind: "fact", Content: "Tokio 用 work stealing 调度", Evidence: []domain.MemoryEvidence{{SourceID: domain.KnowledgeSourceID(note.Path, note.Revision), Quote: "work stealing", Relation: "supports"}}},
		Reason: "note statement",
	}}})
	if err != nil {
		t.Fatal(err)
	}
	derived := records[0]

	if err := knowledgeService.DeleteNote(ctx, "inbox/tokio.md"); err != nil {
		t.Fatalf("delete note: %v", err)
	}

	_, err = knowledgeService.GetNote(ctx, "inbox/tokio.md")
	wantErr(t, "read the deleted note", err, domain.ErrKnowledgeNoteNotFound)
	kept, err := knowledgeService.GetNote(ctx, "inbox/smol.md")
	if err != nil {
		t.Fatal(err)
	}
	if kept.Title != "smol" {
		t.Fatalf("kept note = %+v", kept)
	}
	exclusion, err := c.store.MemoryExclusions(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(exclusion.RecordIDs, derived.ID) {
		t.Fatalf("excluded records = %v, want the fact drawn from the deleted note", exclusion.RecordIDs)
	}
	wantMemoryGone(t, c, derived.ID)
	wantErr(t, "delete the note again", knowledgeService.DeleteNote(ctx, "inbox/tokio.md"), domain.ErrKnowledgeNoteNotFound)
}
