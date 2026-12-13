package acorn

import (
	"context"
	"errors"
	"slices"
	"testing"

	"github.com/ycvk/acorn/acorntest"
	"github.com/ycvk/acorn/api"
	"github.com/ycvk/acorn/core"
)

// A thread is opened with one of the configured agents or with none, and
// keeps it; an agent the config does not name is refused.
func TestThreadKeepsTheAgentItWasOpenedWith(t *testing.T) {
	cfg := serveModel(t, acorntest.NewModel(), "agents:\n  - name: grok\n    command: [grok, agent, stdio]\n")
	k := openKernel(t, cfg, core.ApprovalRules{})
	defer closeKernel(t, k)
	ctx := context.Background()
	threads := k.Services().Threads

	opened, err := threads.CreateThread(ctx, "by grok", t.TempDir(), "grok")
	if err != nil {
		t.Fatal(err)
	}
	if opened.Agent != "grok" {
		t.Fatalf("opened with agent %q", opened.Agent)
	}
	loaded, err := threads.GetThread(ctx, opened.ID)
	if err != nil {
		t.Fatal(err)
	}
	if loaded.Agent != "grok" {
		t.Fatalf("loaded with agent %q", loaded.Agent)
	}
	kernel, err := threads.CreateThread(ctx, "by the kernel", "", "")
	if err != nil {
		t.Fatal(err)
	}
	if kernel.Agent != "" {
		t.Fatalf("a thread opened without an agent has %q", kernel.Agent)
	}
	if _, err := threads.CreateThread(ctx, "by claude", "", "claude"); !errors.Is(err, core.ErrUnknownAgent) {
		t.Fatalf("a thread opened with an agent the config does not name: %v", err)
	}
	if agents := k.Services().Capabilities.Snapshot(ctx, api.CapabilitySnapshotOptions{}).Agents; !slices.Equal(agents, []string{"grok"}) {
		t.Fatalf("capabilities list agents %v", agents)
	}
}
