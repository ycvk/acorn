package agent

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/ycvk/acorn/internal/config"
	"github.com/ycvk/acorn/internal/core"
	"github.com/ycvk/acorn/internal/oak/domain"
	"github.com/ycvk/acorn/internal/oak/presence"
	"github.com/ycvk/acorn/internal/runtime"
)

// present is the <presence> of every model call: the time and what woke the
// run, commitments, open thoughts and concerns, and what waits in the run's
// conversation. config.PresenceMaxTokens bounds it, so it keeps no tokens of
// its own.
type present struct {
	memory      domain.MemoryStore
	commitments domain.CommitmentStore
	followUps   domain.FollowUpStore
	goals       domain.GoalStore
	clock       func() time.Time
	counter     runtime.TokenCounter
}

func (s present) Open(_ context.Context, run runtime.ContextRun) (runtime.RunContext, int, error) {
	if run.Location == nil {
		return nil, 0, errors.New("presence requires a location")
	}
	return runPresent{source: s, location: run.Location}, 0, nil
}

type runPresent struct {
	source   present
	location *time.Location
}

func (p runPresent) Render(ctx context.Context, _ int64) (runtime.ContextText, error) {
	rendered, err := p.render(ctx)
	if err != nil {
		return runtime.ContextText{}, fmt.Errorf("render presence: %w", err)
	}
	return runtime.ContextText{Text: rendered}, nil
}

func (p runPresent) render(ctx context.Context) (string, error) {
	s := p.source
	now := s.clock()
	commitments, err := s.commitments.ListCommitments(ctx, true)
	if err != nil {
		return "", err
	}
	occurrences, err := s.commitments.ListDueOccurrences(ctx)
	if err != nil {
		return "", err
	}
	thoughts, err := s.memory.ListMemoryRecords(ctx, domain.MemoryQuery{Mode: "current", Kind: "thought", Limit: 20})
	if err != nil {
		return "", err
	}
	concerns, err := s.memory.ListConcerns(ctx, true)
	if err != nil {
		return "", err
	}
	followUps, goal, err := s.conversationWork(ctx)
	if err != nil {
		return "", err
	}
	return presence.Render(presence.RenderInput{
		Now:         now,
		Location:    p.location,
		Wake:        wakeOrDefault(ctx),
		Commitments: commitments,
		Occurrences: occurrences,
		FollowUps:   followUps,
		Goal:        goal,
		Thoughts:    thoughts,
		Concerns:    concerns,
		MaxTokens:   config.PresenceMaxTokens,
		Count:       func(text string) (int, error) { return s.counter.CountText(ctx, text) },
	})
}

// conversationWork is what waits in the run's conversation: its follow-ups
// and its active goal, nil when it has none.
func (s present) conversationWork(ctx context.Context) ([]domain.FollowUp, *domain.Goal, error) {
	sessionID := core.CurrentSessionID(ctx)
	if sessionID == "" {
		return nil, nil, nil
	}
	followUps, err := s.followUps.WaitingFollowUps(ctx, sessionID)
	if err != nil {
		return nil, nil, err
	}
	goal, err := s.goals.ActiveGoal(ctx, sessionID)
	if errors.Is(err, domain.ErrGoalNotFound) {
		return followUps, nil, nil
	}
	if err != nil {
		return nil, nil, err
	}
	return followUps, &goal, nil
}

func wakeOrDefault(ctx context.Context) string {
	if wake := core.CurrentWake(ctx); wake != "" {
		return wake
	}
	return "owner message"
}

// PersonaReader reads the owner's current persona.
type PersonaReader interface {
	Persona(ctx context.Context) (domain.PersonaRevision, error)
}

// persona is the owner's persona as the run starts, the last text of every
// model call: who the agent is and how it writes to the owner.
type persona struct {
	reader  PersonaReader
	counter runtime.TokenCounter
}

func (s persona) Open(ctx context.Context, _ runtime.ContextRun) (runtime.RunContext, int, error) {
	current, err := s.reader.Persona(ctx)
	if err != nil {
		return nil, 0, err
	}
	if strings.TrimSpace(current.Content) == "" {
		return nil, 0, errors.New("a run requires the persona")
	}
	tokens, err := s.counter.CountText(ctx, current.Content)
	if err != nil {
		return nil, 0, err
	}
	return runPersona(current.Content), tokens, nil
}

type runPersona string

func (p runPersona) Render(context.Context, int64) (runtime.ContextText, error) {
	return runtime.ContextText{Text: string(p)}, nil
}
