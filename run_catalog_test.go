package acorn

import (
	"context"
	"testing"

	"github.com/ycvk/acorn/acorntest"
	"github.com/ycvk/acorn/internal/core"
	"github.com/ycvk/acorn/internal/runtime"
)

// TestRunCatalogContainsEveryBuiltinTool guards against registry factories
// that silently drop a built-in tool when the kernel forgets to inject a
// dependency it needs.
func TestRunCatalogContainsEveryBuiltinTool(t *testing.T) {
	k := openKernel(t, loadConfig(t, acorntest.WriteConfig(t, "http://127.0.0.1:1", "")), core.ApprovalRules{})
	defer closeKernel(t, k)
	ctx := context.Background()
	thread, err := k.Services().Threads.CreateThread(ctx, "catalog", "")
	if err != nil {
		t.Fatalf("create thread: %v", err)
	}
	if err := k.store.CreateRun(ctx, core.RunCreateParams{RunID: "run_catalog", SessionID: thread.ID, Input: "probe"}); err != nil {
		t.Fatalf("create run: %v", err)
	}
	if _, err := k.store.AppendSessionMessage(ctx, thread.ID, 1, "user", "probe", "run_catalog"); err != nil {
		t.Fatal(err)
	}
	exec, err := k.Executor()
	if err != nil {
		t.Fatal(err)
	}
	active, err := k.runnerFactory.New(ctx, runtime.RunnerBuildRequest{SessionID: thread.ID, RunID: "run_catalog", SubRuns: exec})
	if err != nil {
		t.Fatalf("build runner: %v", err)
	}
	present := map[string]bool{}
	for _, spec := range active.ToolCatalog.EnabledSpecs() {
		present[spec.Name] = true
	}
	for _, name := range []string{"ask_operator", "delegate"} {
		if !present[name] {
			t.Errorf("built-in tool %s is missing from the run catalog", name)
		}
	}
}
