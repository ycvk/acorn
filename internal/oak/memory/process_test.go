package memory

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/ycvk/acorn/internal/core"
	"github.com/ycvk/acorn/internal/oak/domain"
	"github.com/ycvk/acorn/internal/oak/settings"
	"github.com/ycvk/acorn/internal/oak/store"
)

type protocolModel struct {
	calls int
	// fail, when set, decides the call's error before any reply.
	fail        func(ctx context.Context) error
	beforeReply func()
	seen        []string
	maxOutputs  []int
	// instructions are the thread summary instructions the model saw.
	instructions []string
	// summaries are the next thread summary replies; summary follows them,
	// then a summary with every section the model writes.
	summaries []string
	summary   string
	// portrait answers portrait refreshes from their input.
	portrait func(input string) string
}

func (m *protocolModel) GenerateMemory(ctx context.Context, instruction, input string, maxOutput int) (Generation, error) {
	m.calls++
	if m.fail != nil {
		if err := m.fail(ctx); err != nil {
			return Generation{}, err
		}
	}
	m.seen = append(m.seen, input)
	m.maxOutputs = append(m.maxOutputs, maxOutput)
	if m.beforeReply != nil {
		fn := m.beforeReply
		m.beforeReply = nil
		fn()
	}
	if strings.HasPrefix(instruction, "Extract") {
		var in struct {
			Source core.MemorySource `json:"source"`
		}
		if err := json.Unmarshal([]byte(input), &in); err != nil {
			return Generation{}, err
		}
		reply, err := json.Marshal(map[string]any{"records": []domain.MemoryDraft{{Kind: "fact", Content: in.Source.Content, Entities: []string{"饮食"}, Evidence: []domain.MemoryEvidence{{SourceID: in.Source.ID, Quote: in.Source.Content, Relation: "supports"}}}}})
		return Generation{Text: string(reply), InputTokens: 100, OutputTokens: 30, Reported: true}, err
	}
	if strings.HasPrefix(instruction, "Maintain a short portrait") && m.portrait != nil {
		return Generation{Text: m.portrait(input), InputTokens: 100, OutputTokens: 20, Reported: true}, nil
	}
	if strings.HasPrefix(instruction, "Summarize the supplied thread") {
		m.instructions = append(m.instructions, instruction)
		reply := modelSummary("- (none)")
		if len(m.summaries) > 0 {
			reply, m.summaries = m.summaries[0], m.summaries[1:]
		} else if m.summary != "" {
			reply = m.summary
		}
		return Generation{Text: reply, InputTokens: 100, OutputTokens: 3, Reported: true}, nil
	}
	return Generation{Text: `{"changes":[],"links":[]}`, InputTokens: 100, OutputTokens: 3, Reported: true}, nil
}

func testEngine(t *testing.T, model *protocolModel, limit int) (*Engine, *store.Store) {
	t.Helper()
	return testEngineAt(t, t.TempDir(), model, limit)
}

func testEngineAt(t *testing.T, dir string, model *protocolModel, limit int) (*Engine, *store.Store) {
	t.Helper()
	db, err := store.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := db.Close(); err != nil {
			t.Error(err)
		}
	})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer fixture" {
			t.Error("missing embedding auth")
		}
		var input struct {
			Input      []string `json:"input"`
			Type       string   `json:"input_type"`
			Truncation bool     `json:"truncation"`
			Dimensions int      `json:"output_dimension"`
		}
		if err := json.NewDecoder(r.Body).Decode(&input); err != nil {
			t.Error(err)
		}
		if input.Truncation || input.Dimensions != 2 || (input.Type != "document" && input.Type != "query") {
			t.Errorf("embedding contract=%+v", input)
		}
		data := make([]map[string]any, 0, len(input.Input))
		for i := range input.Input {
			data = append(data, map[string]any{"index": i, "embedding": []float64{1, 0}})
		}
		w.Header().Set("Content-Type", "application/json")
		if err := json.NewEncoder(w).Encode(map[string]any{"model": "fixture", "data": data, "usage": map[string]any{"total_tokens": 12}}); err != nil {
			t.Error(err)
		}
	}))
	t.Cleanup(server.Close)
	embedder, err := NewVoyage(VoyageConfig{BaseURL: server.URL, APIKey: "fixture", Model: "fixture", Dimensions: 2, Client: server.Client()})
	if err != nil {
		t.Fatal(err)
	}
	index, err := db.ConfigureMemoryIndex(context.Background(), domain.MemoryIndex{Model: "fixture", Dimensions: 2}, false)
	if err != nil {
		t.Fatal(err)
	}
	engine, err := New(Config{Store: db, Owner: db, Model: model, ModelName: "fixture", Embedder: embedder, Index: index, Count: func(_ context.Context, s string) (int, error) { return utf8.RuneCountInString(s)/2 + 1, nil }, Clock: time.Now, Settings: settings.Fixed(domain.Settings{Location: time.UTC, MemoryDailyTokens: limit})})
	if err != nil {
		t.Fatal(err)
	}
	return engine, db
}

