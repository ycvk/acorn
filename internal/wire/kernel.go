package wire

import (
	"context"
	"errors"
	"fmt"
	"os"
	"time"

	"github.com/ycvk/acorn/internal/api"
	"github.com/ycvk/acorn/internal/config"
	"github.com/ycvk/acorn/internal/core"
	"github.com/ycvk/acorn/internal/history"
	"github.com/ycvk/acorn/internal/local"
	mcpprovider "github.com/ycvk/acorn/internal/mcp"
	"github.com/ycvk/acorn/internal/runtime"
	"github.com/ycvk/acorn/internal/skills"
	"github.com/ycvk/acorn/internal/store"
	"github.com/ycvk/acorn/internal/tools"
	"github.com/ycvk/acorn/internal/webaccess"
)

// kernel is the kernel's part of a container. openKernel and kernel.start
// take kernel types only: the personal agent joins through the extension it
// opened the store with and through kernelHooks.
type kernel struct {
	store         *store.Store
	clock         func() time.Time
	skills        *skills.Library
	packageStatus *skills.Status
	// local runs the agent's commands and files; its packages' servers log
	// to localLog.
	local         *local.Host
	localLog      *os.File
	triggers      *skills.TriggerRunner
	bridge        core.ToolCallContextBridge
	runController *runtime.RunController
	counter       runtime.TokenCounter
	fetcher       *webaccess.FetchService
	policy        webaccess.URLPolicy
	forgetBarrier func(context.Context, core.MemoryExclusion, string) error

	runnerFactory *runtime.RunnerFactory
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
	// Ready reports why runs cannot execute, or nil when they can.
	Ready func() error
}

// openKernel builds what the kernel's runs share before the agent joins: the
// skills, the host that runs commands, web access and the run controller.
// The caller closes the kernel's host once it is built.
func openKernel(ctx context.Context, cfg *config.Config, k *store.Store, clock func() time.Time, trusted []string) (*kernel, error) {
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
	fetcher, policy, err := buildWebFetcher(cfg, trusted)
	if err != nil {
		return nil, err
	}
	host, log, err := openLocal(cfg)
	if err != nil {
		return nil, err
	}
	kn := &kernel{
		store:         k,
		clock:         clock,
		skills:        library,
		local:         host,
		localLog:      log,
		bridge:        runtime.NewContextBridge(),
		runController: runtime.NewRunController(),
		counter:       counter,
		fetcher:       fetcher,
		policy:        policy,
	}
	kn.forgetBarrier = memoryForgetBarrier(kn.runController, k)
	if kn.triggers, err = skills.NewTriggerRunner(library, host, local.CommandTimeoutSeconds, local.CommandOutputBytes); err != nil {
		return nil, errors.Join(err, kn.closeLocal())
	}
	if kn.packageStatus, err = skills.NewStatus(library, k, host); err != nil {
		return nil, errors.Join(err, kn.closeLocal())
	}
	return kn, nil
}

// closeLocal stops the host's jobs and servers, then closes their log.
func (kn *kernel) closeLocal() error {
	kn.local.Close()
	return kn.localLog.Close()
}

// start registers the kernel's tools and the agent's, builds the runtime and
// the kernel's services.
func (kn *kernel) start(cfg *config.Config, hooks kernelHooks) error {
	skillDeps := tools.SkillToolDeps{Library: kn.skills, Packages: kn.local, WorkDir: threadWorkDir(kn.store, kn.bridge, kn.local), Context: kn.bridge, Settings: hooks.Settings}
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
		Uploads:         kn.local,
		Skills:          kn.skills,
		SkillPackages:   kn.local,
		SkillServers:    kn.local,
		ArtifactService: kn.store,
		ToolRegistry:    registry,
		Sources:         hooks.Sources,
		History:         threads,
		Workstation:     buildWorkstationTools(cfg, kn.local, kn.store, kn.bridge),
		SubRunScratch:   kn.local.SubRunScratch(),
		LocalDir:        kn.local.Dir(),
		Reviewer:        actionReviewer,
		Describer:       tools.ApprovalDescriber{Skills: kn.skills},
		Clock:           kn.clock,
		Settings:        hooks.Settings,
		Extension:       hooks.Extension,
	}); err != nil {
		return fmt.Errorf("init runner factory: %w", err)
	}
	executeRun := func(ctx context.Context, req core.ExecuteRequest, sink core.StreamSink) (*runtime.Result, error) {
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
	kn.runs = api.NewRunService(kn.store, kn.threads, executeRun, kn.runController).WithResumer(kn.runResume)
	kn.runResume.WithContinue(kn.runs.ContinueRun)
	kn.events = api.NewEventService(kn.store, kn.store, hooks.Events)
	kn.pendingAction = api.NewPendingActionService(kn.store).WithSkillPackages(kn.store).WithSkillChanges(kn.skills).WithToolDetails(hooks.ToolDetails).WithResumer(kn.runResume)
	if kn.capabilities, err = api.NewCapabilitiesService(cfg, hooks.Ready, kn.skillService.Snapshot, func(ctx context.Context, cfgs []core.ProviderConfig) []core.ProviderInfo {
		return mcpprovider.Doctor(ctx, cfgs, kn.store)
	}, kn.runnerFactory.BuildCapabilitySpecs); err != nil {
		return err
	}
	kn.inbox = api.NewInboxService(kn.store, kn.capabilities)
	return nil
}

// buildWebFetcher fetches under the configured outbound policy, for watches,
// feed discovery and the pages of news issues. The trusted addresses are
// reached even on a loopback or private address.
func buildWebFetcher(cfg *config.Config, trusted []string) (*webaccess.FetchService, webaccess.URLPolicy, error) {
	policy := webaccess.URLPolicy{AllowPrivateNetworks: cfg.WebAccess.AllowPrivateNetworks, Trusted: trusted}
	fetcher, err := webaccess.NewFetchService(webaccess.FetchConfig{
		UserAgent:        webaccess.UserAgent,
		Timeout:          webaccess.FetchTimeout,
		MaxResponseBytes: webaccess.MaxResponseBytes,
		Policy:           policy,
	})
	if err != nil {
		return nil, policy, fmt.Errorf("watch fetcher: %w", err)
	}
	return fetcher, policy, nil
}
