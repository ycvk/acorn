package wire

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"path/filepath"
	"strings"
	"time"

	"github.com/ycvk/acorn/internal/api"
	"github.com/ycvk/acorn/internal/core"
	"github.com/ycvk/acorn/internal/local"
	oakapi "github.com/ycvk/acorn/internal/oak/api"
	oakconfig "github.com/ycvk/acorn/internal/oak/config"
	"github.com/ycvk/acorn/internal/oak/domain"
	"github.com/ycvk/acorn/internal/oak/knowledge"
	"github.com/ycvk/acorn/internal/oak/memory"
	"github.com/ycvk/acorn/internal/oak/news"
	"github.com/ycvk/acorn/internal/oak/notify"
	"github.com/ycvk/acorn/internal/oak/settings"
	oakstore "github.com/ycvk/acorn/internal/oak/store"
	"github.com/ycvk/acorn/internal/oak/wake"
	"github.com/ycvk/acorn/internal/runtime"
	"github.com/ycvk/acorn/internal/skills"
)

type Container struct {
	memory        *memory.Engine
	news          *news.Processor
	clock         func() time.Time
	cfg           *oakconfig.Config
	store         *oakstore.Store
	runnerFactory *runtime.RunnerFactory
	runController *runtime.RunController
	runResume     *api.RunResumeService
	skills        *api.SkillService
	skillLibrary  *skills.Library
	packageStatus *skills.Status
	threads       *api.ThreadService
	runs          *api.RunService
	events        *api.EventService
	pendingAction *api.PendingActionService
	capabilities  *api.CapabilitiesService
	inbox         *api.InboxService
	vault         *knowledge.Vault
	knowledge     *oakapi.KnowledgeService
	memories      *oakapi.MemoryService
	portrait      *oakapi.PortraitService
	persona       *oakapi.PersonaService
	owner         *oakapi.OwnerService
	views         *oakapi.ViewService
	stories       *oakapi.StoryService
	coding        *oakapi.CodingService
	settings      *settings.Service
	now           *oakapi.NowService
	wake          *wake.Scheduler
	local         *local.Host
	// closeLocal stops the host's jobs and servers and closes their log.
	closeLocal func() error
}

// buildOptions are the process-level dependencies of a container.
type buildOptions struct {
	// clock drives presence, commitments and notifications.
	clock func() time.Time
	// pusher shows notifications to the owner; without one the sender is
	// off and notify_owner is disabled.
	pusher notify.Pusher
	// githubAPI, when set, replaces the GitHub API base URL for watches.
	githubAPI string
}

// Options are what the app opening a container gives it.
type Options struct {
	// Pusher shows notifications to the owner; without one, notifications
	// are off and notify_owner is not offered.
	Pusher notify.Pusher
}

func NewContainer(ctx context.Context, cfg *oakconfig.Config, opts Options) (*Container, error) {
	if cfg == nil {
		return nil, errors.New("config is required")
	}
	return buildContainer(ctx, cfg, buildOptions{clock: time.Now, pusher: opts.Pusher})
}

func (c *Container) Config() *oakconfig.Config {
	return c.cfg
}

// ContinueRuns resumes every interrupted run whose pending actions are all
// decided, then starts a run in every thread whose owner messages wait with
// none of its runs going.
func (c *Container) ContinueRuns(ctx context.Context) error {
	return errors.Join(c.runResume.ResumeReadyRuns(ctx), c.runs.StartQueuedRuns(ctx))
}

func (c *Container) Skills() *api.SkillService {
	return c.skills
}

// PackageStatus reads how the packages of the skills in use run.
func (c *Container) PackageStatus() *skills.Status {
	return c.packageStatus
}

func (c *Container) Persona() *oakapi.PersonaService {
	return c.persona
}

// Owner lets the owner read and set what Acorn calls them.
func (c *Container) Owner() *oakapi.OwnerService {
	return c.owner
}

