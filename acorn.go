// Package acorn assembles the kernel a product builds its agent on: the
// runtime that runs the agent, its tools, skills and local execution, and the
// services over threads, runs, approvals and skills.
//
// A product opens its store, calls Open to build what the kernel's runs
// share, builds its own parts on those, then calls Start with its tools, its
// run extension and the hooks the kernel has no implementation of.
package acorn

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"sync/atomic"
	"time"

	"github.com/ycvk/acorn/acp"
	"github.com/ycvk/acorn/api"
	"github.com/ycvk/acorn/claudecode"
	"github.com/ycvk/acorn/codex"
	"github.com/ycvk/acorn/config"
	"github.com/ycvk/acorn/core"
	"github.com/ycvk/acorn/history"
	"github.com/ycvk/acorn/local"
	mcpprovider "github.com/ycvk/acorn/mcp"
	"github.com/ycvk/acorn/runtime"
	"github.com/ycvk/acorn/skills"
	"github.com/ycvk/acorn/store"
	"github.com/ycvk/acorn/tools"
	"github.com/ycvk/acorn/webaccess"
)

// Options are what the product gives the kernel when it opens it.
type Options struct {
	// Clock drives the skills and the runs' history; nil is time.Now.
	Clock func() time.Time
	// Trusted lists addresses the web fetcher reaches even on a loopback or
	// private address.
	Trusted []string
}

// Hooks is what the product adds to the kernel's runs and services.
// Sessions, Sources, Settings, Summarize and Forgetter are required; the
// others may be left out.
type Hooks struct {
	// Sessions lists the threads the owner sees; Sources gives runs the
	// exclusions with the records they took out.
	Sessions core.SessionStore
	Sources  core.SourceStore
	Settings core.RunSettingsReader
	// Extension is what the product adds to every run; left out, runs get
	// nothing besides the kernel's.
	Extension runtime.Extension
	// RegisterTools adds the product's tools beside the kernel's; ToolNames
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
	// Events projects the run events clients see; left out, only the
	// runtime's.
	Events api.RunEventProjection
	// Ready reports why runs cannot execute, or nil when they can; left out,
	// the kernel's config decides.
	Ready func() error
	// AgentMCP mounts the product's HTTP MCP servers into the processes of
	// agents; nil mounts none.
	AgentMCP core.AgentMCPProvider
	// AgentSettings gives agent turns the session's model, effort and
	// permission mode; nil leaves the agent's own.
	AgentSettings core.AgentSettingsProvider
	// AgentPermissions decides calls agents ask permission for before the
	// owner is asked; nil asks the owner about every one.
	AgentPermissions core.AgentPermissionPolicy
}

// Kernel is the kernel of one process: what its runs share once Open
// returns, and the runtime and services once Start returns.
type Kernel struct {
	cfg           *config.Config
	store         *store.Store
	clock         func() time.Time
	skills        *skills.Library
	packageStatus *skills.Status
	// local runs the agent's commands and files; its packages' servers log
	// to localLog.
	local    *local.Host
	localLog *os.File
	// agents runs the threads opened with an agent and reads their options.
	agents *agentRunners
	// executing counts the runs this process executes or resumes, each
	// until its AfterRun returns.
	executing     atomic.Int64
	triggers      *skills.TriggerRunner
	bridge        core.ToolCallContextBridge
	runController *runtime.RunController
	counter       runtime.TokenCounter
	fetcher       *webaccess.FetchService
	policy        webaccess.URLPolicy
	forgetBarrier func(context.Context, core.MemoryExclusion, string) error

	runnerFactory *runtime.RunnerFactory
	runResume     *api.RunResumeService
	services      api.Services
}

// runStopTimeout bounds how long Close waits for the runs it cancels to
// record their end before the store closes. A run still going then is failed
// by the next Open.
const runStopTimeout = 10 * time.Second

