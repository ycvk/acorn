package runtime

import (
	"context"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/cloudwego/eino/adk"
	einotool "github.com/cloudwego/eino/components/tool"
	"github.com/cloudwego/eino/compose"
	"github.com/cloudwego/eino/schema"

	"github.com/ycvk/acorn/internal/core"
	"github.com/ycvk/acorn/internal/oak/domain"
)

// memPresenceStore records the deterministic present for middleware tests.
type memPresenceStore struct {
	domain.MemoryStore
	domain.CommitmentStore
	domain.FollowUpStore
	domain.GoalStore
	mu        sync.Mutex
	items     []domain.MemoryRecord
	followUps []domain.FollowUp
	goal      *domain.Goal
	snapshots map[string]string
	events    []string
}

func newMemPresenceStore() *memPresenceStore {
	return &memPresenceStore{snapshots: map[string]string{}}
}

func (s *memPresenceStore) ListMemoryRecords(context.Context, domain.MemoryQuery) ([]domain.MemoryRecord, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]domain.MemoryRecord(nil), s.items...), nil
}
func (s *memPresenceStore) ListConcerns(context.Context, bool) ([]domain.MemoryConcern, error) {
	return nil, nil
}
func (s *memPresenceStore) ListCommitments(context.Context, bool) ([]domain.Commitment, error) {
	return nil, nil
}
func (s *memPresenceStore) ListDueOccurrences(context.Context) ([]core.CommitmentOccurrence, error) {
	return nil, nil
}

func (s *memPresenceStore) WaitingFollowUps(context.Context, string) ([]domain.FollowUp, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]domain.FollowUp(nil), s.followUps...), nil
}
func (s *memPresenceStore) ActiveGoal(context.Context, string) (domain.Goal, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.goal == nil {
		return domain.Goal{}, domain.ErrGoalNotFound
	}
	return *s.goal, nil
}

func (s *memPresenceStore) CountWakesSince(context.Context, time.Time) (int, error) { return 0, nil }

func (s *memPresenceStore) SaveContextSnapshot(_ context.Context, hash, content string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.snapshots[hash] = content
	return nil
}

func (s *memPresenceStore) AppendEvent(_ context.Context, _ string, kind string, _ any) (core.EventRecord, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.events = append(s.events, kind)
	return core.EventRecord{}, nil
}

