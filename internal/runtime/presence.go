package runtime

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/cloudwego/eino/adk"
	einomodel "github.com/cloudwego/eino/components/model"
	"github.com/cloudwego/eino/schema"

	"github.com/ycvk/acorn/internal/config"
	"github.com/ycvk/acorn/internal/core"
	"github.com/ycvk/acorn/internal/oak/domain"
	"github.com/ycvk/acorn/internal/oak/presence"
)

// presenceMiddleware appends the rendered present and then the owner's
// persona as system messages to the input of every model call, so the persona
// is the last text before every reply, however much tool output and history
// come before it. Neither message is written back to agent state: they never
// reach history or summarization, and the unchanged prefix keeps prompt
// caching across iterations. Each distinct rendering is saved as a context
// snapshot and referenced by a presence.snapshot event.
type presenceMiddleware struct {
	*adk.TypedBaseChatModelAgentMiddleware[*schema.AgenticMessage]
	store       core.SourceStore
	memory      domain.MemoryStore
	commitments domain.CommitmentStore
	followUps   domain.FollowUpStore
	goals       domain.GoalStore
	events      core.EventAppender
	clock       func() time.Time
	location    *time.Location
	maxTokens   int
	inputLimit  int
	counter     TokenCounter
	instruction string
	persona     string
	runID       string
	runMemory   *runMemory

	mu       sync.Mutex
	lastHash string
}

func newPresenceMiddleware(deps RuntimeDeps, counter TokenCounter, runID string, location *time.Location, persona string) (*presenceMiddleware, error) {
	if location == nil {
		return nil, errors.New("presence middleware requires a location")
	}
	if strings.TrimSpace(persona) == "" {
		return nil, errors.New("presence middleware requires the persona")
	}
	inputBudget, err := deps.Config.InputTokenBudget()
	if err != nil {
		return nil, err
	}
	return &presenceMiddleware{
		inputLimit:                        inputBudget + config.PresenceMaxTokens + config.CompactMarginTokens,
		TypedBaseChatModelAgentMiddleware: &adk.TypedBaseChatModelAgentMiddleware[*schema.AgenticMessage]{},
		store:                             deps.MemoryStore,
		memory:                            deps.MemoryStore,
		commitments:                       deps.Commitments,
		followUps:                         deps.FollowUps,
		goals:                             deps.Goals,
		events:                            deps.Store,
		clock:                             deps.Clock,
		location:                          location,
		maxTokens:                         config.PresenceMaxTokens,
		counter:                           counter,
		persona:                           persona,
		runID:                             runID,
	}, nil
}

// BeforeAgent records the instruction as earlier handlers left it, so the
// snapshot holds exactly what the model receives.
func (m *presenceMiddleware) BeforeAgent(ctx context.Context, runCtx *adk.ChatModelAgentContext) (context.Context, *adk.ChatModelAgentContext, error) {
	m.mu.Lock()
	m.instruction = runCtx.Instruction
	if m.runMemory != nil {
		m.runMemory.instruction = runCtx.Instruction
	}
	m.mu.Unlock()
	return ctx, runCtx, nil
}

func (m *presenceMiddleware) WrapModel(_ context.Context, model einomodel.AgenticModel, _ *adk.TypedModelContext[*schema.AgenticMessage]) (einomodel.AgenticModel, error) {
	return &presenceModel{inner: model, mw: m}, nil
}

type presenceModel struct {
	inner einomodel.AgenticModel
	mw    *presenceMiddleware
}

func (p *presenceModel) Generate(ctx context.Context, input []*schema.AgenticMessage, opts ...einomodel.Option) (*schema.AgenticMessage, error) {
	withPresence, err := p.mw.withPresence(ctx, input)
	if err != nil {
		return nil, err
	}
	if err := p.mw.checkBudget(ctx, withPresence, opts); err != nil {
		return nil, err
	}
	return p.inner.Generate(ctx, withPresence, opts...)
}

