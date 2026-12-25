package runtime

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/cloudwego/eino/adk"
	einotool "github.com/cloudwego/eino/components/tool"
	"github.com/cloudwego/eino/compose"
	"github.com/cloudwego/eino/schema"

	"github.com/ycvk/acorn/core"
)

// memSnapshots records the snapshots, their references and the events a
// run's contexts leave.
type memSnapshots struct {
	core.SourceStore
	mu        sync.Mutex
	snapshots map[string]string
	refs      map[string][]string
	events    []string
}

func newMemSnapshots() *memSnapshots {
	return &memSnapshots{snapshots: map[string]string{}, refs: map[string][]string{}}
}

func (s *memSnapshots) SaveContextSnapshot(_ context.Context, hash, content string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.snapshots[hash] = content
	return nil
}

func (s *memSnapshots) SaveMemorySnapshotRefs(_ context.Context, hash, _ string, sources, records []string, _ int64) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.refs[hash] = append(append(s.refs[hash], sources...), records...)
	return nil
}

func (s *memSnapshots) AppendEvent(_ context.Context, _ string, kind string, _ any) (core.EventRecord, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.events = append(s.events, kind)
	return core.EventRecord{}, nil
}

func (s *memSnapshots) snapshotEvents() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	n := 0
	for _, kind := range s.events {
		if kind == "presence.snapshot" {
			n++
		}
	}
	return n
}

// notedContext renders the notes written so far, so the context changes
// between model calls; sourced, it cites the note sources.
type notedContext struct {
	prefix  string
	sourced bool
	notes   *[]string
}

func (c notedContext) Render(context.Context, int64) (ContextText, error) {
	text := ContextText{Text: c.prefix + strings.Join(*c.notes, ","), Sourced: c.sourced}
	if c.sourced {
		text.SourceIDs = []string{"note:" + c.prefix}
		text.RecordIDs = []string{"record:" + c.prefix}
	}
	return text, nil
}

// fixedContext renders the same text every call.
type fixedContext string

func (c fixedContext) Render(context.Context, int64) (ContextText, error) {
	return ContextText{Text: string(c)}, nil
}

const lastContext = "You are Acorn. 写给 owner 的话用白话。"

func newTestContextMiddleware(t *testing.T, store *memSnapshots, contexts ...RunContext) *contextMiddleware {
	t.Helper()
	counter, err := NewTokenCounter()
	if err != nil {
		t.Fatalf("token counter: %v", err)
	}
	memory := &runMemory{contexts: contexts, store: store, runID: "run_1"}
	memory.history.SourceIDs = []string{"message:1"}
	return &contextMiddleware{
		TypedBaseChatModelAgentMiddleware: &adk.TypedBaseChatModelAgentMiddleware[*schema.AgenticMessage]{},
		memory:                            memory,
		barrier:                           newEventBarrier(),
		events:                            store,
		inputLimit:                        200000,
		counter:                           counter,
		runID:                             "run_1",
	}
}

// collectRun stores the events of a run whose contexts mw renders, as the
// executor does, until the run ends.
func collectRun(t *testing.T, store core.SessionStore, mw *contextMiddleware, iter *adk.AsyncIterator[*adk.TypedAgentEvent[*schema.AgenticMessage]]) {
	t.Helper()
	ctx := context.Background()
	state, err := (&Executor{store: store}).collectRunState(ctx, ctx, "run_1", "", iter, nil, &ActiveRunner{FailedCalls: newFailedToolCalls(), Barrier: mw.barrier})
	if err != nil || state.failure != nil {
		t.Fatalf("run: %v, %v", err, state.failure)
	}
}

// noteTool writes a note so the contexts change between model calls.
type noteTool struct{ notes *[]string }

func (noteTool) Info(context.Context) (*schema.ToolInfo, error) {
	return &schema.ToolInfo{Name: "note", Desc: "write a note"}, nil
}

func (t noteTool) InvokableRun(_ context.Context, args string, _ ...einotool.Option) (string, error) {
	*t.notes = append(*t.notes, args)
	return "ok", nil
}

func countText(messages []*schema.AgenticMessage, prefix string) int {
	n := 0
	for _, msg := range messages {
		if strings.HasPrefix(messageText(msg), prefix) {
			n++
		}
	}
	return n
}

