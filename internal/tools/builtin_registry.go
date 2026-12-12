package tools

import (
	"context"
	"errors"
	"fmt"
	"slices"

	einotool "github.com/cloudwego/eino/components/tool"

	"github.com/ycvk/acorn/internal/core"
)

// NativeToolDeps are the dependencies of the eager native tools. Every field
// is required: these tools are part of every run, so a missing dependency is a
// wiring bug and RegisterNativeTools fails on it.
type NativeToolDeps struct {
	ArtifactService core.ArtifactService
	ArtifactContext core.ToolCallContextBridge
	OperatorStore   OperatorQuestionStore
	OperatorContext core.ToolCallContextBridge
	Plan            PlanToolDeps
	Skills          SkillToolDeps
}

type nativeToolDep struct {
	field   string
	present bool
}

// nativeToolFactory checks the dependencies a single eager native tool needs
// and returns the factory that builds it.
func nativeToolFactory(name string, deps NativeToolDeps) (core.ToolFactory, error) {
	artifactDeps := []nativeToolDep{
		{"ArtifactService", deps.ArtifactService != nil},
		{"ArtifactContext", deps.ArtifactContext != nil},
	}
	skillDeps := []nativeToolDep{
		{"Skills.Library", deps.Skills.Library != nil},
		{"Skills.Context", deps.Skills.Context != nil},
		{"Skills.Settings", deps.Skills.Settings != nil},
	}
	var needs []nativeToolDep
	var build func() (einotool.BaseTool, error)
	switch name {
	case "artifact_write":
		needs = artifactDeps
		build = func() (einotool.BaseTool, error) {
			return buildArtifactWriteTool(deps.ArtifactService, deps.ArtifactContext)
		}
	case "artifact_read":
		needs = artifactDeps
		build = func() (einotool.BaseTool, error) { return buildArtifactReadTool(deps.ArtifactService) }
	case "artifact_list":
		needs = artifactDeps
		build = func() (einotool.BaseTool, error) {
			return buildArtifactListTool(deps.ArtifactService, deps.ArtifactContext)
		}
	case "ask_operator":
		needs = []nativeToolDep{
			{"OperatorStore", deps.OperatorStore != nil},
			{"OperatorContext", deps.OperatorContext != nil},
		}
		build = func() (einotool.BaseTool, error) {
			return buildAskOperatorTool(deps.OperatorStore, deps.OperatorContext)
		}
	case "plan":
		needs = []nativeToolDep{
			{"Plan.Store", deps.Plan.Store != nil},
			{"Plan.Context", deps.Plan.Context != nil},
		}
		build = func() (einotool.BaseTool, error) { return buildPlanTool(deps.Plan) }
	case "skill_write":
		needs = skillDeps
		build = func() (einotool.BaseTool, error) { return buildSkillWriteTool(deps.Skills) }
	case "skill_retire":
		needs = skillDeps
		build = func() (einotool.BaseTool, error) { return buildSkillRetireTool(deps.Skills) }
	case "skill_inspect":
		needs = append(slices.Clone(skillDeps), nativeToolDep{"Skills.Packages", deps.Skills.Packages != nil})
		build = func() (einotool.BaseTool, error) { return buildSkillInspectTool(deps.Skills) }
	case "skill_import":
		needs = skillDeps
		build = func() (einotool.BaseTool, error) { return buildSkillImportTool(deps.Skills) }
	default:
		return nil, fmt.Errorf("no factory for native tool %q", name)
	}
	for _, dep := range needs {
		if !dep.present {
			return nil, fmt.Errorf("native tool %q requires NativeToolDeps.%s", name, dep.field)
		}
	}
	return func(context.Context) (einotool.BaseTool, error) {
		return build()
	}, nil
}

// RegisterNativeTools registers every static local tool declared by
// localToolNames/configuredLocalSpec into the core.ToolRegistry. Run-scoped
// tools (runScopedTool) are excluded: they depend on services (web access,
// workstation) built for each run, so they cannot be resolved at wire time.
// The runtime toolset catalog contributes them instead (see BuildWebToolSpecs).
func RegisterNativeTools(registry core.ToolRegistry, deps NativeToolDeps) error {
	if registry == nil {
		return fmt.Errorf("RegisterNativeTools: registry is nil")
	}
	// localToolNames is the canonical name list in canonical order; reusing it
	// keeps the registry from drifting from configuredLocalSpec.
	for _, name := range localToolNames {
		if runScopedTool(name) {
			continue
		}
		spec := configuredLocalSpec(name)
		if name == "skill_inspect" && deps.Skills.Packages == nil {
			if deps.Skills.PackagesDisabledReason == "" {
				return errors.New("RegisterNativeTools: skill_inspect needs NativeToolDeps.Skills.Packages or a PackagesDisabledReason")
			}
			spec.Health = core.ToolHealth{State: core.HealthStateDisabled, Reason: deps.Skills.PackagesDisabledReason}
			if err := registry.Register(spec); err != nil {
				return fmt.Errorf("RegisterNativeTools: register %q: %w", name, err)
			}
			continue
		}
		factory, err := nativeToolFactory(name, deps)
		if err != nil {
			return fmt.Errorf("RegisterNativeTools: %w", err)
		}
		spec.Factory = factory
		if err := registry.Register(spec); err != nil {
			return fmt.Errorf("RegisterNativeTools: register %q: %w", name, err)
		}
	}
	return nil
}
