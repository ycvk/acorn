package store

import (
	"context"
	"testing"

	"github.com/ycvk/acorn/core"
)

// An agent reports what its session cost so far, so a conversation costs
// what each of its sessions did last: a process that resumes none starts
// another session, however much its first turn costs, and so does a cost below
// the one before it. The context keeps the window its own model had.
func TestAThreadCostsEachOfItsSessionsOnce(t *testing.T) {
	s := openTestStore(t)
	ctx := context.Background()
	if _, err := s.CreateSessionInDir(ctx, "chat", "chat", "", "claude"); err != nil {
		t.Fatal(err)
	}
	sent, err := s.SendOwnerMessage(ctx, core.OwnerMessage{SessionID: "chat", Content: "Go", RunID: "run_1", ClientID: core.NewActionID()})
	if err != nil || sent.Started == nil {
		t.Fatalf("send = %+v, %v", sent, err)
	}
	record := func(kind string, payload any) {
		t.Helper()
		if _, err := s.AppendEvent(ctx, "run_1", kind, payload); err != nil {
			t.Fatal(err)
		}
	}
	for _, process := range []struct {
		resumed bool
		costs   []float64
	}{
		{false, []float64{0.25}},
		{true, []float64{0.75}},
		{true, []float64{0.125, 0.5}},
		{false, []float64{2, 2.25}},
	} {
		record(core.EventAgentProcessStarted, core.AgentProcessStart{PID: 1, Resumed: process.resumed})
		for _, cost := range process.costs {
			record(core.EventAgentUsage, core.AgentUsage{CostUSD: cost})
		}
	}
	record(core.EventAgentContext, core.AgentContext{Used: 10, Window: 200, Model: "small"})
	record(core.EventAgentContext, core.AgentContext{Used: 20, Window: 1000, Model: "large"})
	record(core.EventAgentContext, core.AgentContext{Used: 30, Model: "small"})
	used, err := s.ThreadAgentUsage(ctx, "chat")
	if err != nil || used.CostUSD != 3.5 || used.Context == nil || *used.Context != (core.AgentContext{Used: 30, Window: 200, Model: "small"}) {
		t.Fatalf("usage = %+v, context %+v, %v", used, used.Context, err)
	}
	record(core.EventAgentContext, core.AgentContext{Used: 40, Model: "new"})
	if used, err := s.ThreadAgentUsage(ctx, "chat"); err != nil || *used.Context != (core.AgentContext{Used: 40, Model: "new"}) {
		t.Fatalf("context of a model without a window = %+v, %v", used.Context, err)
	}
}
