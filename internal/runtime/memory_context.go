package runtime

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"github.com/cloudwego/eino/adk"
	einotool "github.com/cloudwego/eino/components/tool"
	"github.com/cloudwego/eino/schema"
	"github.com/ycvk/acorn/internal/core"
	"github.com/ycvk/acorn/internal/history"
)

// ThreadHistory loads the history of a run's thread through its input;
// after, when positive, leaves out the messages up to it.
type ThreadHistory interface {
	History(ctx context.Context, runID, session string, after, through int64, budget int) (history.History, error)
}

// runMemory belongs to one runner attempt. Its epoch is also the checkpoint
// visibility version. It never changes the source messages owned by callers.
type runMemory struct {
	instruction string
	epoch       atomic.Int64
	history     history.History
	images      map[int64][]*schema.UserInputImage
	owner       ownerFiles
	// contexts follow the input of every model call; reserved is the tokens
	// they keep.
	contexts []RunContext
	reserved int
	store    core.SourceStore
	runID    string
	clock    func() time.Time
}

func prepareRunMemory(ctx context.Context, deps RuntimeDeps, req RunnerBuildRequest, instruction string, location *time.Location, catalogTokens int, owner ownerFiles) (*runMemory, error) {
	counter, err := NewTokenCounter()
	if err != nil {
		return nil, err
	}
	available, err := deps.Config.InputTokenBudget()
	if err != nil {
		return nil, err
	}
	instructionTokens, err := counter.CountText(ctx, instruction)
	if err != nil {
		return nil, err
	}
	available -= instructionTokens + catalogTokens + 512
	sources, err := deps.Sources.RunMemorySources(ctx, req.RunID)
	if err != nil {
		return nil, err
	}
	var through int64
	var current []core.MemorySource
	for _, s := range sources {
		if s.Kind == "message" && s.Speaker != "assistant" {
			id, err := strconv.ParseInt(s.ObjectID, 10, 64)
			if err != nil {
				return nil, err
			}
			if id > through {
				through = id
				current = []core.MemorySource{s}
			}
		}
	}
	if through == 0 {
		return nil, errors.New("run has no bound memory input source")
	}
	inputTokens, err := counter.CountText(ctx, current[0].Content)
	if err != nil {
		return nil, err
	}
	run := ContextRun{RunID: req.RunID, SessionID: req.SessionID, Wake: req.Wake, Input: current[0].Content, Location: location}
	for _, file := range owner.byMessage[through] {
		if file.InlineImage() {
			inputTokens += core.ImageInputTokens
		}
		run.FileNames = append(run.FileNames, file.Name)
	}
	run.InputTokens = inputTokens
	contexts := make([]RunContext, len(deps.Extension.Contexts))
	reserved, room := 0, available
	for i := len(contexts) - 1; i >= 0; i-- {
		room = available - reserved
		run.Available = room
		opened, reserve, err := deps.Extension.Contexts[i].Open(ctx, run)
		if err != nil {
			return nil, err
		}
		contexts[i] = opened
		reserved += reserve
	}
	historyBudget := min(available-reserved, max(history.HistoryTokens, inputTokens+128))
	if historyBudget < 256 {
		return nil, fmt.Errorf("run input and tools exceed context budget (%d available)", room)
	}
	var after int64
	if req.Standalone {
		after = through - 1
	}
	thread, err := deps.History.History(ctx, req.RunID, req.SessionID, after, through, historyBudget)
	if err != nil {
		return nil, fmt.Errorf("thread history: %w", err)
	}
	images, err := ownerFileImages(ctx, deps.Files, req.SessionID, owner, thread.Messages)
	if err != nil {
		return nil, err
	}
	m := &runMemory{instruction: instruction, history: thread, images: images, owner: owner, contexts: contexts, reserved: reserved, store: deps.Sources, runID: req.RunID, clock: deps.Clock}
	m.epoch.Store(thread.Epoch)
	if _, err := m.render(ctx); err != nil {
		return nil, err
	}
	return m, nil
}

func (m *runMemory) messages() []*schema.AgenticMessage {
	var messages []*schema.AgenticMessage
	if m.history.Summary != nil {
		msg := schema.SystemAgenticMessage("<thread_summary>\n" + m.history.Summary.Content + "\n</thread_summary>")
		msg.Extra = map[string]any{"memory_summary": true}
		messages = append(messages, msg)
	}
	for _, item := range m.history.Messages {
		if item.Role != "user" && item.Role != "assistant" && item.Role != core.MessageRoleWake {
			continue
		}
		text := item.Content
		if note := m.owner.note(item.ID); note != "" {
			text = strings.TrimSpace(text + "\n\n" + note)
		}
		msg := schema.UserAgenticMessage(text)
		for _, image := range m.images[item.ID] {
			msg.ContentBlocks = append(msg.ContentBlocks, schema.NewContentBlock(image))
		}
		if item.Role == "assistant" {
			msg = &schema.AgenticMessage{Role: schema.AgenticRoleTypeAssistant, ContentBlocks: []*schema.ContentBlock{{Type: schema.ContentBlockTypeAssistantGenText, AssistantGenText: &schema.AssistantGenText{Text: item.Content}}}}
		}
		msg.Extra = map[string]any{"memory_source_id": core.MessageSourceID(item.ID)}
		messages = append(messages, msg)
	}
	return messages
}

