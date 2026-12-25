package runtime

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sort"

	"github.com/cloudwego/eino/schema"

	"github.com/cloudwego/eino/adk"
	einomodel "github.com/cloudwego/eino/components/model"
	"github.com/ycvk/acorn/core"
	"github.com/ycvk/acorn/skills"
	"github.com/ycvk/acorn/tools"
)

type RunnerFactory struct {
	deps     RuntimeDeps
	mcpCache *mcpManagerCache
}

func NewRunnerFactory(deps RuntimeDeps) (*RunnerFactory, error) {
	if err := validateRuntimeDeps(deps); err != nil {
		return nil, fmt.Errorf("build runtime deps: %w", err)
	}
	return &RunnerFactory{deps: deps, mcpCache: &mcpManagerCache{}}, nil
}

// forThread is the factory of a run of a thread: its commands start in the
// thread's working directory, or in the agent's own when the thread has none,
// and its jobs are the thread's.
func (f *RunnerFactory) forThread(ctx context.Context, sessionID string) (*RunnerFactory, error) {
	session, err := f.deps.Store.LoadSession(ctx, sessionID)
	if err != nil {
		return nil, fmt.Errorf("the run's thread: %w", err)
	}
	deps := f.deps
	deps.HostTools.Thread = sessionID
	if session.WorkDir != "" {
		deps.HostTools.WorkDir = session.WorkDir
	}
	return &RunnerFactory{deps: deps, mcpCache: f.mcpCache}, nil
}

func (f *RunnerFactory) New(ctx context.Context, req RunnerBuildRequest) (*ActiveRunner, error) {
	if req.SubRuns == nil {
		return nil, errors.New("runner build requires a sub-run launcher")
	}
	f, err := f.forThread(ctx, req.SessionID)
	if err != nil {
		return nil, err
	}
	chatModel, err := NewChatModel(ctx, f.deps.Config)
	if err != nil {
		return nil, err
	}
	mcpManager, err := bootstrapRunMCP(ctx, f.deps, f.mcpCache, req)
	if err != nil {
		return nil, err
	}
	settings, err := f.deps.Settings.RunSettings(ctx)
	if err != nil {
		return nil, err
	}
	delegate, err := tools.BuildDelegateToolSpec(tools.DelegateToolDeps{Delegator: &delegation{
		store: f.deps.Store, scratch: f.deps.SubRunScratch, launcher: req.SubRuns, parent: req.RunID, sessionID: req.SessionID,
		autonomous: req.Autonomous, rules: settings.Approval, clock: f.deps.Clock,
	}})
	if err != nil {
		return nil, err
	}
	own := []core.ToolSpec{delegate}
	if f.deps.Extension.SessionTools != nil {
		extra, err := f.deps.Extension.SessionTools(ctx, req.SessionID)
		if err != nil {
			return nil, err
		}
		own = append(own, extra...)
	}
	capabilities, err := buildRunCapabilities(ctx, f.deps, mcpManager, own, nil)
	if err != nil {
		return nil, err
	}
	return f.newAgentRunner(ctx, req, chatModel, capabilities, settings)
}

// NewSubRun builds a sub-run: its brief is its whole input, and it gets the
// tools subRunTool keeps, submit, and its approval rules.
func (f *RunnerFactory) NewSubRun(ctx context.Context, req SubRunBuildRequest) (*ActiveRunner, error) {
	f, err := f.forThread(ctx, req.SessionID)
	if err != nil {
		return nil, err
	}
	chatModel, err := NewChatModel(ctx, f.deps.Config)
	if err != nil {
		return nil, err
	}
	// A sub-run cannot ask the owner, so MCP elicitations do not go to it.
	mcpManager, err := runMCPManager(ctx, f.deps, f.mcpCache)
	if err != nil {
		return nil, err
	}
	submit, err := tools.BuildSubmitToolSpec(tools.SubmitToolDeps{Store: f.deps.Store, Context: artifactToolBridge{}})
	if err != nil {
		return nil, err
	}
	capabilities, err := buildRunCapabilities(ctx, f.deps, mcpManager, []core.ToolSpec{submit}, f.deps.Extension.subRunTool)
	if err != nil {
		return nil, err
	}
	failed := newFailedToolCalls()
	runner, err := buildSubRunRunner(ctx, f.deps, subRunRunnerRequest{
		ChatModel:   chatModel,
		Catalog:     capabilities.catalog,
		Skills:      capabilities.skillSnapshot,
		SkillDir:    capabilities.skillDir,
		Rules:       req.Rules,
		FailedCalls: failed,
	})
	if err != nil {
		return nil, err
	}
	return &ActiveRunner{Runner: runner, FailedCalls: failed, ToolCatalog: capabilities.catalog}, nil
}

