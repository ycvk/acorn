package tools

import (
	"context"
	"path/filepath"
	"strings"
	"testing"
	"time"

	einotool "github.com/cloudwego/eino/components/tool"

	"github.com/ycvk/acorn/internal/core"
	"github.com/ycvk/acorn/internal/oak/domain"
	"github.com/ycvk/acorn/internal/oak/settings"
	"github.com/ycvk/acorn/internal/oak/views"
	corestore "github.com/ycvk/acorn/internal/store"
)

// stubGoalStore is never called while tools are registered.
type stubGoalStore struct{ domain.GoalStore }

type stubOperatorStore struct{}

func (stubOperatorStore) CreatePendingAction(context.Context, core.PendingActionInput) (*core.PendingActionRecord, error) {
	return nil, nil
}

func (stubOperatorStore) AppendEvent(context.Context, string, string, any) (core.EventRecord, error) {
	return core.EventRecord{}, nil
}

var eagerNativeToolNames = []string{"artifact_list", "artifact_read", "artifact_write", "ask_operator", "concern", "feed_discover", "goal", "keep", "knowledge_edit", "knowledge_list", "knowledge_read", "knowledge_search", "knowledge_write", "memory_correct", "memory_forget", "memory_read", "news_search", "news_sections", "news_source", "notify_owner", "plan", "recall", "schedule_wake", "settle", "show_view", "skill_import", "skill_inspect", "skill_retire", "skill_write", "think", "update_view", "watch_create", "watch_list", "watch_update"}

func testNativeToolDeps(t *testing.T) NativeToolDeps {
	t.Helper()
	artifactService, err := corestore.NewArtifactService(filepath.Join(t.TempDir(), "artifacts"), newToolArtifactStore())
	if err != nil {
		t.Fatalf("corestore.NewArtifactService: %v", err)
	}
	bridge := fixedArtifactContext{runID: "run_1", sessionID: "session_1", callID: "call_1"}
	presenceDeps, _ := testPresenceDeps(t, bridge)
	return NativeToolDeps{
		ArtifactService: artifactService,
		ArtifactContext: bridge,
		OperatorStore:   stubOperatorStore{},
		OperatorContext: bridge,
		Plan:            PlanToolDeps{Store: &viewStoreFake{}, Context: bridge},
		Presence:        presenceDeps,
		Goals:           GoalToolDeps{Store: stubGoalStore{}, Context: bridge, Clock: time.Now},
		Notify:          NotifyToolDeps{Notifier: &fakeNotifier{}, Context: bridge, Settings: settings.Fixed(core.Settings{Location: time.UTC})},
		Knowledge:       KnowledgeToolDeps{Vault: &fakeVault{}, Context: bridge, Settings: settings.Fixed(core.Settings{Location: time.UTC})},
		Skills:          SkillToolDeps{Library: &fakeSkillLibrary{}, Packages: &fakePackageReader{}, Context: bridge, Settings: settings.Fixed(core.Settings{Location: time.UTC})},
		Watch:           WatchToolDeps{Store: &toolWatchStore{}, News: &toolNewsSearcher{}, Feeds: &toolFeedDiscoverer{}, Triggers: triggersFake{}, Checker: &fakeWatchChecker{}, Context: bridge, Clock: time.Now, Settings: settings.Fixed(core.Settings{Location: time.UTC})},
		Views:           ViewToolDeps{Store: &viewStoreFake{}, Sources: views.Sources{Files: viewFilesFake{}, Links: linkPolicyFake{}}, Triggers: triggersFake{}, Context: bridge},
	}
}

// TestRegisterNativeToolsRegistersEagerLocalTools verifies that
// RegisterNativeTools registers every static local tool from localToolNames,
// skips the run-scoped web and workstation tools, and returns specs sorted by name.
func TestRegisterNativeToolsRegistersEagerLocalTools(t *testing.T) {
	reg := NewToolRegistry()
	if err := RegisterNativeTools(reg, testNativeToolDeps(t)); err != nil {
		t.Fatalf("RegisterNativeTools: %v", err)
	}
	specs := reg.Specs()
	if len(specs) != len(eagerNativeToolNames) {
		t.Fatalf("registered %d specs, want %d", len(specs), len(eagerNativeToolNames))
	}
	for i, spec := range specs {
		if spec.Name != eagerNativeToolNames[i] {
			t.Fatalf("spec[%d] = %q, want %q (sorted)", i, spec.Name, eagerNativeToolNames[i])
		}
	}
	for _, name := range []string{"web_fetch", "web_search", "shell", "files"} {
		if _, ok := reg.Find(name); ok {
			t.Fatalf("run-scoped tool %q should not be registered", name)
		}
	}
	for name, want := range map[string]core.ToolCategory{
		"keep":          core.ToolCategoryMemory,
		"schedule_wake": core.ToolCategoryMemory,
		"recall":        core.ToolCategoryRead,
		"notify_owner":  core.ToolCategoryIntegration,
	} {
		spec, _ := reg.Find(name)
		if spec.Kind != core.ToolKindNative || spec.Category != want {
			t.Fatalf("%s contract = %+v, want native/%s", name, spec.ToolContract, want)
		}
	}
}

