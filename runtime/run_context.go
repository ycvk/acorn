package runtime

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"strings"
	"sync"

	"github.com/cloudwego/eino/adk"
	einomodel "github.com/cloudwego/eino/components/model"
	"github.com/cloudwego/eino/schema"

	"github.com/ycvk/acorn/config"
	"github.com/ycvk/acorn/core"
)

// contextMiddleware appends the run's contexts as system messages to the
// input of every model call, in order, so the last of them is the last text
// before every reply, however much tool output and history come before it.
// None is written back to agent state: they never reach history or
// summarization, and the unchanged prefix keeps prompt caching across
// iterations. The texts that cite no sources are saved after the instruction
// as one snapshot, whenever it changes, and referenced by a presence.snapshot
// event.
type contextMiddleware struct {
	*adk.TypedBaseChatModelAgentMiddleware[*schema.AgenticMessage]
	memory     *runMemory
	barrier    *eventBarrier
	events     core.EventAppender
	inputLimit int
	counter    TokenCounter
	runID      string

	mu       sync.Mutex
	lastHash string
}

func newContextMiddleware(deps RuntimeDeps, counter TokenCounter, runID string, memory *runMemory, barrier *eventBarrier) (*contextMiddleware, error) {
	inputBudget, err := deps.Config.InputTokenBudget()
	if err != nil {
		return nil, err
	}
	return &contextMiddleware{
		TypedBaseChatModelAgentMiddleware: &adk.TypedBaseChatModelAgentMiddleware[*schema.AgenticMessage]{},
		inputLimit:                        inputBudget + config.PresenceMaxTokens + config.CompactMarginTokens,
		memory:                            memory,
		barrier:                           barrier,
		events:                            deps.Store,
		counter:                           counter,
		runID:                             runID,
	}, nil
}

// BeforeAgent records the instruction as earlier handlers left it, so the
// snapshot holds exactly what the model receives.
func (m *contextMiddleware) BeforeAgent(ctx context.Context, runCtx *adk.ChatModelAgentContext) (context.Context, *adk.ChatModelAgentContext, error) {
	m.mu.Lock()
	m.memory.instruction = runCtx.Instruction
	m.mu.Unlock()
	return ctx, runCtx, nil
}

func (m *contextMiddleware) WrapModel(_ context.Context, model einomodel.AgenticModel, _ *adk.TypedModelContext[*schema.AgenticMessage]) (einomodel.AgenticModel, error) {
	return &contextModel{inner: model, mw: m}, nil
}

type contextModel struct {
	inner einomodel.AgenticModel
	mw    *contextMiddleware
}

func (p *contextModel) Generate(ctx context.Context, input []*schema.AgenticMessage, opts ...einomodel.Option) (*schema.AgenticMessage, error) {
	withContexts, err := p.mw.callInput(ctx, input, opts)
	if err != nil {
		return nil, err
	}
	return p.inner.Generate(ctx, withContexts, opts...)
}

func (p *contextModel) Stream(ctx context.Context, input []*schema.AgenticMessage, opts ...einomodel.Option) (*schema.StreamReader[*schema.AgenticMessage], error) {
	withContexts, err := p.mw.callInput(ctx, input, opts)
	if err != nil {
		return nil, err
	}
	return p.inner.Stream(ctx, withContexts, opts...)
}

// callInput is what a model call reads: input followed by the run's contexts,
// rendered once every event before this call is stored.
func (m *contextMiddleware) callInput(ctx context.Context, input []*schema.AgenticMessage, opts []einomodel.Option) ([]*schema.AgenticMessage, error) {
	if err := m.barrier.wait(ctx); err != nil {
		return nil, err
	}
	withContexts, err := m.withContexts(ctx, input)
	if err != nil {
		return nil, err
	}
	return withContexts, m.checkBudget(ctx, withContexts, opts)
}

// withContexts returns a new slice: input followed by the run's contexts.
func (m *contextMiddleware) withContexts(ctx context.Context, input []*schema.AgenticMessage) ([]*schema.AgenticMessage, error) {
	texts, err := m.memory.render(ctx)
	if err != nil {
		return nil, err
	}
	out := make([]*schema.AgenticMessage, 0, len(input)+len(texts))
	out = append(out, input...)
	var unsourced []string
	for _, text := range texts {
		// A source with nothing to say this run adds no message.
		if text.Text == "" {
			continue
		}
		out = append(out, schema.SystemAgenticMessage(text.Text))
		if !text.Sourced {
			unsourced = append(unsourced, text.Text)
		}
	}
	if err := m.recordSnapshot(ctx, unsourced); err != nil {
		return nil, err
	}
	return out, nil
}

func (m *contextMiddleware) recordSnapshot(ctx context.Context, texts []string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	content := strings.Join(append([]string{m.memory.instruction}, texts...), "\n\n")
	sum := sha256.Sum256([]byte(content))
	hash := hex.EncodeToString(sum[:])
	if hash == m.lastHash {
		return nil
	}
	if err := m.memory.store.SaveContextSnapshot(ctx, hash, content); err != nil {
		return err
	}
	if _, err := m.events.AppendEvent(ctx, m.runID, "presence.snapshot", map[string]any{"hash": hash}); err != nil {
		return fmt.Errorf("append presence.snapshot event: %w", err)
	}
	m.lastHash = hash
	return nil
}

func (m *contextMiddleware) checkBudget(ctx context.Context, messages []*schema.AgenticMessage, opts []einomodel.Option) error {
	options := einomodel.GetCommonOptions(nil, opts...)
	n, err := m.counter.CountMessages(ctx, messages, options.Tools)
	if err != nil {
		return err
	}
	if n > m.inputLimit {
		return fmt.Errorf("model input exceeds available context: %d tokens, limit %d", n, m.inputLimit)
	}
	return nil
}