// BuildCapabilitySpecs returns the non-MCP tool specs a run can see: the
// registry's native tools plus the per-run toolset (web, memory, skill) and
// the tools runs and sub-runs get of their own. MCP tools are reported per
// provider by the capability snapshot.
func (f *RunnerFactory) BuildCapabilitySpecs(ctx context.Context) ([]core.ToolSpec, error) {
	toolset, err := buildToolset(ctx, f.deps)
	if err != nil {
		return nil, err
	}
	var specs []core.ToolSpec
	for _, spec := range f.deps.ToolRegistry.Specs() {
		if spec.Kind != core.ToolKindMCP {
			specs = append(specs, spec)
		}
	}
	specs = append(specs, toolset.Specs()...)
	for _, name := range []string{"delegate", "submit"} {
		spec, ok := tools.ConfiguredLocalSpec(name)
		if !ok {
			return nil, fmt.Errorf("%s is not a local tool", name)
		}
		specs = append(specs, spec)
	}
	for i := range specs {
		specs[i].Tool = nil
		specs[i].Factory = nil
	}
	sort.Slice(specs, func(i, j int) bool { return specs[i].Name < specs[j].Name })
	return specs, nil
}

// Close releases the cached MCP manager.
func (f *RunnerFactory) Close() error {
	return closeMCPCache(f.mcpCache)
}

func validateRuntimeDeps(deps RuntimeDeps) error {
	if deps.Config == nil {
		return errors.New("config is required")
	}
	if deps.Store == nil {
		return errors.New("store is required")
	}
	if deps.ToolRegistry == nil {
		return errors.New("tool registry is required")
	}
	if deps.Skills == nil {
		return errors.New("skill library is required")
	}
	if deps.Files == nil {
		return errors.New("thread files are required")
	}
	if deps.Sources == nil || deps.Clock == nil {
		return errors.New("sources and clock are required")
	}
	if deps.Settings == nil {
		return errors.New("settings are required")
	}
	if deps.ArtifactService == nil {
		return errors.New("artifact service is required")
	}
	if deps.History == nil {
		return errors.New("thread history is required")
	}
	return nil
}

type runCapabilities struct {
	catalog       *tools.Catalog
	skillSnapshot *skills.Snapshot
	// skillDir is where the host holds the files of skills that carry
	// them.
	skillDir string
}