// render renders the run's contexts for the next model call, saving each
// sourced one as a snapshot with the sources and records it was built from
// and the thread history the run read.
func (m *runMemory) render(ctx context.Context) ([]ContextText, error) {
	epoch := m.epoch.Load()
	out := make([]ContextText, 0, len(m.contexts))
	for _, source := range m.contexts {
		text, err := source.Render(ctx, epoch)
		if err != nil {
			return nil, err
		}
		if text.Sourced {
			sum := sha256.Sum256([]byte(text.Text))
			hash := hex.EncodeToString(sum[:])
			if err := m.store.SaveContextSnapshot(ctx, hash, text.Text); err != nil {
				return nil, err
			}
			sources := append(slices.Clone(m.history.SourceIDs), text.SourceIDs...)
			if err := m.store.SaveMemorySnapshotRefs(ctx, hash, m.runID, sources, text.RecordIDs, epoch); err != nil {
				return nil, err
			}
		}
		out = append(out, text)
	}
	return out, nil
}

type memoryVisibilityMiddleware struct {
	*adk.TypedBaseChatModelAgentMiddleware[*schema.AgenticMessage]
	memory *runMemory
	// forgetTool is the tool whose result confirms an exclusion.
	forgetTool string
}

// The visibility hook precedes Eino summarization. A changed exclusion epoch
// reconstructs source-backed history and removes generated state derived from
// the older input, including compacted summaries and prior tool arguments.
func (m *memoryVisibilityMiddleware) BeforeModelRewriteState(ctx context.Context, state *adk.TypedChatModelAgentState[*schema.AgenticMessage], _ *adk.TypedModelContext[*schema.AgenticMessage]) (context.Context, *adk.TypedChatModelAgentState[*schema.AgenticMessage], error) {
	epoch, err := m.memory.store.MemoryEpoch(ctx)
	if err != nil {
		return ctx, nil, err
	}
	if epoch == m.memory.epoch.Load() {
		return ctx, state, nil
	}
	thread := m.memory.history
	thread.Summary = nil
	thread.SourceIDs = nil
	thread.Messages = nil
	for _, msg := range m.memory.history.Messages {
		id := core.MessageSourceID(msg.ID)
		source, err := m.memory.store.LoadThreadSource(ctx, id)
		if errors.Is(err, core.ErrMemoryExcluded) {
			continue
		}
		if err != nil {
			return ctx, nil, err
		}
		msg.Content = source.Content
		thread.Messages = append(thread.Messages, msg)
		thread.SourceIDs = append(thread.SourceIDs, id)
	}
	thread.Epoch = epoch
	m.memory.history = thread
	m.memory.epoch.Store(epoch)
	clone := *state
	clone.Messages = m.memory.messages()
	if m.memory.instruction != "" {
		clone.Messages = append([]*schema.AgenticMessage{schema.SystemAgenticMessage(m.memory.instruction)}, clone.Messages...)
	}
	// Preserve the verified outcome while removing source-bearing tool history.
	status := "Cancellation completion is unconfirmed; report that limitation and do not claim full completion."
	if memoryForgetConfirmed(state.Messages, epoch, m.forgetTool) {
		status = "Affected executions have stopped; acknowledge the completed memory update."
	}
	clone.Messages = append(clone.Messages, schema.UserAgenticMessage(fmt.Sprintf("Memory exclusion version %d is committed. %s Continue from the visible conversation without repeating excluded information.", epoch, status)))
	return ctx, &clone, nil
}

func (m *memoryVisibilityMiddleware) WrapInvokableToolCall(_ context.Context, next adk.InvokableToolCallEndpoint, _ *adk.ToolContext) (adk.InvokableToolCallEndpoint, error) {
	return func(ctx context.Context, args string, opts ...einotool.Option) (string, error) {
		epoch, err := m.memory.store.MemoryEpoch(ctx)
		if err != nil {
			return "", err
		}
		if epoch != m.memory.epoch.Load() {
			return "", core.ErrMemoryExcluded
		}
		return next(ctx, args, opts...)
	}, nil
}

// memoryForgetConfirmed reports whether a successful result of tool in
// messages confirms the exclusion at epoch.
func memoryForgetConfirmed(messages []*schema.AgenticMessage, epoch int64, tool string) bool {
	if tool == "" {
		return false
	}
	for _, message := range messages {
		for _, block := range message.ContentBlocks {
			result := block.FunctionToolResult
			if result == nil || result.Name != tool {
				continue
			}
			for _, content := range result.Content {
				if content.Text == nil {
					continue
				}
				var exclusion core.MemoryForgetResult
				if err := json.Unmarshal([]byte(content.Text.Text), &exclusion); err == nil && exclusion.Version == epoch && (len(exclusion.SourceIDs) > 0 || len(exclusion.RecordIDs) > 0) {
					return true
				}
			}
		}
	}
	return false
}
