package wire

import (
	"context"
	"fmt"
	"log/slog"
	"strings"

	"github.com/ycvk/acorn"
	"github.com/ycvk/acorn/internal/api"
	"github.com/ycvk/acorn/internal/core"
	"github.com/ycvk/acorn/internal/oak/agent"
	oakapi "github.com/ycvk/acorn/internal/oak/api"
	oakconfig "github.com/ycvk/acorn/internal/oak/config"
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
func openAgent(ctx context.Context, cfg *oakconfig.Config, kn *acorn.Kernel, db *oakstore.Store, options buildOptions) (*agentParts, acorn.Hooks, error) {
	if err := presence.SeedPersona(ctx, db, options.clock()); err != nil {
		return nil, acorn.Hooks{}, fmt.Errorf("default persona: %w", err)
	}
	ownerSettings, err := settings.NewService(db, db, options.clock)
	if err != nil {
		return nil, acorn.Hooks{}, err
	}
	notifier, notifyDisabled, err := buildNotifier(db, ownerSettings, options)
	if err != nil {
		return nil, acorn.Hooks{}, fmt.Errorf("notifications: %w", err)
	}
	notifyDeps := agent.NotifyToolDeps{Context: kn.Context(), Settings: ownerSettings, DisabledReason: notifyDisabled}
	if notifier != nil {
		notifyDeps.Notifier = notifier
	}
	vault, err := knowledge.NewVault(knowledge.VaultConfig{Store: db, Clock: options.clock})
	if err != nil {
		return nil, acorn.Hooks{}, fmt.Errorf("knowledge base: %w", err)
	}
	memoryEngine, err := buildMemory(ctx, cfg, db, ownerSettings, options.clock, false)
	if err != nil {
		return nil, acorn.Hooks{}, fmt.Errorf("memory: %w", err)
	}
	watchChecker, err := buildWatchChecker(cfg, db, kn.Fetcher(), kn.URLPolicy(), kn.Local(), options)
	if err != nil {
		return nil, acorn.Hooks{}, err
	}
	newsProcessor, err := buildNews(cfg, db, ownerSettings, kn.Fetcher(), options.clock)
	if err != nil {
		return nil, acorn.Hooks{}, fmt.Errorf("news: %w", err)
	}
	viewSources := views.Sources{Files: db, Links: webaccess.URLPolicy{AllowPrivateNetworks: cfg.WebAccess.AllowPrivateNetworks}}
	panels, err := views.NewFeeder(db, viewSources)
	if err != nil {
		return nil, acorn.Hooks{}, err
	}
	toolDeps := agent.ToolDeps{
		Presence: agent.PresenceToolDeps{
			Store:         db,
			Memory:        memoryEngine,
			ForgetBarrier: kn.ForgetBarrier(),
			Context:       kn.Context(),
			Clock:         options.clock,
			Settings:      ownerSettings,
		},
		Goals:  agent.GoalToolDeps{Store: db, Context: kn.Context(), Clock: options.clock},
		Notify: notifyDeps,
		Knowledge: agent.KnowledgeToolDeps{
			Vault:    &knowledge.MemoryView{Vault: vault, Store: db},
			Context:  kn.Context(),
			Settings: ownerSettings,
		},
		Watch: agent.WatchToolDeps{
			Store:    db,
			News:     db,
			Feeds:    kn.Fetcher(),
			RSSHub:   strings.TrimSpace(cfg.Watch.RSSHubBaseURL),
			Triggers: kn.Skills(),
			Checker:  watchChecker,
			Context:  kn.Context(),
			Clock:    options.clock,
			Settings: ownerSettings,
		},
		Views: agent.ViewToolDeps{
			Store:    db,
			Sources:  viewSources,
			Triggers: kn.Skills(),
			Context:  kn.Context(),
		},
	}
	followUp := agent.FollowUpToolDeps{Jobs: kn.Local(), WorkDir: kn.ThreadWorkDir, FollowUps: db, Context: kn.Context(), Settings: ownerSettings, Clock: options.clock}
	extension, err := agent.New(agent.Config{Store: db, Memory: memoryEngine, Work: kn.Local(), FollowUp: followUp, Clock: options.clock})
	if err != nil {
		return nil, acorn.Hooks{}, err
	}
	announce, err := pendingActionAnnouncement(db, notifier)
	if err != nil {
		return nil, acorn.Hooks{}, err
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
	hooks := acorn.Hooks{
		Sessions:      db,
		Sources:       db,
		Settings:      ownerSettings,
		Extension:     extension,
		RegisterTools: func(registry core.ToolRegistry) error { return agent.RegisterTools(registry, toolDeps) },
		ToolNames:     agent.ToolNames(),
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
		Ready:     cfg.ValidateExecutionReady,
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