func (f *RunnerFactory) newAgentRunner(ctx context.Context, req RunnerBuildRequest, chatModel einomodel.AgenticModel, capabilities *runCapabilities, settings core.RunSettings) (*ActiveRunner, error) {
	var instruction string
	if f.deps.Extension.Instruction != nil {
		var err error
		if instruction, err = f.deps.Extension.Instruction(ctx); err != nil {
			return nil, err
		}
	}
	infos := make([]*schema.ToolInfo, 0)
	for _, spec := range capabilities.catalog.EnabledSpecs() {
		if spec.Tool != nil {
			info, err := spec.Tool.Info(ctx)
			if err != nil {
				return nil, err
			}
			infos = append(infos, info)
		}
	}
	counter, err := NewTokenCounter()
	if err != nil {
		return nil, err
	}
	toolTokens, err := counter.CountMessages(ctx, nil, infos)
	if err != nil {
		return nil, err
	}
	if f.deps.Extension.BeforeRun != nil {
		if err := f.deps.Extension.BeforeRun(ctx); err != nil {
			return nil, err
		}
	}
	owner, err := loadOwnerFiles(ctx, f.deps.Files, f.deps.Uploads, req.SessionID)
	if err != nil {
		return nil, err
	}
	for _, read := range f.deps.Extension.MessageNotes {
		notes, err := read(ctx, req.SessionID)
		if err != nil {
			return nil, err
		}
		owner.notes = append(owner.notes, notes)
	}
	mem, err := prepareRunMemory(ctx, f.deps, req, instruction, settings.Location, toolTokens, owner)
	if err != nil {
		return nil, err
	}
	failed, barrier := newFailedToolCalls(), newEventBarrier()
	reports := newSubRunReportMiddleware(f.deps.Store, f.deps.Sources, mem, req.RunID)
	runner, err := buildAgentRunner(ctx, f.deps, agentRunnerRequest{
		RunID:       req.RunID,
		Memory:      mem,
		ChatModel:   chatModel,
		Catalog:     capabilities.catalog,
		Skills:      capabilities.skillSnapshot,
		SkillDir:    capabilities.skillDir,
		Instruction: instruction,
		FailedCalls: failed,
		Barrier:     barrier,
		Settings:    settings,
		Reports:     reports,
	})
	if err != nil {
		return nil, err
	}
	return &ActiveRunner{
		Runner:      runner,
		FailedCalls: failed,
		Barrier:     barrier,
		Memory:      mem,
		ToolCatalog: capabilities.catalog,
		Reports:     reports,
	}, nil
}

// RunnerBuildRequest holds the parameters for building a new run.
type RunnerBuildRequest struct {
	Wake string
	// Standalone leaves the thread's earlier messages out of the run.
	Standalone bool
	SessionID  string
	RunID      string
	// Autonomous runs woke themselves; their sub-runs count toward the same
	// budgets.
	Autonomous bool
	// SubRuns runs what the run delegates.
	SubRuns *Executor
}

// SubRunBuildRequest is a sub-run to build: its run, the conversation of the
// run that delegated it, and the approval rules it keeps.
type SubRunBuildRequest struct {
	RunID     string
	SessionID string
	Rules     core.ApprovalRules
}

// ActiveRunner is a built run. Sub-runs have no Memory, no Barrier and no
// Reports.
type ActiveRunner struct {
	Memory      *runMemory
	Runner      *adk.TypedRunner[*schema.AgenticMessage]
	FailedCalls *failedToolCalls
	Barrier     *eventBarrier
	ToolCatalog *tools.Catalog
	Reports     *subRunReportMiddleware
}

func loadStableSkillSnapshot(ctx context.Context, library SkillLibrary, eligibility skills.EligibilityContext) (*skills.Snapshot, error) {
	scan, err := library.Scan(ctx)
	if err != nil {
		return nil, fmt.Errorf("load skills: %w", err)
	}
	snapshot := skills.BuildSnapshot(*scan, eligibility)
	return &snapshot, nil
}

// syncSkillPackages puts the files of the run's skills where the agent runs
// them and returns where they are. When they cannot be put there, skills that
// carry files leave the run with the reason; the rest of the run does not
// need them.
func syncSkillPackages(ctx context.Context, library SkillLibrary, host skills.PackageHost, snapshot skills.Snapshot) (string, skills.Snapshot) {
	dir, err := library.Sync(ctx, host, snapshot)
	if err == nil {
		return dir, snapshot
	}
	slog.Warn("skill package sync failed", "error", err)
	out := skills.CopySnapshot(snapshot)
	for i, view := range out.Skills {
		if view.Eligible && len(view.Files) > 0 {
			out.Skills[i].Eligible = false
			out.Skills[i].DisabledReasons = append(out.Skills[i].DisabledReasons, "package_sync_failed")
		}
	}
	return "", out
}
