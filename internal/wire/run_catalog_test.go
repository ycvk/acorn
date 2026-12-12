package wire

import (
	"context"
	"testing"

	"github.com/ycvk/acorn/internal/api"
	"github.com/ycvk/acorn/internal/oak/agent"
	"github.com/ycvk/acorn/internal/tools"
)

// TestCapabilitySnapshotListsEveryNativeTool guards acorn doctor: registry
// tools and per-run toolset tools must both appear in the capability snapshot,
// each exactly once.
func TestCapabilitySnapshotListsEveryNativeTool(t *testing.T) {
	cfg := writeApprovalTestConfig(t, "http://127.0.0.1:1")
	ctx := context.Background()
	c, err := NewContainer(ctx, cfg, Options{})
	if err != nil {
		t.Fatalf("container: %v", err)
	}
	defer func() { _ = c.Close() }()
	snapshot := c.Capabilities().Snapshot(ctx, api.CapabilitySnapshotOptions{})
	if snapshot.ToolCatalogError != "" {
		t.Fatalf("tool catalog error: %s", snapshot.ToolCatalogError)
	}
	seen := map[string]int{}
	for _, item := range snapshot.Tools {
		seen[item.Name]++
	}
	want := agent.ToolNames()
	for _, spec := range tools.ConfiguredLocalSpecs() {
		want = append(want, spec.Name)
	}
	for _, name := range want {
		if seen[name] != 1 {
			t.Errorf("tool %s appears %d times in the capability snapshot, want 1", name, seen[name])
		}
	}
}