// TestRegisterNativeToolsResolveProducesTools verifies that every registered
// eager tool resolves to a concrete instance.
func TestRegisterNativeToolsResolveProducesTools(t *testing.T) {
	reg := NewToolRegistry()
	if err := RegisterNativeTools(reg, testNativeToolDeps(t)); err != nil {
		t.Fatalf("RegisterNativeTools: %v", err)
	}
	resolved, err := reg.Resolve(context.Background(), eagerNativeToolNames)
	if err != nil {
		t.Fatalf("Resolve: %v", err)
	}
	if len(resolved) != len(eagerNativeToolNames) {
		t.Fatalf("Resolve returned %d tools, want %d", len(resolved), len(eagerNativeToolNames))
	}
}

// TestRegisterNativeToolsFailsOnMissingDependency verifies that a nil
// dependency fails registration and names the tool and the missing field.
func TestRegisterNativeToolsFailsOnMissingDependency(t *testing.T) {
	cases := []struct {
		field string
		tool  string
		clear func(*NativeToolDeps)
	}{
		{"ArtifactService", "artifact_write", func(d *NativeToolDeps) { d.ArtifactService = nil }},
		{"ArtifactContext", "artifact_write", func(d *NativeToolDeps) { d.ArtifactContext = nil }},
		{"OperatorStore", "ask_operator", func(d *NativeToolDeps) { d.OperatorStore = nil }},
		{"OperatorContext", "ask_operator", func(d *NativeToolDeps) { d.OperatorContext = nil }},
		{"Presence.Store", "keep", func(d *NativeToolDeps) { d.Presence.Store = nil }},
		{"Presence.Settings", "keep", func(d *NativeToolDeps) { d.Presence.Settings = nil }},
		{"Skills.Library", "skill_write", func(d *NativeToolDeps) { d.Skills.Library = nil }},
	}
	for _, tc := range cases {
		t.Run(tc.field, func(t *testing.T) {
			deps := testNativeToolDeps(t)
			tc.clear(&deps)
			err := RegisterNativeTools(NewToolRegistry(), deps)
			if err == nil {
				t.Fatalf("RegisterNativeTools without %s: expected error, got nil", tc.field)
			}
			for _, want := range []string{tc.tool, "NativeToolDeps." + tc.field} {
				if !strings.Contains(err.Error(), want) {
					t.Fatalf("error = %q, want it to mention %q", err, want)
				}
			}
		})
	}
}

// TestRegisterNativeToolsNilRegistry verifies the nil-registry guard.
func TestRegisterNativeToolsNilRegistry(t *testing.T) {
	if err := RegisterNativeTools(nil, testNativeToolDeps(t)); err == nil {
		t.Fatalf("RegisterNativeTools with nil registry: expected error, got nil")
	}
}

// TestRegistryResolveFailsWhenFactoryReturnsNoTool verifies that a factory
// returning (nil, nil) surfaces as an error from both resolve paths.
func TestRegistryResolveFailsWhenFactoryReturnsNoTool(t *testing.T) {
	reg := NewToolRegistry()
	spec := configuredLocalSpec("recall")
	spec.Factory = func(context.Context) (einotool.BaseTool, error) { return nil, nil }
	if err := reg.Register(spec); err != nil {
		t.Fatalf("Register: %v", err)
	}
	ctx := context.Background()
	if _, err := reg.Resolve(ctx, []string{"recall"}); err == nil || !strings.Contains(err.Error(), "returned no tool") {
		t.Fatalf("Resolve error = %v, want returned no tool", err)
	}
	if _, err := reg.ResolveEnabledSpecs(ctx); err == nil || !strings.Contains(err.Error(), "returned no tool") {
		t.Fatalf("ResolveEnabledSpecs error = %v, want returned no tool", err)
	}
}

// Compile-time assertion that the registry returned by NewToolRegistry is
// usable as a core.ToolRegistry.
var _ core.ToolRegistry = (*toolRegistry)(nil)

func TestRegisterNativeToolsDisablesNotifyOwnerWithReason(t *testing.T) {
	deps := testNativeToolDeps(t)
	deps.Notify = NotifyToolDeps{DisabledReason: "no notification outlet"}
	reg := NewToolRegistry()
	if err := RegisterNativeTools(reg, deps); err != nil {
		t.Fatalf("RegisterNativeTools: %v", err)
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
	if err := RegisterNativeTools(NewToolRegistry(), deps); err == nil || !strings.Contains(err.Error(), "notify_owner") {
		t.Fatalf("missing notifier without reason: %v", err)
	}
}

func TestRegisterNativeToolsDisablesSkillInspectWithoutAWorkstation(t *testing.T) {
	deps := testNativeToolDeps(t)
	deps.Skills.Packages, deps.Skills.PackagesDisabledReason = nil, "workstation.url is not configured"
	reg := NewToolRegistry()
	if err := RegisterNativeTools(reg, deps); err != nil {
		t.Fatalf("RegisterNativeTools: %v", err)
	}
	spec, ok := reg.Find("skill_inspect")
	if !ok || spec.Enabled() || spec.Health.Reason != deps.Skills.PackagesDisabledReason {
		t.Fatalf("skill_inspect spec = %+v", spec)
	}
	if spec, ok := reg.Find("skill_import"); !ok || !spec.Enabled() {
		t.Fatalf("skill_import spec = %+v", spec)
	}
	deps.Skills.PackagesDisabledReason = ""
	if err := RegisterNativeTools(NewToolRegistry(), deps); err == nil || !strings.Contains(err.Error(), "skill_inspect") {
		t.Fatalf("missing packages without reason: %v", err)
	}
}