func (s *memPresenceStore) snapshotEvents() int {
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

var presenceNow = time.Date(2026, 10, 5, 1, 0, 0, 0, time.UTC)

const testPersona = "You are Acorn. 写给 owner 的话用白话。"

func newTestPresenceMiddleware(t *testing.T, store *memPresenceStore) *presenceMiddleware {
	t.Helper()
	counter, err := NewTokenCounter()
	if err != nil {
		t.Fatalf("token counter: %v", err)
	}
	return &presenceMiddleware{
		TypedBaseChatModelAgentMiddleware: &adk.TypedBaseChatModelAgentMiddleware[*schema.AgenticMessage]{},
		store:                             store,
		memory:                            store,
		commitments:                       store,
		followUps:                         store,
		goals:                             store,
		events:                            store,
		clock:                             func() time.Time { return presenceNow },
		location:                          time.UTC,
		maxTokens:                         2000,
		inputLimit:                        200000,
		counter:                           counter,
		persona:                           testPersona,
		runID:                             "run_1",
	}
}

// thinkTool writes a thought so the present changes between model calls.
type thinkTool struct{ store *memPresenceStore }

func (thinkTool) Info(context.Context) (*schema.ToolInfo, error) {
	return &schema.ToolInfo{Name: "think", Desc: "note a thought"}, nil
}

func (t thinkTool) InvokableRun(ctx context.Context, args string, _ ...einotool.Option) (string, error) {
	t.store.mu.Lock()
	defer t.store.mu.Unlock()
	t.store.items = append(t.store.items, domain.MemoryRecord{ID: "new-thought", Kind: "thought", State: "open", Content: "noted " + args, UpdatedAt: presenceNow})
	return "ok", nil
}

func countPresence(messages []*schema.AgenticMessage) int {
	n := 0
	for _, msg := range messages {
		if strings.HasPrefix(messageText(msg), "<presence>") {
			n++
		}
	}
	return n
}

func countPersona(messages []*schema.AgenticMessage) int {
	n := 0
	for _, msg := range messages {
		if strings.Contains(messageText(msg), testPersona) {
			n++
		}
	}
	return n
}

func TestPresenceAndPersonaEndEveryCallAndStayOutOfState(t *testing.T) {
	store := newMemPresenceStore()
	store.items = append(store.items, domain.MemoryRecord{ID: "morning", Kind: "thought", State: "open", Content: "我喜欢早上看新闻", UpdatedAt: presenceNow})
	model := &scriptedModel{replies: []*schema.AgenticMessage{
		toolCallReply("call_1", "think", `{"x":1}`),
		assistantMessage("done", nil),
	}}
	ctx := context.Background()
	agent, err := adk.NewTypedChatModelAgent(ctx, &adk.TypedChatModelAgentConfig[*schema.AgenticMessage]{
		Name:        "presence_test",
		Description: "presence test agent",
		Instruction: "Operating rules.",
		Model:       model,
		ToolsConfig: adk.ToolsConfig{ToolsNodeConfig: compose.ToolsNodeConfig{
			Tools:               []einotool.BaseTool{thinkTool{store: store}},
			ExecuteSequentially: true,
		}},
		Handlers:      []adk.TypedChatModelAgentMiddleware[*schema.AgenticMessage]{newTestPresenceMiddleware(t, store)},
		MaxIterations: 5,
	})
	if err != nil {
		t.Fatalf("agent: %v", err)
	}
	runner := adk.NewTypedRunner(adk.TypedRunnerConfig[*schema.AgenticMessage]{Agent: agent})
	wakeCtx := core.WithWake(ctx, "commitment #9: 提醒 owner 看 X")
	if _, err := drainEvents(t, runner.Run(wakeCtx, []adk.AgenticMessage{schema.UserAgenticMessage("hi")})); err != nil {
		t.Fatalf("run: %v", err)
	}

	if len(model.inputs) != 2 {
		t.Fatalf("model calls = %d, want 2", len(model.inputs))
	}
	for i, input := range model.inputs {
		last := input[len(input)-1]
		if last.Role != schema.AgenticRoleTypeSystem || messageText(last) != testPersona {
			t.Fatalf("call %d: last message = %s %q, want the persona", i, last.Role, messageText(last))
		}
		present := input[len(input)-2]
		if present.Role != schema.AgenticRoleTypeSystem || !strings.HasPrefix(messageText(present), "<presence>") {
			t.Fatalf("call %d: message before the persona = %s %q, want the present", i, present.Role, messageText(present))
		}
		if got := countPresence(input); got != 1 {
			t.Fatalf("call %d carries %d presence blocks; earlier ones leaked into state", i, got)
		}
		if got := countPersona(input); got != 1 {
			t.Fatalf("call %d carries the persona %d times; it must end the call only", i, got)
		}
		if !strings.Contains(messageText(present), "Woken by: commitment #9") || !strings.Contains(messageText(present), "我喜欢早上看新闻") {
			t.Fatalf("call %d present = %q", i, messageText(present))
		}
	}
	if !strings.Contains(messageText(model.inputs[1][len(model.inputs[1])-2]), `noted {"x":1}`) {
		t.Fatal("second call must see the thought written by the tool")
	}
	if got := store.snapshotEvents(); got != 2 || len(store.snapshots) != 2 {
		t.Fatalf("snapshot events = %d, snapshots = %d; want one per distinct present", got, len(store.snapshots))
	}
}

func TestPresenceSnapshotOnlyWhenRenderChanges(t *testing.T) {
	store := newMemPresenceStore()
	mw := newTestPresenceMiddleware(t, store)
	input := []*schema.AgenticMessage{schema.UserAgenticMessage("hi")}
	for range 3 {
		out, err := mw.withPresence(context.Background(), input)
		if err != nil {
			t.Fatalf("with presence: %v", err)
		}
		if len(out) != 3 || len(input) != 1 {
			t.Fatalf("presence and persona must be appended to a copy: out=%d input=%d", len(out), len(input))
		}
		if !strings.Contains(messageText(out[1]), "Woken by: owner message") {
			t.Fatalf("default wake missing: %q", messageText(out[1]))
		}
		if messageText(out[2]) != testPersona {
			t.Fatalf("last message = %q, want the persona", messageText(out[2]))
		}
	}
	if got := store.snapshotEvents(); got != 1 {
		t.Fatalf("snapshot events = %d, want 1 for an unchanged present", got)
	}
	for _, content := range store.snapshots {
		if !strings.HasSuffix(content, "\n\n"+testPersona) {
			t.Fatalf("snapshot must end with the persona the call ends with: %q", content)
		}
	}
}

func TestPresenceExcludesResolvedThoughts(t *testing.T) {
	store := newMemPresenceStore()
	store.items = []domain.MemoryRecord{{Kind: "thought", State: "resolved", Content: "old idea"}}
	out, err := newTestPresenceMiddleware(t, store).withPresence(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(messageText(out[0]), "old idea") {
		t.Fatal("resolved thought is active")
	}
	if store.items[0].State != "resolved" {
		t.Fatal("render mutated thought state")
	}
}

func (s *memPresenceStore) SumAutonomousTokensSince(context.Context, time.Time) (int, error) {
	return 0, nil
}
func (s *memPresenceStore) UsageReport(context.Context, time.Time) (domain.UsageReport, error) {
	return domain.UsageReport{}, nil
}