// Settings reads and saves the owner's schedule, budgets and approval rules.
func (c *Container) Settings() *settings.Service {
	return c.settings
}

func (c *Container) Capabilities() *api.CapabilitiesService {
	return c.capabilities
}

// Services is the set of services this container assembled.
func (c *Container) Services() oakapi.Services {
	return oakapi.Services{
		Services: api.Services{
			Threads:       c.threads,
			Runs:          c.runs,
			Events:        c.events,
			PendingAction: c.pendingAction,
			Skills:        c.skills,
			Capabilities:  c.capabilities,
			Inbox:         c.inbox,
		},
		Coding:    c.coding,
		Views:     c.views,
		Stories:   c.stories,
		Knowledge: c.knowledge,
		Memories:  c.memories,
		Portrait:  c.portrait,
		Persona:   c.persona,
		Owner:     c.owner,
		Settings:  c.settings,
		Now:       c.now,
	}
}

// KnowledgeStatus reports the knowledge base for acorn doctor.
func (c *Container) KnowledgeStatus(ctx context.Context) (knowledge.Status, error) {
	return c.vault.Status(ctx)
}

// Watches lists the watches for acorn doctor.
func (c *Container) Watches(ctx context.Context) ([]domain.Watch, error) {
	return c.store.ListWatches(ctx)
}

// WakeScheduler keeps commitments; serve runs it.
func (c *Container) WakeScheduler() *wake.Scheduler {
	return c.wake
}

// worktreesDirName is the directory under storage_dir where coding threads
// get their worktrees.
const worktreesDirName = "worktrees"

// wakeInterval is how often the wake scheduler looks for due commitments.
const wakeInterval = 30 * time.Second

// runStopTimeout bounds how long Close waits for the runs it cancels to
// record their end before the store closes. A run still going then is failed
// by the next start.
const runStopTimeout = 10 * time.Second

// Close stops the runs this container executes, then closes the runner
// factory, the host that runs commands and the store.
func (c *Container) Close() error {
	var errs []error
	stopCtx, cancel := context.WithTimeout(context.Background(), runStopTimeout)
	if err := c.runController.Stop(stopCtx); err != nil {
		errs = append(errs, err)
	}
	cancel()
	if err := c.runnerFactory.Close(); err != nil {
		errs = append(errs, err)
	}
	if err := c.closeLocal(); err != nil {
		errs = append(errs, err)
	}
	if err := c.store.Close(); err != nil {
		errs = append(errs, err)
	}
	return errors.Join(errs...)
}

func buildContainer(ctx context.Context, cfg *oakconfig.Config, options buildOptions) (_ *Container, err error) {
	runtime.RegisterTypes()

	db, err := oakstore.Open(cfg.Runtime.StorageDir)
	if err != nil {
		return nil, err
	}

	committed := false
	defer func() {
		if !committed {
			_ = db.Close()
		}
	}()

	abandoned, err := db.FailAbandonedRuns(ctx, core.AbandonedRunError)
	if err != nil {
		return nil, err
	}
	if len(abandoned) > 0 {
		slog.Warn("failed runs whose Acorn process stopped before they ended", "runs", abandoned)
	}

	var trusted []string
	if base := strings.TrimSpace(cfg.Watch.RSSHubBaseURL); base != "" {
		trusted = []string{base}
	}
	kn, err := openKernel(ctx, &cfg.Config, db.Store, options.clock, trusted)
	if err != nil {
		return nil, err
	}
	defer func() {
		if err != nil {
			err = errors.Join(err, kn.closeLocal())
		}
	}()
	parts, hooks, err := openAgent(ctx, cfg, kn, db, options)
	if err != nil {
		return nil, err
	}
	if err = kn.start(&cfg.Config, hooks); err != nil {
		return nil, err
	}
	container, err := assembleContainer(cfg, kn, parts, options.clock)
	if err != nil {
		return nil, err
	}

	committed = true
	return container, nil
}

