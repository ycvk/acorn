package wire

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/ycvk/acorn/acorntest"
	"github.com/ycvk/acorn/api"
	"github.com/ycvk/acorn/core"
	oakconfig "github.com/ycvk/acorn/internal/oak/config"
	"github.com/ycvk/acorn/internal/oak/settings"
	oakstore "github.com/ycvk/acorn/internal/oak/store"
)

const (
	recallCallStream = `{"id":"c1","object":"chat.completion.chunk","created":1,"model":"fake","choices":[{"index":0,"delta":{"role":"assistant","tool_calls":[{"index":0,"id":"call_1","type":"function","function":{"name":"recall","arguments":"{\"query\":\"probe\"}"}}]},"finish_reason":null}]}`
	doneContent      = `{"id":"c2","object":"chat.completion.chunk","created":2,"model":"fake","choices":[{"index":0,"delta":{"role":"assistant","content":"done"},"finish_reason":null}]}`
)

func writeApprovalTestConfig(t *testing.T, providerURL string) *oakconfig.Config {
	t.Helper()
	return writeTestConfig(t, providerURL, "", ownerSettings{settings.KeyApprovalRequire: `["recall"]`})
}

// ownerSettings are settings, as JSON by key, saved before a test's
// container opens the store.
type ownerSettings map[string]string

// writeTestConfig writes a config for the fake provider plus extra top-level
// YAML, and saves the owner's settings; later ones win.
func writeTestConfig(t *testing.T, providerURL, extra string, owner ...ownerSettings) *oakconfig.Config {
	t.Helper()
	path := acorntest.WriteConfig(t, providerURL, `memory:
  embedding:
    api_key: fixture
    base_url: http://127.0.0.1:1
`+extra)
	cfg, err := oakconfig.Load(path)
	if err != nil {
		t.Fatalf("load config: %v", err)
	}
	if len(owner) > 0 {
		saveOwnerSettings(t, cfg, owner...)
	}
	return cfg
}

func saveOwnerSettings(t *testing.T, cfg *oakconfig.Config, owner ...ownerSettings) {
	t.Helper()
	db, err := oakstore.Open(cfg.Runtime.StorageDir)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	service, err := settings.NewService(db, db, time.Now)
	if err != nil {
		t.Fatal(err)
	}
	change := settings.Change{Set: map[string]json.RawMessage{}}
	for _, o := range owner {
		for key, value := range o {
			change.Set[key] = json.RawMessage(value)
		}
	}
	if _, err := service.Save(context.Background(), change); err != nil {
		t.Fatalf("save settings: %v", err)
	}
}

// decide decides a pending action the way the owner does.
func decide(t *testing.T, c *Container, actionID, decision string) {
	t.Helper()
	input := api.PendingActionDecisionInput{Decision: decision, SelectedOptionID: decision}
	if _, err := c.Services().PendingAction.Decide(context.Background(), actionID, input); err != nil {
		t.Fatalf("decide %s: %v", actionID, err)
	}
}

// startOwnerRun sends input as the owner's message in a thread with no run
// going and returns the run it starts.
func startOwnerRun(ctx context.Context, c *Container, threadID, input string) (*api.Run, error) {
	sent, err := c.runs.SendMessage(ctx, threadID, input, nil, core.NewActionID())
	if err != nil {
		return nil, err
	}
	if sent.Queued != nil {
		return nil, fmt.Errorf("message waits for run %s of thread %s", sent.Run.ID, threadID)
	}
	return &sent.Run, nil
}

func waitRunStatus(t *testing.T, c *Container, runID, want string) {
	t.Helper()
	deadline := time.Now().Add(15 * time.Second)
	for {
		run, err := c.runs.GetRun(context.Background(), runID)
		if err != nil {
			t.Fatalf("get run: %v", err)
		}
		if run.Status == want {
			return
		}
		if run.Status == "failed" || time.Now().After(deadline) {
			events, _ := c.store.LoadEvents(context.Background(), runID)
			t.Fatalf("run %s status = %s, want %s; events: %s", runID, run.Status, want, acorntest.EventKinds(events))
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// Approval rules are the owner's settings: a rule saved while Acorn serves
// gates the next run without a restart.
func TestApprovalRulesSavedWhileServingGateTheNextRun(t *testing.T) {
	provider := newModel(
		acorntest.Stream(recallCallStream, acorntest.ToolCallsFinish),
		acorntest.Stream(doneContent, acorntest.StopFinish),
		acorntest.Stream(recallCallStream, acorntest.ToolCallsFinish),
	)
	server := httptest.NewServer(provider)
	defer server.Close()
	ctx := context.Background()
	c, err := NewContainer(ctx, writeTestConfig(t, server.URL, ""), Options{})
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	thread, err := c.threads.CreateThread(ctx, "rules", "")
	if err != nil {
		t.Fatal(err)
	}
	first, err := startOwnerRun(ctx, c, thread.ID, "find probe")
	if err != nil {
		t.Fatal(err)
	}
	waitRunStatus(t, c, first.ID, "completed")
	if _, err := c.Settings().Save(ctx, settings.Change{Set: map[string]json.RawMessage{
		settings.KeyApprovalRequire: json.RawMessage(`["recall"]`),
	}}); err != nil {
		t.Fatal(err)
	}
	second, err := startOwnerRun(ctx, c, thread.ID, "find probe again")
	if err != nil {
		t.Fatal(err)
	}
	waitRunStatus(t, c, second.ID, "interrupted")
	actions, err := c.pendingAction.List(ctx, 10)
	if err != nil || len(actions) != 1 || actions[0].Kind != "tool_approval" || actions[0].RunID != second.ID {
		t.Fatalf("pending actions = %+v, %v", actions, err)
	}
}