func (p *presenceModel) Stream(ctx context.Context, input []*schema.AgenticMessage, opts ...einomodel.Option) (*schema.StreamReader[*schema.AgenticMessage], error) {
	withPresence, err := p.mw.withPresence(ctx, input)
	if err != nil {
		return nil, err
	}
	if err := p.mw.checkBudget(ctx, withPresence, opts); err != nil {
		return nil, err
	}
	return p.inner.Stream(ctx, withPresence, opts...)
}

// withPresence returns a new slice: input followed by the present and the
// persona.
func (m *presenceMiddleware) withPresence(ctx context.Context, input []*schema.AgenticMessage) ([]*schema.AgenticMessage, error) {
	rendered, err := m.render(ctx)
	if err != nil {
		return nil, fmt.Errorf("render presence: %w", err)
	}
	if err := m.recordSnapshot(ctx, rendered); err != nil {
		return nil, err
	}
	out := make([]*schema.AgenticMessage, 0, len(input)+3)
	out = append(out, input...)
	if m.runMemory != nil {
		memoryText, err := m.runMemory.render(ctx)
		if err != nil {
			return nil, err
		}
		out = append(out, schema.SystemAgenticMessage(memoryText))
	}
	return append(out, schema.SystemAgenticMessage(rendered), schema.SystemAgenticMessage(m.persona)), nil
}

func (m *presenceMiddleware) render(ctx context.Context) (string, error) {
	now := m.clock()
	commitments, err := m.commitments.ListCommitments(ctx, true)
	if err != nil {
		return "", err
	}
	occurrences, err := m.commitments.ListDueOccurrences(ctx)
	if err != nil {
		return "", err
	}
	thoughts, err := m.memory.ListMemoryRecords(ctx, domain.MemoryQuery{Mode: "current", Kind: "thought", Limit: 20})
	if err != nil {
		return "", err
	}
	concerns, err := m.memory.ListConcerns(ctx, true)
	if err != nil {
		return "", err
	}
	followUps, goal, err := m.conversationWork(ctx)
	if err != nil {
		return "", err
	}
	return presence.Render(presence.RenderInput{
		Now:         now,
		Location:    m.location,
		Wake:        wakeOrDefault(ctx),
		Commitments: commitments,
		Occurrences: occurrences,
		FollowUps:   followUps,
		Goal:        goal,
		Thoughts:    thoughts,
		Concerns:    concerns,
		MaxTokens:   m.maxTokens,
		Count:       func(text string) (int, error) { return m.counter.CountText(ctx, text) },
	})
}

// conversationWork is what waits in the run's conversation: its follow-ups
// and its active goal, nil when it has none.
func (m *presenceMiddleware) conversationWork(ctx context.Context) ([]domain.FollowUp, *domain.Goal, error) {
	sessionID := core.CurrentSessionID(ctx)
	if sessionID == "" {
		return nil, nil, nil
	}
	followUps, err := m.followUps.WaitingFollowUps(ctx, sessionID)
	if err != nil {
		return nil, nil, err
	}
	goal, err := m.goals.ActiveGoal(ctx, sessionID)
	if errors.Is(err, domain.ErrGoalNotFound) {
		return followUps, nil, nil
	}
	if err != nil {
		return nil, nil, err
	}
	return followUps, &goal, nil
}

func (m *presenceMiddleware) recordSnapshot(ctx context.Context, rendered string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	content := m.instruction + "\n\n" + rendered + "\n\n" + m.persona
	sum := sha256.Sum256([]byte(content))
	hash := hex.EncodeToString(sum[:])
	if hash == m.lastHash {
		return nil
	}
	if err := m.store.SaveContextSnapshot(ctx, hash, content); err != nil {
		return err
	}
	if _, err := m.events.AppendEvent(ctx, m.runID, "presence.snapshot", map[string]any{"hash": hash}); err != nil {
		return fmt.Errorf("append presence.snapshot event: %w", err)
	}
	m.lastHash = hash
	return nil
}

func wakeOrDefault(ctx context.Context) string {
	if wake := core.CurrentWake(ctx); wake != "" {
		return wake
	}
	return "owner message"
}

func (m *presenceMiddleware) checkBudget(ctx context.Context, messages []*schema.AgenticMessage, opts []einomodel.Option) error {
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