// assembleContainer builds the agent's services and scheduler on the
// kernel's services.
func assembleContainer(cfg *oakconfig.Config, kn *kernel, parts *agentParts, clock func() time.Time) (*Container, error) {
	db := parts.store
	container := &Container{
		cfg:           cfg,
		clock:         clock,
		store:         db,
		settings:      parts.settings,
		memory:        parts.memory,
		news:          parts.news,
		vault:         parts.vault,
		runnerFactory: kn.runnerFactory,
		runController: kn.runController,
		runResume:     kn.runResume,
		skills:        kn.skillService,
		skillLibrary:  kn.skills,
		packageStatus: kn.packageStatus,
		threads:       kn.threads,
		runs:          kn.runs,
		events:        kn.events,
		pendingAction: kn.pendingAction,
		capabilities:  kn.capabilities,
		inbox:         kn.inbox,
		local:         kn.local,
		closeLocal:    kn.closeLocal,
	}
	var err error
	if container.views, err = oakapi.NewViewService(kn.threads, kn.runs, db); err != nil {
		return nil, err
	}
	if container.stories, err = oakapi.NewStoryService(kn.runs, db); err != nil {
		return nil, err
	}
	if container.coding, err = oakapi.NewCodingService(kn.threads, db, filepath.Join(cfg.Runtime.StorageDir, worktreesDirName), clock); err != nil {
		return nil, err
	}
	if container.knowledge, err = oakapi.NewKnowledgeService(parts.vault, parts.memory, kn.forgetBarrier); err != nil {
		return nil, err
	}
	if container.memories, err = oakapi.NewMemoryService(db, parts.memory); err != nil {
		return nil, err
	}
	if container.portrait, err = oakapi.NewPortraitService(db, clock); err != nil {
		return nil, err
	}
	if container.persona, err = oakapi.NewPersonaService(db, clock); err != nil {
		return nil, err
	}
	if container.owner, err = oakapi.NewOwnerService(db, clock); err != nil {
		return nil, err
	}
	if container.now, err = oakapi.NewNowService(db, clock); err != nil {
		return nil, err
	}
	container.wake, err = wake.NewScheduler(wake.Config{
		Routines:    db,
		Store:       db,
		Commitments: db,
		Memory:      db,
		Skills:      db,
		Knowledge:   &knowledge.MemoryView{Vault: parts.vault, Store: db},
		RunRecords:  db,
		Events:      db,
		Runs:        &wakeRunStarter{runs: kn.runs, stories: container.stories, store: db},
		Watches:     db,
		Checker:     parts.watchChecker,
		News:        db,
		Sorter:      parts.news,
		Stories:     db,
		Triggers:    db,
		FollowUps:   db,
		Goals:       db,
		Workstation: kn.local,
		Clock:       clock,
		Settings:    parts.settings,
		Backups:     backupStatus(cfg),
		Interval:    wakeInterval,
	})
	if err != nil {
		return nil, err
	}
	if parts.notifier != nil {
		container.wake = container.wake.WithNotifications(parts.notifier)
	}
	container.wake = container.wake.WithTriggers(kn.triggers, parts.panels)
	return container, nil
}

// wakeRunStarter starts the scheduler's runs through the run service.
type wakeRunStarter struct {
	runs    *api.RunService
	stories *oakapi.StoryService
	store   core.SessionStore
}

// scheduledRun is the run the scheduler wakes.
func scheduledRun(wake domain.ScheduledWake) api.ScheduledRun {
	return api.ScheduledRun{Reason: wake.Reason, SourceIDs: wake.SourceIDs, Autonomous: wake.Autonomous, Standalone: wake.Standalone, Prepare: wake.Prepare}
}

// remindersThreadTitle names the thread that receives wakes whose original
// conversation was deleted.
const remindersThreadTitle = "Reminders"

