package acorn

import (
	"context"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/ycvk/acorn/acorntest"
	"github.com/ycvk/acorn/api"
	"github.com/ycvk/acorn/core"
)

// The agent writes its plan with the first step and again as the step ends,
// then replies without another plan call: the run closes the step still
// running and the pending step marked as the reply's as it succeeds. The
// run's live events carry each plan without the calls that wrote it or the
// reply mark, and the reply keeps the closed plan and no plan steps.
func TestThePlanOfARunReachesTheApp(t *testing.T) {
	first := []map[string]any{{"label": "读 A", "status": "running"}, {"label": "读 B", "status": "pending"}, {"label": "写汇总", "status": "pending", "reply": true}}
	second := []map[string]any{{"label": "读 A", "status": "done", "note": "1/1"}, {"label": "读 B", "status": "running"}, {"label": "写汇总", "status": "pending", "reply": true}}
	provider := acorntest.NewRoutedModel(func(request map[string]any) string {
		switch calls := acorntest.ToolCalls(request); len(calls) {
		case 0:
			return acorntest.Call("plan_1", "plan", map[string]any{"steps": first})
		case 1:
			return acorntest.Call("plan_2", "plan", map[string]any{"steps": second})
		default:
			return acorntest.Answer("A 和 B 讲了三件事。")
		}
	})
	c := openKernel(t, serveModel(t, provider, ""), core.ApprovalRules{})
	defer closeKernel(t, c)
	ctx := context.Background()
	thread := newThread(t, c, "读文章", "")
	started := sendMessage(t, c, thread, "读一下 A 和 B 再汇总", sendStarted)
	waitRunStatusWithin(t, c, started.Run.ID, "completed", 30*time.Second)

	for _, request := range provider.Requests() {
		if tools := acorntest.Tools(request); !slices.Contains(tools, "plan") {
			t.Fatalf("the run's tools = %v", tools)
		}
	}
	detail, err := c.Services().Events.LoadRunEventsForDetail(ctx, started.Run.ID)
	if err != nil {
		t.Fatal(err)
	}
	var plans []string
	for _, event := range detail.Events {
		switch data := event.Data.(type) {
		case api.ToolCallData:
			if data.ToolName == core.PlanToolName {
				t.Fatalf("live event %s carries a plan call", event.Type)
			}
		case api.PlanData:
			plans = append(plans, fmt.Sprint(data.Steps))
		}
	}
	if want := []string{"[{读 A running } {读 B pending } {写汇总 pending }]", "[{读 A done 1/1} {读 B running } {写汇总 pending }]", "[{读 A done 1/1} {读 B done } {写汇总 done }]"}; !slices.Equal(plans, want) {
		t.Fatalf("live plans = %q, want %q", plans, want)
	}

	listed := listMessages(t, c, thread)
	if got := messageLines(listed); !slices.Equal(got, []string{"user:读一下 A 和 B 再汇总", "assistant:A 和 B 讲了三件事。"}) {
		t.Fatalf("messages = %v", got)
	}
	reply := listed.Items[1]
	wantPlan := []api.PlanStepData{{Label: "读 A", Status: "done", Note: "1/1"}, {Label: "读 B", Status: "done"}, {Label: "写汇总", Status: "done"}}
	if !slices.Equal(reply.Plan, wantPlan) || len(reply.Steps) != 0 {
		t.Fatalf("reply plan = %+v, steps = %+v", reply.Plan, reply.Steps)
	}
}
