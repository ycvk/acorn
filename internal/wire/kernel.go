package wire

import (
	"context"
	"fmt"
	"time"

	"github.com/ycvk/acorn/internal/api"
	"github.com/ycvk/acorn/internal/config"
	"github.com/ycvk/acorn/internal/core"
	"github.com/ycvk/acorn/internal/history"
	mcpprovider "github.com/ycvk/acorn/internal/mcp"
	"github.com/ycvk/acorn/internal/runtime"
	"github.com/ycvk/acorn/internal/skills"
	"github.com/ycvk/acorn/internal/store"
	"github.com/ycvk/acorn/internal/tools"
	"github.com/ycvk/acorn/internal/webaccess"
	"github.com/ycvk/acorn/internal/workstation"
)

// kernel is the kernel's part of a container. openKernel and startKernel take
// kernel types only: the personal agent joins through the extension it opened
// the store with and through kernelHooks.
type kernel struct {
	store         *store.Store
	clock         func() time.Time
	skills        *skills.Library
	packageStatus *skills.Status
	// workstation and triggers are nil without a workstation.
	workstation   *workstation.Client
	triggers      *skills.TriggerRunner
	bridge        core.ToolCallContextBridge
	runController *runtime.RunController
	counter       runtime.TokenCounter
	fetcher       *webaccess.FetchService
	policy        webaccess.URLPolicy
	forgetBarrier func(context.Context, core.MemoryExclusion, string) error

	runnerFactory *runtime.RunnerFactory
	executeRun    func(context.Context, core.ExecuteRequest, core.StreamSink) (*runtime.Result, error)
	runResume     *api.RunResumeService
	skillService  *api.SkillService
	threads       *api.ThreadService
	runs          *api.RunService
	events        *api.EventService
	pendingAction *api.PendingActionService
	capabilities  *api.CapabilitiesService
	inbox         *api.InboxService
}

// kernelHooks is what the personal agent adds to the kernel's runs and
// services.
type kernelHooks struct {
	// Sessions lists the threads the owner sees; Sources gives runs the
	// exclusions with the records they took out.
	Sessions core.SessionStore
	Sources  core.SourceStore
	Settings core.RunSettingsReader
	// Extension is what the agent adds to every run.
	Extension runtime.Extension
	// RegisterTools adds the agent's tools beside the kernel's; ToolNames
	// lists them for the skill service and ToolDetails describes the ones the
	// owner decides on.
	RegisterTools func(core.ToolRegistry) error
	ToolNames     []string
	ToolDetails   map[string]api.ToolDetail
	// Summarize writes thread summaries; Forgetter forgets a thread the owner
	// deletes.
	Summarize history.Summarize
	Forgetter interface {
		ForgetThreadForOwner(ctx context.Context, threadID, title string) (core.MemoryForgotten, error)
	}
	// AfterRun runs after every execution and resumption.
	AfterRun func(context.Context, *runtime.Result)
	Events   api.RunEventProjection
}

// openKernel builds what the kernel's runs share before the agent joins: the
// skills, the workstation, web access and the run controller.
func openKernel(ctx context.Context, cfg *config.Config, k *store.Store, clock func() time.Time) (*kernel, error) {
	namespaces, err := runtime.ProviderNamespaces(mcpprovider.ProviderConfigsFromConfig(cfg.MCP.Providers))
	if err != nil {
		return nil, err
	}
	library, err := skills.NewLibrary(k, clock, namespaces)
	if err != nil {
		return nil, err
	}
	if err := library.Seed(ctx); err != nil {
		return nil, fmt.Errorf("built-in skills: %w", err)
	}
	if err := library.CheckProviders(ctx); err != nil {
		return nil, err
	}
	counter, err := runtime.NewTokenCounter()
	if err != nil {
		return nil, err
	}
	fetcher, policy, err := buildWebFetcher(cfg)
	if err != nil {
		return nil, err
	}
	client, err := buildWorkstationClient(cfg)
	if err != nil {
		return nil, err
	}
	kn := &kernel{
		store:         k,
		clock:         clock,
		skills:        library,
		workstation:   client,
		bridge:        runtime.NewContextBridge(),
		runController: runtime.NewRunController(),
		counter:       counter,
		fetcher:       fetcher,
		policy:        policy,
	}
	kn.forgetBarrier = memoryForgetBarrier(kn.runController, k)
	var reporter skills.ServerReporter
	if client != nil {
		reporter = client
		if kn.triggers, err = skills.NewTriggerRunner(library, client, workstation.CommandTimeoutSeconds, workstation.CommandOutputBytes); err != nil {
			return nil, err
		}
	}
	if kn.packageStatus, err = skills.NewStatus(library, k, reporter); err != nil {
		return nil, err
	}
	return kn, nil
}

