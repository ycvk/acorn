package tools

import (
	"slices"
	"strings"

	"github.com/ycvk/acorn/internal/core"
)

// localToolNames is the single source of truth for the static local toolset:
// ConfiguredLocalSpecs, ConfiguredLocalSpec and RegisterNativeTools all derive
// from it, so the tool list lives in exactly one place.
var localToolNames = []string{
	"artifact_write",
	"artifact_read",
	"artifact_list",
	"ask_operator",
	"plan",
	"skill_write",
	"skill_retire",
	"skill_inspect",
	"skill_import",
	"web_fetch",
	"web_search",
	"shell",
	"job",
	"files",
	"send_file",
	"delegate",
	"submit",
}

// runScopedTool reports whether the runtime toolset builds the tool for each
// run from live services (web access, workstation, the run's sub-runs)
// instead of the registry resolving it from wire-time dependencies.
func runScopedTool(name string) bool {
	switch name {
	case "web_fetch", "web_search", "shell", "job", "files", "send_file", "delegate", "submit":
		return true
	}
	return false
}

func ConfiguredLocalSpecs() []core.ToolSpec {
	specs := make([]core.ToolSpec, 0, len(localToolNames))
	for _, name := range localToolNames {
		specs = append(specs, configuredLocalSpec(name))
	}
	return specs
}

func ConfiguredLocalSpec(name string) (core.ToolSpec, bool) {
	name = strings.TrimSpace(name)
	if slices.Contains(localToolNames, name) {
		return configuredLocalSpec(name), true
	}
	return core.ToolSpec{}, false
}

func configuredLocalSpec(name string) core.ToolSpec {
	category := core.ToolCategoryInspect
	switch name {
	case "artifact_read", "artifact_list", "skill_inspect", "web_fetch", "web_search":
		category = core.ToolCategoryRead
	case "artifact_write", "skill_write", "skill_retire", "skill_import":
		category = core.ToolCategoryWrite
	case "ask_operator", "delegate", "submit", "shell", "job", "files", "send_file":
		category = core.ToolCategoryIntegration
	}
	return LocalSpec(name, category)
}

// LocalSpec is the spec of a healthy native tool built in Acorn.
func LocalSpec(name string, category core.ToolCategory) core.ToolSpec {
	return core.ToolSpec{
		ToolContract: core.ToolContract{
			Name:     name,
			Source:   "local",
			Kind:     core.ToolKindNative,
			Category: category,
		},
		Health: core.ToolHealth{State: core.HealthStateHealthy},
	}
}
