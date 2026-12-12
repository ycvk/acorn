package agent

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/ycvk/acorn/internal/core"
	"github.com/ycvk/acorn/internal/oak/domain"
	"github.com/ycvk/acorn/internal/oak/memory"
	"github.com/ycvk/acorn/internal/runtime"
)

// Recaller recalls memory for a run and revalidates what it recalled.
type Recaller interface {
	Recall(context.Context, domain.MemoryQuery) (domain.MemoryRecall, error)
	RefreshRecall(context.Context, domain.MemoryRecall) (domain.MemoryRecall, error)
}

// memoryContext is the <memory_context> of every model call: the owner's
// portrait, what automatic recall found for the run's input and the run's own
// sources, within a share of what the run has left.
type memoryContext struct {
	recaller Recaller
	store    domain.MemoryStore
	counter  runtime.TokenCounter
}

func (s memoryContext) Open(_ context.Context, run runtime.ContextRun) (runtime.RunContext, int, error) {
	if run.Available <= run.InputTokens+512 {
		return nil, 0, fmt.Errorf("run input and tools exceed context budget (%d available)", run.Available)
	}
	budget := min(memory.ContextTokens, max(256, (run.Available-run.InputTokens-512)/3))
	query := run.Input
	// The names of the files the owner sent are part of what they asked about,
	// and all there is when the message has no text.
	for _, name := range run.FileNames {
		query = strings.TrimSpace(query + "\n" + name)
	}
	if run.Wake != "" {
		query = run.Wake + "\n" + query
	}
	// Query input is bounded independently from complete recent history.
	runes := []rune(query)
	if len(runes) > 2048 {
		query = string(runes[:2048])
	}
	return &runMemoryContext{source: s, runID: run.RunID, query: query, budget: budget}, budget, nil
}

// runMemoryContext is the memory context of one run. It recalls on its first
// rendering and revalidates the recall on each.
type runMemoryContext struct {
	source   memoryContext
	runID    string
	query    string
	budget   int
	recalled bool
	recall   domain.MemoryRecall
}

func (m *runMemoryContext) Render(ctx context.Context, epoch int64) (runtime.ContextText, error) {
	if !m.recalled {
		recall, err := m.source.recaller.Recall(ctx, domain.MemoryQuery{Query: m.query, Mode: "current", Depth: "standard", MaxTokens: m.budget})
		if err != nil {
			return runtime.ContextText{}, fmt.Errorf("automatic recall: %w", err)
		}
		if recall.Epoch != epoch {
			return runtime.ContextText{}, core.ErrMemoryExcluded
		}
		m.recall, m.recalled = recall, true
	}
	refreshed, err := m.source.recaller.RefreshRecall(ctx, m.recall)
	if err != nil {
		return runtime.ContextText{}, err
	}
	m.recall = refreshed
	lines, err := m.source.store.Portrait(ctx)
	if err != nil {
		return runtime.ContextText{}, err
	}
	var portrait []string
	for _, line := range lines {
		if line.State == domain.PortraitLineShown {
			portrait = append(portrait, line.Content)
		}
	}
	// Publish current-run source IDs for synchronous keep/correct/settle calls.
	current, err := m.source.store.RunMemorySources(ctx, m.runID)
	if err != nil {
		return runtime.ContextText{}, err
	}
	type sourceRef struct {
		ID      string `json:"id"`
		Speaker string `json:"speaker"`
		Tool    string `json:"tool,omitempty"`
	}
	refs := make([]sourceRef, 0, len(current))
	for _, s := range current {
		refs = append(refs, sourceRef{s.ID, s.Speaker, s.ToolName})
	}
	value := struct {
		Portrait []string            `json:"owner_portrait,omitempty"`
		Recall   domain.MemoryRecall `json:"recall"`
		Current  []sourceRef         `json:"current_run_sources"`
	}{portrait, m.recall, refs}
	data, err := json.Marshal(value)
	if err != nil {
		return runtime.ContextText{}, err
	}
	for {
		n, err := m.source.counter.CountText(ctx, string(data))
		if err != nil {
			return runtime.ContextText{}, err
		}
		if n <= m.budget {
			break
		}
		if len(value.Recall.Hits) > 0 {
			value.Recall.Hits = value.Recall.Hits[:len(value.Recall.Hits)-1]
		} else if len(value.Recall.Sources) > 0 {
			value.Recall.Sources = value.Recall.Sources[:len(value.Recall.Sources)-1]
		} else if len(value.Portrait) > 0 {
			value.Portrait = value.Portrait[:len(value.Portrait)-1]
		} else {
			return runtime.ContextText{}, fmt.Errorf("memory source references exceed %d-token budget", m.budget)
		}
		data, err = json.Marshal(value)
		if err != nil {
			return runtime.ContextText{}, err
		}
	}
	// The run's replies and tool results derive from what the model reads:
	// the recall kept within budget and the run's own sources, beside the
	// history the runtime adds. Forgetting rewrites the portrait itself, so
	// its sources stay out.
	out := runtime.ContextText{Text: "<memory_context>\n" + string(data) + "\n</memory_context>", Sourced: true}
	for _, hit := range value.Recall.Hits {
		out.SourceIDs = append(out.SourceIDs, hit.Record.SourceIDs...)
		out.RecordIDs = append(out.RecordIDs, hit.Record.ID)
	}
	for _, s := range value.Recall.Sources {
		out.SourceIDs = append(out.SourceIDs, s.ID)
	}
	for _, s := range current {
		out.SourceIDs = append(out.SourceIDs, s.ID)
	}
	return out, nil
}