// Open builds what the kernel's runs share, on a store the caller opened:
// the skills, the host that runs commands, web access and the run
// controller. It fails the runs the last process left running.
func Open(ctx context.Context, cfg *config.Config, db *store.Store, opts Options) (*Kernel, error) {
	if cfg == nil || db == nil {
		return nil, errors.New("acorn: cfg and db are required")
	}
	clock := opts.Clock
	if clock == nil {
		clock = time.Now
	}
	runtime.RegisterTypes()
	if err := failAbandonedRuns(ctx, db); err != nil {
		return nil, err
	}
	namespaces, err := runtime.ProviderNamespaces(mcpprovider.ProviderConfigsFromConfig(cfg.MCP.Providers))
	if err != nil {
		return nil, err
	}
	library, err := skills.NewLibrary(db, clock, namespaces)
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
	fetcher, policy, err := buildWebFetcher(cfg, opts.Trusted)
	if err != nil {
		return nil, err
	}
	host, log, err := openLocal(cfg)
	if err != nil {
		return nil, err
	}
	k := &Kernel{
		cfg:           cfg,
		store:         db,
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
	k.forgetBarrier = memoryForgetBarrier(k.runController, db)
	if k.triggers, err = skills.NewTriggerRunner(library, host, local.CommandTimeoutSeconds, local.CommandOutputBytes); err != nil {
		return nil, errors.Join(err, k.closeLocal())
	}
	if k.packageStatus, err = skills.NewStatus(library, db, host); err != nil {
		return nil, errors.Join(err, k.closeLocal())
	}
	return k, nil
}

// Start registers the kernel's tools and the product's, builds the runtime
// and the services.
func (k *Kernel) Start(hooks Hooks) error {
	switch {
	case hooks.Sessions == nil:
		return errors.New("acorn: hooks.Sessions is required")
	case hooks.Sources == nil:
		return errors.New("acorn: hooks.Sources is required")
	case hooks.Settings == nil:
		return errors.New("acorn: hooks.Settings is required")
	case hooks.Summarize == nil:
		return errors.New("acorn: hooks.Summarize is required")
	case hooks.Forgetter == nil:
		return errors.New("acorn: hooks.Forgetter is required")
	}
	afterRun := hooks.AfterRun
	if afterRun == nil {
		afterRun = func(context.Context, *runtime.Result) {}
	}
	events := hooks.Events
	if events == nil {
		events = api.RuntimeEvents{}
	}
	ready := hooks.Ready
	if ready == nil {
		ready = k.cfg.ValidateExecutionReady
	}
	skillDeps := tools.SkillToolDeps{Library: k.skills, Packages: k.local, WorkDir: k.ThreadWorkDir, Context: k.bridge, Settings: hooks.Settings}
	registry := tools.NewToolRegistry()
	if err := tools.RegisterNativeTools(registry, tools.NativeToolDeps{
		ArtifactService: k.store,
		ArtifactContext: k.bridge,
		OperatorStore:   k.store,
		OperatorContext: k.bridge,
		Plan:            tools.PlanToolDeps{Store: k.store, Context: k.bridge},
		Skills:          skillDeps,
	}); err != nil {
		return fmt.Errorf("register native tools: %w", err)
	}
	if hooks.RegisterTools != nil {
		if err := hooks.RegisterTools(registry); err != nil {
			return fmt.Errorf("register the product's tools: %w", err)
		}
	}
	threads, err := history.New(history.Config{Store: hooks.Sources, Count: k.counter.CountText, Clock: k.clock, Summarize: hooks.Summarize})
	if err != nil {
		return err
	}
	reviewer, err := buildReviewer(k.cfg)
	if err != nil {
		return err
	}
	env := func() []string { return k.local.ChildEnv(nil) }
	k.agents = &agentRunners{
		cfg:    k.cfg,
		acp:    acp.NewRunner(k.cfg.Agents, env, hooks.AgentMCP),
		claude: claudecode.New(k.cfg.Agents, env, hooks.AgentMCP, agentTurnOpener{k}),
		codex:  codex.New(k.cfg.Agents, env, hooks.AgentMCP),
	}
	var actionReviewer runtime.ActionReviewer
	if reviewer != nil {
		actionReviewer = reviewer
	}
	if k.runnerFactory, err = runtime.NewRunnerFactory(runtime.RuntimeDeps{
		Config:           k.cfg,
		Store:            k.store,
		Files:            k.store,
		Uploads:          k.local,
		Skills:           k.skills,
		SkillPackages:    k.local,
		SkillServers:     k.local,
		ArtifactService:  k.store,
		ToolRegistry:     registry,
		Sources:          hooks.Sources,
		History:          threads,
		HostTools:        buildHostTools(k.cfg, k.local, k.store, k.bridge),
		SubRunScratch:    k.local.SubRunScratch(),
		LocalDir:         k.local.Dir(),
		Reviewer:         actionReviewer,
		Describer:        tools.ApprovalDescriber{Skills: k.skills},
		Clock:            k.clock,
		Settings:         hooks.Settings,
		Extension:        hooks.Extension,
		Agents:           k.agents,
		AgentMCP:         hooks.AgentMCP,
		AgentSettings:    hooks.AgentSettings,
		AgentPermissions: hooks.AgentPermissions,
	}); err != nil {
		return fmt.Errorf("init runner factory: %w", err)
	}
	executeRun := func(ctx context.Context, req core.ExecuteRequest, sink core.StreamSink) (*runtime.Result, error) {
		k.executing.Add(1)
		defer k.executing.Add(-1)
		exec, err := k.Executor()
		if err != nil {
			return nil, err
		}
		result, err := exec.ExecuteMessages(ctx, req, sink)
		afterRun(ctx, result)
		return result, err
	}
	resumeRun := func(ctx context.Context, runID string, targets map[string]any, sink core.StreamSink) (*runtime.Result, error) {
		k.executing.Add(1)
		defer k.executing.Add(-1)
		exec, err := k.Executor()
		if err != nil {
			return nil, err
		}
		result, err := exec.ResumeWithTargets(ctx, runID, targets, sink)
		afterRun(ctx, result)
		return result, err
	}

	k.runResume = api.NewRunResumeService(k.store).WithResume(resumeRun)
	skillService, err := api.NewSkillService(k.cfg, k.skills, hooks.ToolNames)
	if err != nil {
		return err
	}
	threadService, err := api.NewThreadService(hooks.Sessions, k.store, k.store, k.store, hooks.Forgetter, k.forgetBarrier, k.cfg.Files.MaxUploadBytes(), k.cfg.Agents)
	if err != nil {
		return err
	}
	runs := api.NewRunService(k.store, threadService, executeRun, k.runController).WithResumer(k.runResume)
	k.runResume.WithContinue(runs.ContinueRun)
	capabilities, err := api.NewCapabilitiesService(k.cfg, ready, skillService.Snapshot, func(ctx context.Context, cfgs []core.ProviderConfig) []core.ProviderInfo {
		return mcpprovider.Doctor(ctx, cfgs, k.store)
	}, k.runnerFactory.BuildCapabilitySpecs)
	if err != nil {
		return err
	}
	k.services = api.Services{
		Threads:       threadService,
		Runs:          runs,
		Events:        api.NewEventService(k.store, events),
		PendingAction: api.NewPendingActionService(k.store).WithSkillPackages(k.store).WithSkillChanges(k.skills).WithToolDetails(hooks.ToolDetails).WithResumer(k.runResume),
		Skills:        skillService,
		Capabilities:  capabilities,
	}
	return nil
}

// Services is the set of services Start built.
func (k *Kernel) Services() api.Services {
	return k.services
}

// failAbandonedRuns fails the runs a process that stopped left running.
func failAbandonedRuns(ctx context.Context, db *store.Store) error {
	abandoned, err := db.FailAbandonedRuns(ctx, core.AbandonedRunError)
	if len(abandoned) > 0 {
		slog.Warn("failed runs whose process stopped before they ended", "runs", abandoned)
	}
	return err
}

// ContinueRuns goes on with the runs another process left running as it was
// killed, resumes every interrupted run whose pending actions are all
// decided, then starts a run in every thread whose owner messages wait with
// none of its runs going.
func (k *Kernel) ContinueRuns(ctx context.Context) error {
	return errors.Join(
		failAbandonedRuns(ctx, k.store), k.services.Runs.ResumeAbandonedRuns(ctx),
		k.runResume.ResumeReadyRuns(ctx), k.services.Runs.StartQueuedRuns(ctx),
	)
}

// Busy reports whether this process has runs to see through: a run it
// executes, until the run's AfterRun returns, one it created to execute,
// such as the next run a finished one started, or a turn an agent's process
// runs, as one the agent started on its own.
func (k *Kernel) Busy(ctx context.Context) (bool, error) {
	if k.executing.Load() > 0 || k.agents != nil && (k.agents.claude.Busy() || k.agents.codex.Busy()) {
		return true, nil
	}
	return k.store.RunsInProcess(ctx)
}

// SettleAgent sets the session of the thread's agent to settings while its
// turn runs, for the agent's next call of the model on, and reports whether it
// did. It does not when no turn runs or the agent takes settings only as a
// turn starts; the thread's next turn then asks Hooks.AgentSettings.
func (k *Kernel) SettleAgent(ctx context.Context, threadID string, settings core.AgentSettings) (bool, error) {
	if k.agents == nil {
		return false, errors.New("acorn: SettleAgent needs the kernel started")
	}
	thread, err := k.store.LoadSession(ctx, threadID)
	if err != nil {
		return false, err
	}
	return k.agents.settle(ctx, *thread, settings)
}

// AgentOptions starts the configured agent in dir and reads the models, with
// the effort each takes, and the permission modes its sessions offer. It needs
// the kernel started.
func (k *Kernel) AgentOptions(ctx context.Context, agent, dir string) (core.AgentOptions, error) {
	if k.agents == nil {
		return core.AgentOptions{}, errors.New("acorn: AgentOptions needs the kernel started")
	}
	return k.agents.Options(ctx, agent, dir)
}

// Executor executes runs the way the run service does, without its queue.
func (k *Kernel) Executor() (*runtime.Executor, error) {
	return runtime.NewExecutorWithRunRuntimeAndController(k.store, k.runnerFactory, k.runController)
}

// Close stops the runs, then closes the agents' processes, the runner
// factory and the host. The caller closes the store.
func (k *Kernel) Close() error {
	var errs []error
	stopCtx, cancel := context.WithTimeout(context.Background(), runStopTimeout)
	if err := k.runController.Stop(stopCtx); err != nil {
		errs = append(errs, err)
	}
	cancel()
	// A kernel that failed to start has no agents' drivers.
	if k.agents != nil {
		if err := errors.Join(k.agents.claude.Close(), k.agents.codex.Close()); err != nil {
			errs = append(errs, err)
		}
	}
	// A kernel that failed to start has no runner factory.
	if k.runnerFactory != nil {
		if err := k.runnerFactory.Close(); err != nil {
			errs = append(errs, err)
		}
	}
	if err := k.closeLocal(); err != nil {
		errs = append(errs, err)
	}
	return errors.Join(errs...)
}

// closeLocal stops the host's jobs and servers, then closes their log.
func (k *Kernel) closeLocal() error {
	k.local.Close()
	return k.localLog.Close()
}

// Local runs the agent's commands and files on this computer.
func (k *Kernel) Local() *local.Host { return k.local }

// Skills is the skill library.
func (k *Kernel) Skills() *skills.Library { return k.skills }

// PackageStatus reads how the packages of the skills in use run.
func (k *Kernel) PackageStatus() *skills.Status { return k.packageStatus }

// Triggers runs the triggers of skill packages.
func (k *Kernel) Triggers() *skills.TriggerRunner { return k.triggers }

// Context tells a tool call which thread and run it belongs to.
func (k *Kernel) Context() core.ToolCallContextBridge { return k.bridge }

// Fetcher fetches under the configured outbound policy.
func (k *Kernel) Fetcher() *webaccess.FetchService { return k.fetcher }

// URLPolicy is the outbound policy the fetcher checks addresses against.
func (k *Kernel) URLPolicy() webaccess.URLPolicy { return k.policy }

// ForgetBarrier commits a memory exclusion to the running executions and
// waits until the ones it lists have stopped.
func (k *Kernel) ForgetBarrier() func(context.Context, core.MemoryExclusion, string) error {
	return k.forgetBarrier
}

// ThreadWorkDir returns the directory the current thread's relative paths
// resolve in: the thread's own, or the agent's when it has none.
func (k *Kernel) ThreadWorkDir(ctx context.Context) (string, error) {
	session, err := k.store.LoadSession(ctx, k.bridge.CurrentSessionID(ctx))
	if err != nil {
		return "", fmt.Errorf("the current thread: %w", err)
	}
	if session.WorkDir != "" {
		return session.WorkDir, nil
	}
	return k.local.Home(), nil
}

// buildWebFetcher fetches under the configured outbound policy. The trusted
// addresses are reached even on a loopback or private address.
func buildWebFetcher(cfg *config.Config, trusted []string) (*webaccess.FetchService, webaccess.URLPolicy, error) {
	policy := webaccess.URLPolicy{AllowPrivateNetworks: cfg.WebAccess.AllowPrivateNetworks, Trusted: trusted}
	fetcher, err := webaccess.NewFetchService(webaccess.FetchConfig{
		UserAgent:        webaccess.UserAgent,
		Timeout:          webaccess.FetchTimeout,
		MaxResponseBytes: webaccess.MaxResponseBytes,
		Policy:           policy,
	})
	if err != nil {
		return nil, policy, fmt.Errorf("web fetcher: %w", err)
	}
	return fetcher, policy, nil
}