// start registers the kernel's tools and the agent's, builds the runtime and
// the kernel's services.
func (kn *kernel) start(cfg *config.Config, hooks kernelHooks) error {
	skillDeps := tools.SkillToolDeps{Library: kn.skills, Context: kn.bridge, Settings: hooks.Settings, PackagesDisabledReason: noWorkstation}
	var (
		skillPackages skills.PackageHost
		skillServers  runtime.SkillServerHost
		uploads       runtime.UploadHost
	)
	if kn.workstation != nil {
		skillDeps.Packages, skillDeps.PackagesDisabledReason = kn.workstation, ""
		skillPackages, skillServers, uploads = kn.workstation, kn.workstation, kn.workstation
	}
	registry := tools.NewToolRegistry()
	if err := tools.RegisterNativeTools(registry, tools.NativeToolDeps{
		ArtifactService: kn.store,
		ArtifactContext: kn.bridge,
		OperatorStore:   kn.store,
		OperatorContext: kn.bridge,
		Plan:            tools.PlanToolDeps{Store: kn.store, Context: kn.bridge},
		Skills:          skillDeps,
	}); err != nil {
		return fmt.Errorf("register native tools: %w", err)
	}
	if err := hooks.RegisterTools(registry); err != nil {
		return fmt.Errorf("register the personal agent's tools: %w", err)
	}
	threads, err := history.New(history.Config{Store: hooks.Sources, Count: kn.counter.CountText, Clock: kn.clock, Summarize: hooks.Summarize})
	if err != nil {
		return err
	}
	reviewer, err := buildReviewer(cfg)
	if err != nil {
		return err
	}
	var actionReviewer runtime.ActionReviewer
	if reviewer != nil {
		actionReviewer = reviewer
	}
	if kn.runnerFactory, err = runtime.NewRunnerFactory(runtime.RuntimeDeps{
		Config:          cfg,
		Store:           kn.store,
		Files:           kn.store,
		Uploads:         uploads,
		Skills:          kn.skills,
		SkillPackages:   skillPackages,
		SkillServers:    skillServers,
		ArtifactService: kn.store,
		ToolRegistry:    registry,
		Sources:         hooks.Sources,
		History:         threads,
		Workstation:     buildWorkstationTools(cfg, kn.workstation, kn.store, kn.bridge),
		Reviewer:        actionReviewer,
		Describer:       tools.ApprovalDescriber{Skills: kn.skills},
		Clock:           kn.clock,
		Settings:        hooks.Settings,
		Extension:       hooks.Extension,
	}); err != nil {
		return fmt.Errorf("init runner factory: %w", err)
	}
	kn.executeRun = func(ctx context.Context, req core.ExecuteRequest, sink core.StreamSink) (*runtime.Result, error) {
		exec, err := runtime.NewExecutorWithRunRuntimeAndController(kn.store, kn.runnerFactory, kn.runController)
		if err != nil {
			return nil, err
		}
		result, err := exec.ExecuteMessages(ctx, req, sink)
		hooks.AfterRun(ctx, result)
		return result, err
	}
	resumeRun := func(ctx context.Context, runID string, targets map[string]any, sink core.StreamSink) (*runtime.Result, error) {
		exec, err := runtime.NewExecutorWithRunRuntimeAndController(kn.store, kn.runnerFactory, kn.runController)
		if err != nil {
			return nil, err
		}
		result, err := exec.ResumeWithTargets(ctx, runID, targets, sink)
		hooks.AfterRun(ctx, result)
		return result, err
	}

	kn.runResume = api.NewRunResumeService(kn.store).WithResume(resumeRun)
	if kn.skillService, err = api.NewSkillService(cfg, kn.skills, kn.packageStatus, hooks.ToolNames); err != nil {
		return err
	}
	if kn.threads, err = api.NewThreadService(hooks.Sessions, kn.store, kn.store, hooks.Forgetter, kn.forgetBarrier, cfg.Files.MaxUploadBytes()); err != nil {
		return err
	}
	kn.runs = api.NewRunService(kn.store, kn.threads, kn.executeRun, kn.runController).WithResumer(kn.runResume)
	kn.runResume.WithContinue(kn.runs.ContinueRun)
	kn.events = api.NewEventService(kn.store, kn.store, hooks.Events)
	kn.pendingAction = api.NewPendingActionService(kn.store).WithSkillPackages(kn.store).WithSkillChanges(kn.skills).WithToolDetails(hooks.ToolDetails).WithResumer(kn.runResume)
	if kn.capabilities, err = api.NewCapabilitiesService(cfg, kn.skillService.Snapshot, func(ctx context.Context, cfgs []core.ProviderConfig) []core.ProviderInfo {
		return mcpprovider.Doctor(ctx, cfgs, kn.store)
	}, kn.runnerFactory.BuildCapabilitySpecs); err != nil {
		return err
	}
	kn.inbox = api.NewInboxService(kn.store, kn.capabilities)
	return nil
}
