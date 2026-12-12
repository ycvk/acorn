package wire

import (
	"context"
	"fmt"
	"log/slog"
	"strings"

	"github.com/ycvk/acorn/internal/api"
	"github.com/ycvk/acorn/internal/config"
	"github.com/ycvk/acorn/internal/core"
	"github.com/ycvk/acorn/internal/oak/agent"
	oakapi "github.com/ycvk/acorn/internal/oak/api"
	"github.com/ycvk/acorn/internal/oak/domain"
	"github.com/ycvk/acorn/internal/oak/knowledge"
	"github.com/ycvk/acorn/internal/oak/memory"
	"github.com/ycvk/acorn/internal/oak/news"
	"github.com/ycvk/acorn/internal/oak/notify"
	"github.com/ycvk/acorn/internal/oak/presence"
	"github.com/ycvk/acorn/internal/oak/settings"
	oakstore "github.com/ycvk/acorn/internal/oak/store"
	"github.com/ycvk/acorn/internal/oak/views"
	"github.com/ycvk/acorn/internal/oak/watch"
	"github.com/ycvk/acorn/internal/runtime"
	"github.com/ycvk/acorn/internal/webaccess"
)

// agentParts is the personal agent's part of a container.
type agentParts struct {
	store    *oakstore.Store
	settings *settings.Service
	memory   *memory.Engine
	// notifier is nil without a notification outlet.
	notifier     *notify.Sender
	vault        *knowledge.Vault
	watchChecker *watch.Checker
	news         *news.Processor
	panels       *views.Feeder
}

// buildNotifier returns the notification sender, or nil and the reason
// notifications are off.
func buildNotifier(db *oakstore.Store, owner domain.SettingsReader, options buildOptions) (*notify.Sender, string, error) {
	if options.pusher == nil {
		return nil, "no notification outlet", nil
	}
	sender, err := notify.NewSender(notify.SenderConfig{Store: db, Actions: db, Pusher: options.pusher, Clock: options.clock, Settings: owner})
	return sender, "", err
}

