package agent

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/ycvk/acorn/internal/core"
	"github.com/ycvk/acorn/internal/oak/domain"
	"github.com/ycvk/acorn/internal/oak/settings"
	"github.com/ycvk/acorn/internal/oak/views"
	"github.com/ycvk/acorn/internal/tools"
)

// fixedArtifactContext is a tool call in a fixed run, thread and call.
type fixedArtifactContext struct {
	runID     string
	sessionID string
	callID    string
}

func (c fixedArtifactContext) CurrentRunID(context.Context) string {
	return c.runID
}

func (c fixedArtifactContext) CurrentSessionID(context.Context) string {
	return c.sessionID
}

func (c fixedArtifactContext) CurrentToolCallID(context.Context) string {
	return c.callID
}

// stubGoalStore is never called while tools are registered.
type stubGoalStore struct{ domain.GoalStore }

var registeredToolNames = []string{"concern", "feed_discover", "goal", "keep", "knowledge_edit", "knowledge_list", "knowledge_read", "knowledge_search", "knowledge_write", "memory_correct", "memory_forget", "memory_read", "news_search", "news_sections", "news_source", "notify_owner", "recall", "schedule_wake", "settle", "show_view", "think", "update_view", "watch_create", "watch_list", "watch_update"}

func testToolDeps(t *testing.T) ToolDeps {
	t.Helper()
	bridge := fixedArtifactContext{runID: "run_1", sessionID: "session_1", callID: "call_1"}
	presenceDeps, _ := testPresenceDeps(t, bridge)
	return ToolDeps{
		Presence:  presenceDeps,
		Goals:     GoalToolDeps{Store: stubGoalStore{}, Context: bridge, Clock: time.Now},
		Notify:    NotifyToolDeps{Notifier: &fakeNotifier{}, Context: bridge, Settings: settings.Fixed(domain.Settings{Location: time.UTC})},
		Knowledge: KnowledgeToolDeps{Vault: &fakeVault{}, Context: bridge, Settings: settings.Fixed(domain.Settings{Location: time.UTC})},
		Watch:     WatchToolDeps{Store: &toolWatchStore{}, News: &toolNewsSearcher{}, Feeds: &toolFeedDiscoverer{}, Triggers: triggersFake{}, Checker: &fakeWatchChecker{}, Context: bridge, Clock: time.Now, Settings: settings.Fixed(domain.Settings{Location: time.UTC})},
		Views:     ViewToolDeps{Store: &viewStoreFake{}, Sources: views.Sources{Files: viewFilesFake{}, Links: linkPolicyFake{}}, Triggers: triggersFake{}, Context: bridge},
	}
}

// The personal agent's tools register sorted by name, resolve to tools and
// keep their categories.
func TestRegisterToolsRegistersThePersonalAgentsTools(t *testing.T) {
	reg := tools.NewToolRegistry()
	if err := RegisterTools(reg, testToolDeps(t)); err != nil {
		t.Fatalf("RegisterTools: %v", err)
	}
	specs := reg.Specs()
	if len(specs) != len(registeredToolNames) {
		t.Fatalf("registered %d specs, want %d", len(specs), len(registeredToolNames))
	}
	for i, spec := range specs {
		if spec.Name != registeredToolNames[i] {
			t.Fatalf("spec[%d] = %q, want %q (sorted)", i, spec.Name, registeredToolNames[i])
		}
	}
	for name, want := range map[string]core.ToolCategory{
		"keep":          core.ToolCategoryMemory,
		"schedule_wake": core.ToolCategoryMemory,
		"recall":        core.ToolCategoryRead,
		"notify_owner":  core.ToolCategoryIntegration,
		"news_source":   core.ToolCategoryWrite,
	} {
		spec, _ := reg.Find(name)
		if spec.Kind != core.ToolKindNative || spec.Category != want {
			t.Fatalf("%s contract = %+v, want native/%s", name, spec.ToolContract, want)
		}
	}
	resolved, err := reg.Resolve(context.Background(), registeredToolNames)
	if err != nil || len(resolved) != len(registeredToolNames) {
		t.Fatalf("Resolve = %d tools, %v", len(resolved), err)
	}
}

// A missing dependency fails registration and names the tool and the field.
func TestRegisterToolsFailsOnMissingDependency(t *testing.T) {
	for _, tc := range []struct {
		field string
		tool  string
		clear func(*ToolDeps)
	}{
		{"Presence.Store", "keep", func(d *ToolDeps) { d.Presence.Store = nil }},
		{"Presence.Settings", "keep", func(d *ToolDeps) { d.Presence.Settings = nil }},
		{"Goals.Store", "goal", func(d *ToolDeps) { d.Goals.Store = nil }},
		{"Watch.News", "news_search", func(d *ToolDeps) { d.Watch.News = nil }},
	} {
		t.Run(tc.field, func(t *testing.T) {
			deps := testToolDeps(t)
			tc.clear(&deps)
			err := RegisterTools(tools.NewToolRegistry(), deps)
			if err == nil {
				t.Fatalf("RegisterTools without %s: expected error, got nil", tc.field)
			}
			for _, want := range []string{tc.tool, "ToolDeps." + tc.field} {
				if !strings.Contains(err.Error(), want) {
					t.Fatalf("error = %q, want it to mention %q", err, want)
				}
			}
		})
	}
}

func TestRegisterToolsDisablesNotifyOwnerWithReason(t *testing.T) {
	deps := testToolDeps(t)
	deps.Notify = NotifyToolDeps{DisabledReason: "no notification outlet"}
	reg := tools.NewToolRegistry()
	if err := RegisterTools(reg, deps); err != nil {
		t.Fatalf("RegisterTools: %v", err)
	}
	spec, ok := reg.Find("notify_owner")
	if !ok || spec.Enabled() || spec.Health.Reason != deps.Notify.DisabledReason {
		t.Fatalf("notify_owner spec = %+v", spec)
	}
	for _, enabled := range reg.EnabledSpecs() {
		if enabled.Name == "notify_owner" {
			t.Fatal("disabled notify_owner must not reach the model")
		}
	}
	deps.Notify.DisabledReason = ""
	if err := RegisterTools(tools.NewToolRegistry(), deps); err == nil || !strings.Contains(err.Error(), "notify_owner") {
		t.Fatalf("missing notifier without reason: %v", err)
	}
}

// Sub-runs keep the tools that look things up, never those that reach the
// owner or change the agent's records.
func TestSubRunsKeepTheLookupTools(t *testing.T) {
	extension, err := New(Config{Store: struct{ Store }{}, Memory: struct{ Memory }{}, Work: struct{ WorkHost }{}, Clock: time.Now})
	if err != nil {
		t.Fatal(err)
	}
	kept := map[string]bool{}
	for _, name := range extension.SubRunTools {
		kept[name] = true
	}
	for _, name := range []string{"knowledge_read", "knowledge_search", "knowledge_list", "news_search", "feed_discover"} {
		if !kept[name] {
			t.Errorf("sub-runs lack %s", name)
		}
	}
	for _, name := range []string{"notify_owner", "keep", "think", "recall", "memory_read", "schedule_wake", "settle", "concern", "goal", "follow_up", "knowledge_write", "knowledge_edit", "watch_create", "news_source", "news_sections", "show_view"} {
		if kept[name] {
			t.Errorf("sub-runs get %s", name)
		}
	}
	if extension.ForgetTool != "memory_forget" {
		t.Errorf("forget tool = %q", extension.ForgetTool)
	}
}
