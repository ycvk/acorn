package agent

import (
	"context"
	"errors"
	"fmt"
	"slices"

	einotool "github.com/cloudwego/eino/components/tool"

	"github.com/ycvk/acorn/internal/core"
	"github.com/ycvk/acorn/internal/tools"
)

// toolNames are the personal agent's tools in the registry; follow_up is
// built with each run, beside the workstation's tools.
var toolNames = []string{
	"keep",
	"think",
	"schedule_wake",
	"settle",
	"goal",
	"recall",
	"memory_read",
	"memory_correct",
	"memory_forget",
	"concern",
	"notify_owner",
	"knowledge_write",
	"knowledge_edit",
	"knowledge_read",
	"knowledge_search",
	"knowledge_list",
	"watch_create",
	"watch_update",
	"watch_list",
	"news_sections",
	"news_source",
	"news_search",
	"feed_discover",
	"show_view",
	"update_view",
}

// toolSpec is the spec of one of the personal agent's tools.
func toolSpec(name string) core.ToolSpec {
	category := core.ToolCategoryInspect
	switch name {
	case "knowledge_write", "knowledge_edit", "watch_create", "watch_update", "news_sections", "news_source":
		category = core.ToolCategoryWrite
	case "notify_owner", "follow_up", "show_view", "update_view":
		category = core.ToolCategoryIntegration
	case "keep", "think", "schedule_wake", "settle", "goal", "memory_correct", "memory_forget", "concern":
		category = core.ToolCategoryMemory
	case "recall", "memory_read", "knowledge_read", "knowledge_search", "knowledge_list", "watch_list", "news_search", "feed_discover":
		category = core.ToolCategoryRead
	}
	return tools.LocalSpec(name, category)
}

// ToolNames are the personal agent's tools a run can have, follow_up only
// with a workstation.
func ToolNames(workstation bool) []string {
	names := slices.Clone(toolNames)
	if workstation {
		names = append(names, "follow_up")
	}
	return names
}

// ToolDeps are the dependencies of the personal agent's tools in the
// registry. Every field is required: these tools are part of every run, so a
// missing dependency is a wiring bug and RegisterTools fails on it.
type ToolDeps struct {
	Presence  PresenceToolDeps
	Goals     GoalToolDeps
	Notify    NotifyToolDeps
	Knowledge KnowledgeToolDeps
	Watch     WatchToolDeps
	Views     ViewToolDeps
}

type toolDep struct {
	field   string
	present bool
}