// openAgent builds the personal agent on the kernel's shared parts and
// returns what it adds to the kernel's runs and services.
func openAgent(ctx context.Context, cfg *config.Config, kn *kernel, db *oakstore.Store, options buildOptions) (*agentParts, kernelHooks, error) {
	if err := presence.SeedPersona(ctx, db, options.clock()); err != nil {
		return nil, kernelHooks{}, fmt.Errorf("default persona: %w", err)
	}
	ownerSettings, err := settings.NewService(db, db, options.clock)
	if err != nil {
		return nil, kernelHooks{}, err
	}
	notifier, notifyDisabled, err := buildNotifier(db, ownerSettings, options)
	if err != nil {
		return nil, kernelHooks{}, fmt.Errorf("notifications: %w", err)
	}
	notifyDeps := agent.NotifyToolDeps{Context: kn.bridge, Settings: ownerSettings, DisabledReason: notifyDisabled}
	if notifier != nil {
		notifyDeps.Notifier = notifier
	}
	vault, err := knowledge.NewVault(knowledge.VaultConfig{Store: db, Clock: options.clock})
	if err != nil {
		return nil, kernelHooks{}, fmt.Errorf("knowledge base: %w", err)
	}
	memoryEngine, err := buildMemory(ctx, cfg, db, ownerSettings, options.clock, false)
	if err != nil {
		return nil, kernelHooks{}, fmt.Errorf("memory: %w", err)
	}
	watchChecker, err := buildWatchChecker(cfg, db, kn.fetcher, kn.policy, kn.workstation, options)
	if err != nil {
		return nil, kernelHooks{}, err
	}
	newsProcessor, err := buildNews(cfg, db, ownerSettings, kn.fetcher, options.clock)
	if err != nil {
		return nil, kernelHooks{}, fmt.Errorf("news: %w", err)
	}
	viewSources := views.Sources{Files: db, Links: webaccess.URLPolicy{AllowPrivateNetworks: cfg.WebAccess.AllowPrivateNetworks}}
	panels, err := views.NewFeeder(db, viewSources)
	if err != nil {
		return nil, kernelHooks{}, err
	}
	toolDeps := agent.ToolDeps{
		Presence: agent.PresenceToolDeps{
			Store:         db,
			Memory:        memoryEngine,
			ForgetBarrier: kn.forgetBarrier,
			Context:       kn.bridge,
			Clock:         options.clock,
			Settings:      ownerSettings,
		},
		Goals:  agent.GoalToolDeps{Store: db, Context: kn.bridge, Clock: options.clock},
		Notify: notifyDeps,
		Knowledge: agent.KnowledgeToolDeps{
			Vault:    &knowledge.MemoryView{Vault: vault, Store: db},
			Context:  kn.bridge,
			Settings: ownerSettings,
		},
		Watch: agent.WatchToolDeps{
			Store:    db,
			News:     db,
			Feeds:    kn.fetcher,
			RSSHub:   strings.TrimSpace(cfg.Watch.RSSHubBaseURL),
			Triggers: kn.skills,
			Checker:  watchChecker,
			Context:  kn.bridge,
			Clock:    options.clock,
			Settings: ownerSettings,
		},
		Views: agent.ViewToolDeps{
			Store:    db,
			Sources:  viewSources,
			Triggers: kn.skills,
			Context:  kn.bridge,
		},
	}
	var work agent.WorkHost
	followUp := agent.FollowUpToolDeps{FollowUps: db, Context: kn.bridge, Settings: ownerSettings, Clock: options.clock, DisabledReason: noWorkstation}
	if kn.workstation != nil {
		work, followUp.Jobs = kn.workstation, kn.workstation
	}
	extension, err := agent.New(agent.Config{Store: db, Memory: memoryEngine, Work: work, FollowUp: followUp, Clock: options.clock})
	if err != nil {
		return nil, kernelHooks{}, err
	}
	announce, err := pendingActionAnnouncement(db, notifier)
	if err != nil {
		return nil, kernelHooks{}, err
	}
	parts := &agentParts{
		store:        db,
		settings:     ownerSettings,
		memory:       memoryEngine,
		notifier:     notifier,
		vault:        vault,
		watchChecker: watchChecker,
		news:         newsProcessor,
		panels:       panels,
	}
	hooks := kernelHooks{
		Sessions:      db,
		Sources:       db,
		Settings:      ownerSettings,
		Extension:     extension,
		RegisterTools: func(registry core.ToolRegistry) error { return agent.RegisterTools(registry, toolDeps) },
		ToolNames:     agent.ToolNames(kn.workstation != nil),
		ToolDetails: map[string]api.ToolDetail{
			"news_source": func(ctx context.Context, args string) (string, error) {
				return agent.NewsSourceApproval(ctx, db, args)
			},
			"news_sections": func(ctx context.Context, args string) (string, error) {
				return agent.NewsSectionsApproval(ctx, db, args)
			},
		},
		Summarize: memoryEngine.SummarizeThread,
		Forgetter: memoryEngine,
		AfterRun:  announce,
		Events:    oakapi.Events{},
	}
	return parts, hooks, nil
}

// pendingActionAnnouncement returns the hook run after every execution: a run
// that stopped to wait on the owner pushes its pending actions. Without push
// it does nothing. A failed push leaves the action in the app's inbox and is
// logged; it does not fail the run.
func pendingActionAnnouncement(db *oakstore.Store, notifier *notify.Sender) (func(context.Context, *runtime.Result), error) {
	if notifier == nil {
		return func(context.Context, *runtime.Result) {}, nil
	}
	announcer, err := notify.NewPendingActionAnnouncer(db, notifier)
	if err != nil {
		return nil, err
	}
	return func(ctx context.Context, result *runtime.Result) {
		if result == nil || result.Status != core.RunStatusInterrupted {
			return
		}
		if err := announcer.AnnounceRun(context.WithoutCancel(ctx), result.RunID); err != nil {
			slog.Error("push pending actions", "run_id", result.RunID, "error", err)
		}
	}, nil
}
