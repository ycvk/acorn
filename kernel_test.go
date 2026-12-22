package acorn

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"os"
	"testing"
	"time"

	"github.com/ycvk/acorn/acorntest"
	"github.com/ycvk/acorn/config"
	"github.com/ycvk/acorn/core"
	"github.com/ycvk/acorn/store"
)

// testSettings are the run settings of a kernel under test: UTC and the
// test's approval rules.
type testSettings struct{ rules core.ApprovalRules }

func (s testSettings) RunSettings(context.Context) (core.RunSettings, error) {
	return core.RunSettings{Location: time.UTC, Approval: s.rules}, nil
}

// testSummary is a thread summary with every section in order.
const testSummary = `## Goal
Finish the task.

## Constraints and preferences
None.

## Progress
### Done
Started.
### In progress
None.
### Blocked
None.

## Key decisions
None.

## Next steps
None.

## Critical context
None.`

func summarize(context.Context, string, string, int) (string, error) {
	return testSummary, nil
}

// storeForgetter forgets a deleted thread's sources on the kernel's store,
// on a request recorded as the owner's.
type storeForgetter struct{ db *store.Store }

func (f storeForgetter) ForgetThreadForOwner(ctx context.Context, threadID, title string) (core.MemoryForgotten, error) {
	sources, err := f.db.ThreadMemorySourceIDs(ctx, threadID)
	if err != nil || len(sources) == 0 {
		return core.MemoryForgotten{}, err
	}
	now := time.Now()
	body := "Delete conversation: " + title
	sum := sha256.Sum256([]byte(now.Format(time.RFC3339Nano) + "\x00" + body))
	id := "request:" + hex.EncodeToString(sum[:16])
	request, err := f.db.RegisterMemorySource(ctx, core.MemorySource{ID: id, Kind: core.MemoryRequestSource, ObjectID: id, Version: "1", Speaker: "owner", Body: body, RecordedAt: now})
	if err != nil {
		return core.MemoryForgotten{}, err
	}
	var forgotten core.MemoryForgotten
	if err := f.db.Transaction(ctx, func(tx *sql.Tx) error {
		var err error
		forgotten, err = f.db.ExcludeSources(ctx, tx, store.SourceExclusion{RequestSourceID: request.ID, Reason: "owner deleted the conversation", Now: now, SourceIDs: sources})
		return err
	}); err != nil {
		return core.MemoryForgotten{}, err
	}
	if forgotten.Exclusion, err = f.db.MemoryExclusions(ctx); err != nil {
		return core.MemoryForgotten{}, err
	}
	return forgotten, nil
}

// TestMain lets the test binary play the scripted ACP agent and Claude Code
// the tests start.
func TestMain(m *testing.M) {
	acorntest.ServeAgentIfAsked()
	os.Exit(m.Run())
}

func loadConfig(t *testing.T, path string) *config.Config {
	t.Helper()
	cfg, err := config.Load(path)
	if err != nil {
		t.Fatalf("load config: %v", err)
	}
	return cfg
}

// openKernel opens and starts a kernel on the store in cfg's storage
// directory, with the test's settings, summaries and forgetting.
func openKernel(t *testing.T, cfg *config.Config, rules core.ApprovalRules) *Kernel {
	t.Helper()
	return openKernelWithMCP(t, cfg, rules, nil)
}

func openKernelWithMCP(t *testing.T, cfg *config.Config, rules core.ApprovalRules, agentMCP core.AgentMCPProvider) *Kernel {
	t.Helper()
	return openKernelWithAgentHooks(t, cfg, rules, agentMCP, nil)
}

func openKernelWithAgentHooks(t *testing.T, cfg *config.Config, rules core.ApprovalRules, agentMCP core.AgentMCPProvider, agentSettings core.AgentSettingsProvider) *Kernel {
	t.Helper()
	return openKernelWithHooks(t, cfg, rules, Hooks{AgentMCP: agentMCP, AgentSettings: agentSettings})
}

// openKernelWithHooks opens and starts a kernel as openKernel does, with
// the agent hooks of hooks.
func openKernelWithHooks(t *testing.T, cfg *config.Config, rules core.ApprovalRules, hooks Hooks) *Kernel {
	t.Helper()
	db, err := store.Open(cfg.Runtime.StorageDir)
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	k, err := Open(context.Background(), cfg, db, Options{})
	if err != nil {
		_ = db.Close()
		t.Fatalf("open kernel: %v", err)
	}
	hooks.Sessions, hooks.Sources, hooks.Settings, hooks.Summarize, hooks.Forgetter = db, db, testSettings{rules}, summarize, storeForgetter{db}
	if err := k.Start(hooks); err != nil {
		_ = errors.Join(k.Close(), db.Close())
		t.Fatalf("start kernel: %v", err)
	}
	return k
}

// closeKernel closes the kernel, then its store.
func closeKernel(t *testing.T, k *Kernel) {
	t.Helper()
	if err := errors.Join(k.Close(), k.store.Close()); err != nil {
		t.Fatalf("close kernel: %v", err)
	}
}
