package agent

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/ycvk/acorn/internal/core"
	"github.com/ycvk/acorn/internal/oak/domain"
	"github.com/ycvk/acorn/internal/runtime"
)

// memPresenceStore holds what the present shows.
type memPresenceStore struct {
	domain.MemoryStore
	domain.CommitmentStore
	domain.FollowUpStore
	domain.GoalStore
	items     []domain.MemoryRecord
	followUps []domain.FollowUp
	goal      *domain.Goal
}

func (s *memPresenceStore) ListMemoryRecords(context.Context, domain.MemoryQuery) ([]domain.MemoryRecord, error) {
	return append([]domain.MemoryRecord(nil), s.items...), nil
}

func (s *memPresenceStore) ListConcerns(context.Context, bool) ([]domain.MemoryConcern, error) {
	return nil, nil
}

func (s *memPresenceStore) ListCommitments(context.Context, bool) ([]domain.Commitment, error) {
	return nil, nil
}

func (s *memPresenceStore) ListDueOccurrences(context.Context) ([]domain.CommitmentOccurrence, error) {
	return nil, nil
}

func (s *memPresenceStore) WaitingFollowUps(context.Context, string) ([]domain.FollowUp, error) {
	return append([]domain.FollowUp(nil), s.followUps...), nil
}

func (s *memPresenceStore) ActiveGoal(context.Context, string) (domain.Goal, error) {
	if s.goal == nil {
		return domain.Goal{}, domain.ErrGoalNotFound
	}
	return *s.goal, nil
}

var presenceNow = time.Date(2026, 10, 5, 1, 0, 0, 0, time.UTC)

func renderPresent(t *testing.T, ctx context.Context, store *memPresenceStore) string {
	t.Helper()
	counter, err := runtime.NewTokenCounter()
	if err != nil {
		t.Fatal(err)
	}
	source := present{memory: store, commitments: store, followUps: store, goals: store, clock: func() time.Time { return presenceNow }, counter: counter}
	opened, reserve, err := source.Open(ctx, runtime.ContextRun{Location: time.UTC})
	if err != nil || reserve != 0 {
		t.Fatalf("open = %d, %v", reserve, err)
	}
	text, err := opened.Render(ctx, 0)
	if err != nil {
		t.Fatal(err)
	}
	if text.Sourced || !strings.HasPrefix(text.Text, "<presence>") {
		t.Fatalf("present = %+v", text)
	}
	return text.Text
}

func TestPresenceSaysWhatWokeTheRun(t *testing.T) {
	store := &memPresenceStore{items: []domain.MemoryRecord{{ID: "morning", Kind: "thought", State: "open", Content: "我喜欢早上看新闻", UpdatedAt: presenceNow}}}
	if got := renderPresent(t, context.Background(), store); !strings.Contains(got, "Woken by: owner message") || !strings.Contains(got, "我喜欢早上看新闻") {
		t.Fatalf("present = %q", got)
	}
	woken := core.WithWake(context.Background(), "commitment #9: 提醒 owner 看 X")
	if got := renderPresent(t, woken, store); !strings.Contains(got, "Woken by: commitment #9") {
		t.Fatalf("present = %q", got)
	}
}

func TestPresenceExcludesResolvedThoughts(t *testing.T) {
	store := &memPresenceStore{items: []domain.MemoryRecord{{Kind: "thought", State: "resolved", Content: "old idea"}}}
	if strings.Contains(renderPresent(t, context.Background(), store), "old idea") {
		t.Fatal("resolved thought is active")
	}
	if store.items[0].State != "resolved" {
		t.Fatal("render mutated thought state")
	}
}

type fixedPersona string

func (p fixedPersona) Persona(context.Context) (domain.PersonaRevision, error) {
	return domain.PersonaRevision{Content: string(p)}, nil
}

// The persona keeps its own tokens and is the same text every call; a run
// without one does not start.
func TestPersonaKeepsItsTokensAndEndsTheCall(t *testing.T) {
	ctx := context.Background()
	counter, err := runtime.NewTokenCounter()
	if err != nil {
		t.Fatal(err)
	}
	const text = "You are Acorn. 写给 owner 的话用白话。"
	opened, reserve, err := persona{reader: fixedPersona(text), counter: counter}.Open(ctx, runtime.ContextRun{})
	if err != nil {
		t.Fatal(err)
	}
	if want, _ := counter.CountText(ctx, text); reserve != want {
		t.Fatalf("persona keeps %d tokens, want %d", reserve, want)
	}
	if got, err := opened.Render(ctx, 3); err != nil || got.Text != text || got.Sourced {
		t.Fatalf("persona = %+v, %v", got, err)
	}
	if _, _, err := (persona{reader: fixedPersona(" "), counter: counter}).Open(ctx, runtime.ContextRun{}); err == nil {
		t.Fatal("a blank persona opened")
	}
}