func drainMemory(t *testing.T, e *Engine) {
	t.Helper()
	for range 20 {
		worked, err := e.ProcessOne(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		if !worked {
			return
		}
	}
	t.Fatal("memory queue did not settle")
}

func TestWorkerProcessesMessageThenRecallsSourcedFact(t *testing.T) {
	ctx := context.Background()
	model := &protocolModel{}
	engine, db := testEngine(t, model, 100000)
	if _, err := db.CreateSession(ctx, "food", "饮食"); err != nil {
		t.Fatal(err)
	}
	msg, err := db.AppendSessionMessage(ctx, "food", 1, "user", "我不吃香菜", "")
	if err != nil {
		t.Fatal(err)
	}
	pending, err := engine.Recall(ctx, domain.MemoryQuery{Query: "香菜", SessionID: "food"})
	if err != nil || pending.Pending != 1 || len(pending.Sources) != 1 {
		t.Fatalf("pending=%+v %v", pending, err)
	}
	drainMemory(t, engine)
	got, err := engine.Recall(ctx, domain.MemoryQuery{Query: "饮食禁忌"})
	if err != nil || len(got.Hits) != 1 || got.Pending != 0 {
		t.Fatalf("recall=%+v %v", got, err)
	}
	sourceID := fmt.Sprintf("message:%d", msg.ID)
	if got.Hits[0].Record.Evidence[0].SourceID != sourceID || got.Hits[0].Record.Basis != "direct" {
		t.Fatalf("evidence=%+v", got.Hits[0])
	}
	read, err := db.ReadMemory(ctx, got.Hits[0].Record.ID)
	if err != nil || len(read.Sources) != 1 || read.Sources[0].Content != msg.Content {
		t.Fatalf("read=%+v %v", read, err)
	}
	usage, err := db.MemoryUsageSince(ctx, time.Now().Add(-time.Hour), "memory")
	if err != nil || usage != 166 {
		t.Fatalf("usage=%d %v", usage, err)
	}
}

func TestWorkerBudgetDefersWithoutCallingModel(t *testing.T) {
	ctx := context.Background()
	model := &protocolModel{}
	engine, db := testEngine(t, model, 1)
	_, err := db.RegisterMemorySource(ctx, core.MemorySource{ID: "owner:1", Kind: "import", ObjectID: "1", Version: "1", Speaker: "owner", Body: "我不吃香菜", RecordedAt: time.Now()})
	if err != nil {
		t.Fatal(err)
	}
	worked, err := engine.ProcessOne(ctx)
	if !worked || !errors.Is(err, domain.ErrMemoryBudget) || model.calls != 0 {
		t.Fatalf("worked=%v err=%v calls=%d", worked, err, model.calls)
	}
	status, err := db.MemoryProcessingStatus(ctx)
	if err != nil || status.Pending != 1 || status.Failed != 0 {
		t.Fatalf("status=%+v %v", status, err)
	}
	if worked, err := engine.ProcessOne(ctx); worked || err != nil {
		t.Fatalf("budget task immediately repeated: %v %v", worked, err)
	}
}

func TestWorkerReleasesJobsItsStopInterrupts(t *testing.T) {
	model := &protocolModel{}
	engine, db := testEngine(t, model, 0)
	if _, err := db.RegisterMemorySource(context.Background(), core.MemorySource{ID: "owner:1", Kind: "import", ObjectID: "1", Version: "1", Speaker: "owner", Body: "我不吃香菜", RecordedAt: time.Now()}); err != nil {
		t.Fatal(err)
	}
	// Acorn stops while the model call is in flight, more often than a job
	// has attempts.
	for range 4 {
		ctx, stop := context.WithCancel(context.Background())
		model.fail = func(call context.Context) error {
			stop()
			<-call.Done()
			return fmt.Errorf("failed to create response: %w", call.Err())
		}
		if worked, err := engine.ProcessOne(ctx); !worked || !errors.Is(err, context.Canceled) {
			t.Fatalf("worked=%v err=%v", worked, err)
		}
		status, err := db.MemoryProcessingStatus(context.Background())
		if err != nil || status.Pending != 1 || status.Failed != 0 {
			t.Fatalf("an interrupted job counted as a failure: %+v %v", status, err)
		}
	}
	model.fail = nil
	drainMemory(t, engine)
	facts, err := db.MemorySourceFacts(context.Background(), "owner:1")
	if err != nil || len(facts) != 1 {
		t.Fatalf("the job did not go on after the stops: %+v %v", facts, err)
	}
}

func TestWorkerCannotCommitAcrossOwnerForget(t *testing.T) {
	ctx := context.Background()
	model := &protocolModel{}
	engine, db := testEngine(t, model, 100000)
	source, err := db.RegisterMemorySource(ctx, core.MemorySource{ID: "owner:1", Kind: "import", ObjectID: "1", Version: "1", Speaker: "owner", Body: "我不吃香菜", RecordedAt: time.Now()})
	if err != nil {
		t.Fatal(err)
	}
	request, err := db.RegisterMemorySource(ctx, core.MemorySource{ID: "owner:forget", Kind: "import", ObjectID: "forget", Version: "1", Speaker: "owner", Body: "忘记香菜偏好", RecordedAt: time.Now()})
	if err != nil {
		t.Fatal(err)
	}
	model.beforeReply = func() {
		if _, err := db.ForgetMemory(ctx, domain.MemoryForget{SourceIDs: []string{source.ID}, RequestSourceID: request.ID, Reason: "owner request", Now: time.Now()}); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := engine.ProcessOne(ctx); !errors.Is(err, core.ErrMemoryExcluded) {
		t.Fatalf("in-flight extraction: %v", err)
	}
	records, err := db.ListMemoryRecords(ctx, domain.MemoryQuery{Mode: "history"})
	if err != nil || len(records) != 0 {
		t.Fatalf("forgotten record appeared: %+v %v", records, err)
	}
}

// A tool result and an external document are registered as sources the agent
// can cite, but the model is never asked to extract from them; only the
// owner's message is.
func TestWorkerExtractsOnlyOwnerSources(t *testing.T) {
	ctx := context.Background()
	model := &protocolModel{}
	engine, db := testEngine(t, model, 100000)
	if _, err := db.CreateSession(ctx, "books", "读书"); err != nil {
		t.Fatal(err)
	}
	if err := db.CreateRun(ctx, core.RunCreateParams{RunID: "run_books", SessionID: "books", TurnIndex: 1, Input: "查书"}); err != nil {
		t.Fatal(err)
	}
	event, err := db.AppendEvent(ctx, "run_books", "tool.call.succeeded", map[string]any{"tool_name": "web_fetch", "output": "豆瓣短评：这本书读起来很一般"})
	if err != nil {
		t.Fatal(err)
	}
	external, err := db.RegisterMemorySource(ctx, core.MemorySource{ID: "clip:1", Kind: "import", ObjectID: "1", Version: "1", Speaker: "external", Body: "作者在文中说自己不吃香菜", RecordedAt: time.Now()})
	if err != nil {
		t.Fatal(err)
	}
	drainMemory(t, engine)
	if model.calls != 0 {
		t.Fatalf("model extracted from sources the owner did not speak: %d calls, inputs=%v", model.calls, model.seen)
	}
	for _, id := range []string{fmt.Sprintf("event:%d", event.Sequence), external.ID} {
		if source, err := db.LoadMemorySource(ctx, id); err != nil || source.Content == "" {
			t.Fatalf("source %s=%+v %v", id, source, err)
		}
	}
	status, err := db.MemoryProcessingStatus(ctx)
	if err != nil || status.Pending != 0 || status.Failed != 0 {
		t.Fatalf("status=%+v %v", status, err)
	}
	recall, err := engine.Recall(ctx, domain.MemoryQuery{Query: "香菜"})
	if err != nil || len(recall.Hits) != 0 || recall.Pending != 0 {
		t.Fatalf("recall=%+v %v", recall, err)
	}
	msg, err := db.AppendSessionMessage(ctx, "books", 1, "user", "我不吃香菜", "run_books")
	if err != nil {
		t.Fatal(err)
	}
	drainMemory(t, engine)
	got, err := engine.Recall(ctx, domain.MemoryQuery{Query: "香菜"})
	if err != nil || model.calls != 1 || len(got.Hits) != 1 || got.Hits[0].Record.Evidence[0].SourceID != fmt.Sprintf("message:%d", msg.ID) {
		t.Fatalf("calls=%d recall=%+v %v", model.calls, got, err)
	}
}