// toolFactory checks the dependencies one tool needs and returns the
// factory that builds it.
func toolFactory(name string, deps ToolDeps) (core.ToolFactory, error) {
	presenceDeps := []toolDep{
		{"Presence.Store", deps.Presence.Store != nil},
		{"Presence.Memory", deps.Presence.Memory != nil},
		{"Presence.ForgetBarrier", deps.Presence.ForgetBarrier != nil},
		{"Presence.Context", deps.Presence.Context != nil},
		{"Presence.Clock", deps.Presence.Clock != nil},
		{"Presence.Settings", deps.Presence.Settings != nil},
	}
	knowledgeDeps := []toolDep{
		{"Knowledge.Vault", deps.Knowledge.Vault != nil},
		{"Knowledge.Context", deps.Knowledge.Context != nil},
		{"Knowledge.Settings", deps.Knowledge.Settings != nil},
	}
	watchDeps := []toolDep{
		{"Watch.Store", deps.Watch.Store != nil},
		{"Watch.Checker", deps.Watch.Checker != nil},
		{"Watch.Context", deps.Watch.Context != nil},
		{"Watch.Clock", deps.Watch.Clock != nil},
		{"Watch.Settings", deps.Watch.Settings != nil},
	}
	var needs []toolDep
	var build func() (einotool.BaseTool, error)
	switch name {
	case "keep":
		needs = presenceDeps
		build = func() (einotool.BaseTool, error) { return buildKeepTool(deps.Presence) }
	case "think":
		needs = presenceDeps
		build = func() (einotool.BaseTool, error) { return buildThinkTool(deps.Presence) }
	case "schedule_wake":
		needs = presenceDeps
		build = func() (einotool.BaseTool, error) { return buildScheduleWakeTool(deps.Presence) }
	case "settle":
		needs = presenceDeps
		build = func() (einotool.BaseTool, error) { return buildSettleTool(deps.Presence) }
	case "goal":
		needs = []toolDep{
			{"Goals.Store", deps.Goals.Store != nil},
			{"Goals.Context", deps.Goals.Context != nil},
			{"Goals.Clock", deps.Goals.Clock != nil},
		}
		build = func() (einotool.BaseTool, error) { return buildGoalTool(deps.Goals) }
	case "recall":
		needs = presenceDeps
		build = func() (einotool.BaseTool, error) { return buildRecallTool(deps.Presence) }
	case "memory_read":
		needs = presenceDeps
		build = func() (einotool.BaseTool, error) { return buildMemoryReadTool(deps.Presence) }
	case "memory_correct":
		needs = presenceDeps
		build = func() (einotool.BaseTool, error) { return buildMemoryCorrectTool(deps.Presence) }
	case "memory_forget":
		needs = presenceDeps
		build = func() (einotool.BaseTool, error) { return buildMemoryForgetTool(deps.Presence) }
	case "concern":
		needs = presenceDeps
		build = func() (einotool.BaseTool, error) { return buildConcernTool(deps.Presence) }
	case "notify_owner":
		needs = []toolDep{
			{"Notify.Notifier", deps.Notify.Notifier != nil},
			{"Notify.Context", deps.Notify.Context != nil},
			{"Notify.Settings", deps.Notify.Settings != nil},
		}
		build = func() (einotool.BaseTool, error) { return buildNotifyOwnerTool(deps.Notify) }
	case "knowledge_write":
		needs = knowledgeDeps
		build = func() (einotool.BaseTool, error) { return buildKnowledgeWriteTool(deps.Knowledge) }
	case "knowledge_edit":
		needs = knowledgeDeps
		build = func() (einotool.BaseTool, error) { return buildKnowledgeEditTool(deps.Knowledge) }
	case "knowledge_read":
		needs = knowledgeDeps
		build = func() (einotool.BaseTool, error) { return buildKnowledgeReadTool(deps.Knowledge) }
	case "knowledge_search":
		needs = knowledgeDeps
		build = func() (einotool.BaseTool, error) { return buildKnowledgeSearchTool(deps.Knowledge) }
	case "knowledge_list":
		needs = knowledgeDeps
		build = func() (einotool.BaseTool, error) { return buildKnowledgeListTool(deps.Knowledge) }
	case "watch_create":
		needs = append(slices.Clone(watchDeps), toolDep{"Watch.Triggers", deps.Watch.Triggers != nil})
		build = func() (einotool.BaseTool, error) { return buildWatchCreateTool(deps.Watch) }
	case "watch_update":
		needs = watchDeps
		build = func() (einotool.BaseTool, error) { return buildWatchUpdateTool(deps.Watch) }
	case "watch_list":
		needs = watchDeps
		build = func() (einotool.BaseTool, error) { return buildWatchListTool(deps.Watch) }
	case "news_sections":
		needs = watchDeps
		build = func() (einotool.BaseTool, error) { return buildNewsSectionsTool(deps.Watch) }
	case "news_source":
		needs = watchDeps
		build = func() (einotool.BaseTool, error) { return buildNewsSourceTool(deps.Watch) }
	case "news_search":
		needs = append(slices.Clone(watchDeps), toolDep{"Watch.News", deps.Watch.News != nil})
		build = func() (einotool.BaseTool, error) { return buildNewsSearchTool(deps.Watch) }
	case "feed_discover":
		needs = append(slices.Clone(watchDeps), toolDep{"Watch.Feeds", deps.Watch.Feeds != nil})
		build = func() (einotool.BaseTool, error) { return buildFeedDiscoverTool(deps.Watch) }
	case "show_view", "update_view":
		needs = []toolDep{
			{"Views.Store", deps.Views.Store != nil},
			{"Views.Sources.Files", deps.Views.Sources.Files != nil},
			{"Views.Sources.Links", deps.Views.Sources.Links != nil},
			{"Views.Triggers", deps.Views.Triggers != nil},
			{"Views.Context", deps.Views.Context != nil},
		}
		build = func() (einotool.BaseTool, error) {
			if name == "update_view" {
				return buildUpdateViewTool(deps.Views)
			}
			return buildShowViewTool(deps.Views)
		}
	default:
		return nil, fmt.Errorf("no factory for tool %q", name)
	}
	for _, dep := range needs {
		if !dep.present {
			return nil, fmt.Errorf("tool %q requires ToolDeps.%s", name, dep.field)
		}
	}
	return func(context.Context) (einotool.BaseTool, error) {
		return build()
	}, nil
}

// RegisterTools registers the personal agent's tools into registry.
func RegisterTools(registry core.ToolRegistry, deps ToolDeps) error {
	if registry == nil {
		return errors.New("RegisterTools: registry is nil")
	}
	for _, name := range toolNames {
		spec := toolSpec(name)
		if name == "notify_owner" && deps.Notify.Notifier == nil {
			if deps.Notify.DisabledReason == "" {
				return errors.New("RegisterTools: notify_owner needs ToolDeps.Notify.Notifier or a DisabledReason")
			}
			spec.Health = core.ToolHealth{State: core.HealthStateDisabled, Reason: deps.Notify.DisabledReason}
			if err := registry.Register(spec); err != nil {
				return fmt.Errorf("RegisterTools: register %q: %w", name, err)
			}
			continue
		}
		factory, err := toolFactory(name, deps)
		if err != nil {
			return fmt.Errorf("RegisterTools: %w", err)
		}
		spec.Factory = factory
		if err := registry.Register(spec); err != nil {
			return fmt.Errorf("RegisterTools: register %q: %w", name, err)
		}
	}
	return nil
}
