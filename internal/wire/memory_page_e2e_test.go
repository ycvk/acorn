package wire

import (
	"context"
	"net/http/httptest"
	"slices"
	"testing"
	"time"

	oakapi "github.com/ycvk/acorn/internal/oak/api"

	"github.com/ycvk/acorn/internal/api"
	"github.com/ycvk/acorn/internal/core"
	"github.com/ycvk/acorn/internal/oak/domain"
)

func TestOwnerReadsCorrectsAndForgetsMemories(t *testing.T) {
	ctx := context.Background()
	server := httptest.NewServer(&fakeOpenAI{})
	defer server.Close()
	c, err := NewContainer(ctx, writeTestConfig(t, server.URL, ""), Options{})
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()

	now := time.Now()
	source, err := c.store.RegisterMemorySource(ctx, core.MemorySource{ID: "owner-coffee", Kind: "standalone", ObjectID: "coffee", Version: "1", Speaker: "owner", SessionID: "session-coffee", Body: "我每天早上喝咖啡", RecordedAt: now})
	if err != nil {
		t.Fatal(err)
	}
	facts, err := c.store.CommitMemory(ctx, domain.MemoryMutation{Now: now, Changes: []domain.MemoryChange{{Draft: domain.MemoryDraft{Kind: "fact", Content: "每天早上喝咖啡", Evidence: []domain.MemoryEvidence{{SourceID: source.ID, Quote: source.Body, Relation: "supports"}}}, Reason: "owner statement"}}})
	if err != nil {
		t.Fatal(err)
	}
	fact := facts[0]
	insights, err := c.store.CommitMemory(ctx, domain.MemoryMutation{Now: now.Add(time.Second), Changes: []domain.MemoryChange{{Draft: domain.MemoryDraft{Kind: "insight", Content: "早上需要提神", Parents: []string{fact.ID}}, Reason: "drawn from the morning habit"}}})
	if err != nil {
		t.Fatal(err)
	}
	insight := insights[0]

	memories := c.Services().Memories
	list := func(kind, query string, limit int) oakapi.MemoryListResponse {
		t.Helper()
		listed, err := memories.List(ctx, kind, query, limit)
		if err != nil {
			t.Fatalf("list memories kind=%q q=%q limit=%d: %v", kind, query, limit, err)
		}
		return listed
	}
	read := func(id string) oakapi.MemoryDetailDTO {
		t.Helper()
		detail, err := memories.Get(ctx, id)
		if err != nil {
			t.Fatalf("read memory %s: %v", id, err)
		}
		return detail
	}

	listed := list("", "", 50)
	if got := memoryIDs(listed); !slices.Equal(got, []string{insight.ID, fact.ID}) || listed.HasMore {
		t.Fatalf("listing = %v has_more=%v, want insight then fact", got, listed.HasMore)
	}
	listed = list("fact", "", 1)
	if got := memoryIDs(listed); !slices.Equal(got, []string{fact.ID}) || listed.HasMore {
		t.Fatalf("facts = %v has_more=%v", got, listed.HasMore)
	}
	if listed = list("", "", 1); !listed.HasMore {
		t.Fatal("a listing cut by its limit must report more")
	}
	if got := memoryIDs(list("", "咖啡", 50)); !slices.Equal(got, []string{fact.ID}) {
		t.Fatalf("search = %v", got)
	}
	_, err = memories.List(ctx, "note", "", 50)
	wantErr(t, "list memories of an unknown kind", err, api.ErrInvalidRequest)

	detail := read(fact.ID)
	if len(detail.Evidence) != 1 || detail.Evidence[0].Quote != "我每天早上喝咖啡" || detail.Evidence[0].Speaker != "owner" || detail.Evidence[0].ThreadID != "session-coffee" {
		t.Fatalf("fact evidence = %+v", detail.Evidence)
	}
	detail = read(insight.ID)
	if len(detail.BasedOn) != 1 || detail.BasedOn[0].ID != fact.ID {
		t.Fatalf("insight based_on = %+v", detail.BasedOn)
	}

	_, err = memories.Correct(ctx, insight.ID, oakapi.CorrectMemoryRequest{Revision: 1, Content: "不需要提神"})
	wantErr(t, "correct an insight", err, domain.ErrMemoryNotFact)
	_, err = memories.Correct(ctx, fact.ID, oakapi.CorrectMemoryRequest{Revision: 7, Content: "我现在只喝茶"})
	wantErr(t, "correct a fact at a stale revision", err, core.ErrMemoryConflict)
	_, err = memories.Correct(ctx, fact.ID, oakapi.CorrectMemoryRequest{Revision: 1, Content: "  "})
	wantErr(t, "correct a fact to blank", err, api.ErrInvalidRequest)
	corrected, err := memories.Correct(ctx, fact.ID, oakapi.CorrectMemoryRequest{Revision: 1, Content: "我现在只喝茶"})
	if err != nil {
		t.Fatalf("correct: %v", err)
	}
	if corrected.ID == fact.ID || corrected.Content != "我现在只喝茶" || corrected.Kind != "fact" {
		t.Fatalf("corrected = %+v", corrected)
	}
	detail = read(corrected.ID)
	if len(detail.Evidence) != 1 || detail.Evidence[0].SourceKind != core.MemoryRequestSource || detail.Evidence[0].Speaker != "owner" || detail.Evidence[0].Quote != "我现在只喝茶" {
		t.Fatalf("corrected evidence = %+v", detail.Evidence)
	}
	if len(detail.Earlier) != 1 || detail.Earlier[0].Content != "每天早上喝咖啡" {
		t.Fatalf("corrected earlier = %+v", detail.Earlier)
	}
	if got := memoryIDs(list("fact", "", 50)); !slices.Equal(got, []string{corrected.ID}) {
		t.Fatalf("facts after correction = %v", got)
	}

	forgotten, err := memories.Forget(ctx, corrected.ID)
	if err != nil {
		t.Fatalf("forget: %v", err)
	}
	if !slices.Equal(forgotten.ForgottenIDs, []string{corrected.ID}) {
		t.Fatalf("forgotten = %v", forgotten.ForgottenIDs)
	}
	if detail = read(corrected.ID); detail.Memory.State != "retracted" {
		t.Fatalf("forgotten memory state = %q", detail.Memory.State)
	}
	_, err = memories.Forget(ctx, corrected.ID)
	wantErr(t, "forget a retracted memory", err, core.ErrMemoryNotFound)
	if listed = list("", "喝茶", 50); len(listed.Memories) != 0 {
		t.Fatalf("forgotten memory still found: %+v", listed.Memories)
	}
	exclusion, err := c.store.MemoryExclusions(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if exclusion.Epoch != 0 || len(exclusion.SourceIDs) != 0 {
		t.Fatalf("the owner forgetting a memory excluded sources: %+v", exclusion)
	}
}

func memoryIDs(list oakapi.MemoryListResponse) []string {
	ids := make([]string, 0, len(list.Memories))
	for _, memory := range list.Memories {
		ids = append(ids, memory.ID)
	}
	return ids
}