func (w *wakeRunStarter) StartWakeRun(ctx context.Context, threadID, input string, wake domain.ScheduledWake) (string, error) {
	_, err := w.store.LoadSession(ctx, threadID)
	if errors.Is(err, core.ErrSessionNotFound) {
		threadID = core.NewSessionID()
		if _, err := w.store.CreateSession(ctx, threadID, remindersThreadTitle); err != nil {
			return "", fmt.Errorf("create reminders thread: %w", err)
		}
	} else if err != nil {
		return "", err
	}
	run, err := w.runs.CreateScheduledRun(ctx, threadID, input, scheduledRun(wake))
	if err != nil {
		return "", err
	}
	return run.ID, nil
}

func (w *wakeRunStarter) StartRoutineRun(ctx context.Context, threadID, title, input string, wake domain.ScheduledWake) (string, string, error) {
	if threadID != "" {
		if _, err := w.store.LoadSession(ctx, threadID); errors.Is(err, core.ErrSessionNotFound) {
			threadID = ""
		} else if err != nil {
			return "", "", err
		}
	}
	if threadID == "" {
		threadID = core.NewSessionID()
		if _, err := w.store.CreateSession(ctx, threadID, title); err != nil {
			return "", "", fmt.Errorf("create routine thread: %w", err)
		}
	}
	run, err := w.runs.CreateScheduledRun(ctx, threadID, input, scheduledRun(wake))
	if err != nil {
		return "", "", err
	}
	return threadID, run.ID, nil
}

func (w *wakeRunStarter) StartThreadRun(ctx context.Context, threadID, input string, wake domain.ScheduledWake) (string, error) {
	run, err := w.runs.CreateScheduledRun(ctx, threadID, input, scheduledRun(wake))
	if err != nil {
		return "", err
	}
	return run.ID, nil
}

func (w *wakeRunStarter) StartStoryPiece(ctx context.Context, storyID int64, day string) (string, error) {
	run, err := w.stories.StartStoryPiece(ctx, storyID, day)
	if err != nil {
		return "", err
	}
	return run.ID, nil
}

// RunOnceResult is the terminal outcome of an owner-local smoke run.
type RunOnceResult struct {
	RunID  string
	Status string
	Output string
	Error  string
}

// RunOnce executes a single owner-local run synchronously and returns its
// terminal result. It is an operator smoke probe: it drives the exact runtime
// execution path (Executor -> RunnerFactory -> ChatModelAgent),
// so any readiness gap (unconfigured embedding,
// prepare failure) surfaces here as a real error or failed result instead of
// staying hidden until the first remote-client message.
//
// The run starts a new thread, or continues threadID when it is set, with
// input as the owner's next message there.
func (c *Container) RunOnce(ctx context.Context, threadID, input string) (*RunOnceResult, error) {
	trimmed := strings.TrimSpace(input)
	if trimmed == "" {
		return nil, errors.New("run input is required")
	}
	exec, err := runtime.NewExecutorWithRunRuntimeAndController(c.store, c.runnerFactory, c.runController)
	if err != nil {
		return nil, err
	}
	req := core.ExecuteRequest{SessionID: threadID, Input: trimmed}
	if threadID != "" {
		turn, err := c.store.NextSessionMessageTurnIndex(ctx, threadID)
		if err != nil {
			return nil, err
		}
		message, err := c.store.AppendSessionMessage(ctx, threadID, turn, core.MessageRoleUser, trimmed, "")
		if err != nil {
			return nil, err
		}
		req.TurnIndex, req.BoundMessageID = message.TurnIndex, message.ID
	}
	result, err := exec.ExecuteMessages(ctx, req, nil)
	if err != nil {
		return nil, err
	}
	return &RunOnceResult{
		RunID:  result.RunID,
		Status: string(result.Status),
		Output: result.Output,
		Error:  result.Error,
	}, nil
}