func TestContextsEndEveryCallInOrderAndStayOutOfState(t *testing.T) {
	store := newMemSnapshots()
	notes := []string{"first"}
	mw := newTestContextMiddleware(t, store, notedContext{prefix: "<memory>", sourced: true, notes: &notes}, notedContext{prefix: "<present>", notes: &notes}, fixedContext(lastContext))
	model := &scriptedModel{replies: []*schema.AgenticMessage{
		toolCallReply("call_1", "note", `{"x":1}`),
		assistantMessage("done", nil),
	}}
	ctx := context.Background()
	agent, err := adk.NewTypedChatModelAgent(ctx, &adk.TypedChatModelAgentConfig[*schema.AgenticMessage]{
		Name:        "context_test",
		Description: "context test agent",
		Instruction: "Operating rules.",
		Model:       model,
		ToolsConfig: adk.ToolsConfig{ToolsNodeConfig: compose.ToolsNodeConfig{
			Tools:               []einotool.BaseTool{noteTool{notes: &notes}},
			ExecuteSequentially: true,
		}},
		Handlers:      []adk.TypedChatModelAgentMiddleware[*schema.AgenticMessage]{mw},
		MaxIterations: 5,
	})
	if err != nil {
		t.Fatalf("agent: %v", err)
	}
	runner := adk.NewTypedRunner(adk.TypedRunnerConfig[*schema.AgenticMessage]{Agent: agent})
	collectRun(t, &eventLogStore{}, mw, runner.Run(ctx, []adk.AgenticMessage{schema.UserAgenticMessage("hi")}))

	if len(model.inputs) != 2 {
		t.Fatalf("model calls = %d, want 2", len(model.inputs))
	}
	for i, input := range model.inputs {
		n := len(input)
		for j, prefix := range []string{"<memory>", "<present>", lastContext} {
			msg := input[n-3+j]
			if msg.Role != schema.AgenticRoleTypeSystem || !strings.HasPrefix(messageText(msg), prefix) {
				t.Fatalf("call %d: message %d from the end = %s %q, want %q", i, 3-j, msg.Role, messageText(msg), prefix)
			}
			if got := countText(input, prefix); got != 1 {
				t.Fatalf("call %d carries %q %d times; earlier ones leaked into state", i, prefix, got)
			}
		}
	}
	if !strings.Contains(messageText(model.inputs[1][len(model.inputs[1])-2]), `{"x":1}`) {
		t.Fatal("second call must see the note written by the tool")
	}
	if got := store.snapshotEvents(); got != 2 {
		t.Fatalf("snapshot events = %d; want one per distinct unsourced context", got)
	}
	var sourced, unsourced int
	for hash, content := range store.snapshots {
		switch {
		case strings.HasPrefix(content, "<memory>"):
			sourced++
			if refs := strings.Join(store.refs[hash], " "); refs != "message:1 note:<memory> record:<memory>" {
				t.Fatalf("sourced snapshot refs = %q, want the history, its sources and records", refs)
			}
		case strings.HasPrefix(content, "Operating rules.") && strings.HasSuffix(content, "\n\n"+lastContext):
			unsourced++
			if !strings.Contains(content, "\n\n<present>") || strings.Contains(content, "<memory>") {
				t.Fatalf("unsourced snapshot = %q", content)
			}
		default:
			t.Fatalf("unexpected snapshot %q", content)
		}
	}
	if sourced != 2 || unsourced != 2 {
		t.Fatalf("snapshots: %d sourced, %d unsourced; want two of each", sourced, unsourced)
	}
}

func TestUnsourcedSnapshotOnlyWhenRenderChanges(t *testing.T) {
	store := newMemSnapshots()
	mw := newTestContextMiddleware(t, store, fixedContext("<present>"), fixedContext(lastContext))
	input := []*schema.AgenticMessage{schema.UserAgenticMessage("hi")}
	for range 3 {
		out, err := mw.withContexts(context.Background(), input)
		if err != nil {
			t.Fatalf("with contexts: %v", err)
		}
		if len(out) != 3 || len(input) != 1 {
			t.Fatalf("contexts must be appended to a copy: out=%d input=%d", len(out), len(input))
		}
		if messageText(out[2]) != lastContext {
			t.Fatalf("last message = %q, want the last context", messageText(out[2]))
		}
	}
	if got := store.snapshotEvents(); got != 1 {
		t.Fatalf("snapshot events = %d, want 1 for unchanged contexts", got)
	}
}

// slowResults is an event log that takes its time to store a tool result.
type slowResults struct{ eventLogStore }

func (s *slowResults) AppendEvent(ctx context.Context, runID, kind string, payload any) (core.EventRecord, error) {
	if kind == "tool.call.succeeded" {
		time.Sleep(50 * time.Millisecond)
	}
	return s.eventLogStore.AppendEvent(ctx, runID, kind, payload)
}

// storedResults renders how many tool results are stored.
type storedResults struct{ log *slowResults }

func (c storedResults) Render(context.Context, int64) (ContextText, error) {
	c.log.mu.Lock()
	defer c.log.mu.Unlock()
	n := 0
	for _, event := range c.log.events {
		if event.kind == "tool.call.succeeded" {
			n++
		}
	}
	return ContextText{Text: fmt.Sprintf("<results>%d", n)}, nil
}

// The contexts name the run's sources, and a tool result becomes one when it
// is stored: a call reads its contexts after the result it answers is stored,
// however long that takes.
func TestAModelCallWaitsUntilTheToolResultIsStored(t *testing.T) {
	log := &slowResults{}
	mw := newTestContextMiddleware(t, newMemSnapshots(), storedResults{log})
	model := &scriptedModel{replies: []*schema.AgenticMessage{
		toolCallReply("call_1", "echo_tool", `{}`),
		toolCallReply("call_2", "echo_tool", `{}`),
		assistantMessage("done", nil),
	}}
	runner := newToolErrorTestRunner(t, model, newFailedToolCalls(), mw)
	collectRun(t, log, mw, runner.Run(t.Context(), []adk.AgenticMessage{schema.UserAgenticMessage("go")}))
	for i, input := range model.inputs {
		if got, want := messageText(input[len(input)-1]), fmt.Sprintf("<results>%d", i); got != want {
			t.Fatalf("call %d read %q, want %q", i, got, want)
		}
	}
	if len(model.inputs) != 3 {
		t.Fatalf("model calls = %d, want 3", len(model.inputs))
	}
}
