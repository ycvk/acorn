// Package agent is what the personal agent adds to every run of the runtime:
// its instruction, the memory, presence and persona after the input of every
// model call, notes on the owner's messages, hooks, metering and the news
// tools the owner decides on.
package agent

import (
	"context"
	"errors"
	"fmt"
	"time"

	einomodel "github.com/cloudwego/eino/components/model"

	"github.com/ycvk/acorn/internal/oak/domain"
	"github.com/ycvk/acorn/internal/oak/memory"
	"github.com/ycvk/acorn/internal/runtime"
)

// Store is what the extension reads and writes.
type Store interface {
	domain.MemoryStore
	domain.CommitmentStore
	domain.FollowUpStore
	domain.GoalStore
	domain.StoryMessageLister
	ThreadViewLister
	OwnerReader
	PersonaReader
	RunWoken
	NewsLoader
	CodingReader
}

// Memory recalls for runs and meters the calls the runtime makes for them.
type Memory interface {
	Recaller
	Meter(operation string, model einomodel.AgenticModel) einomodel.AgenticModel
}

type Config struct {
	Store    Store
	Memory   Memory
	Work     WorkHost
	FollowUp FollowUpToolDeps
	Clock    func() time.Time
}

// New is the extension of every run.
func New(cfg Config) (runtime.Extension, error) {
	if cfg.Store == nil || cfg.Memory == nil || cfg.Work == nil || cfg.Clock == nil {
		return runtime.Extension{}, errors.New("agent extension requires store, memory, work host and clock")
	}
	counter, err := runtime.NewTokenCounter()
	if err != nil {
		return runtime.Extension{}, err
	}
	return runtime.Extension{
		Instruction: instruction(cfg.Store),
		Contexts: []runtime.ContextSource{
			memoryContext{recaller: cfg.Memory, store: cfg.Store, counter: counter},
			present{memory: cfg.Store, commitments: cfg.Store, followUps: cfg.Store, goals: cfg.Store, clock: cfg.Clock, counter: counter},
			persona{reader: cfg.Store, counter: counter},
			codingContext{reader: cfg.Store, counter: counter},
		},
		MessageNotes: []runtime.MessageNotes{
			func(ctx context.Context, sessionID string) (map[int64]string, error) {
				return loadViewActionNotes(ctx, cfg.Store, sessionID)
			},
			func(ctx context.Context, sessionID string) (map[int64]string, error) {
				return loadStoryMessageNotes(ctx, cfg.Store, sessionID)
			},
		},
		// Work of deleted conversations must be gone before the next run
		// reads the agent's files; a run that cannot remove it does not
		// start.
		BeforeRun: func(ctx context.Context) error {
			if err := removeForgottenWork(ctx, cfg.Store, cfg.Work); err != nil {
				return fmt.Errorf("remove the work of deleted conversations: %w", err)
			}
			return nil
		},
		Meter:        cfg.Memory.Meter,
		Scope:        memory.WithRun,
		Tools:        runTools(cfg.FollowUp),
		SubRunTools:  []string{"knowledge_search", "knowledge_read", "knowledge_list", "news_search", "feed_discover"},
		ForgetTool:   "memory_forget",
		OwnerDecides: ownerDecisions(cfg.Store, cfg.Store),
	}, nil
}
