package ui

import (
	"context"
	"fmt"
	"slices"
	"strings"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"github.com/egoist/mygo/ui/markdown"

	"github.com/ycvk/acorn/internal/api"
	"github.com/ycvk/acorn/internal/core"
)

var (
	markdownOptions markdown.Options
	ownerBubble     = s.Of(s.Padding(8, 12), s.Background(s.Palette.Surface), s.Radius(10), s.MaxWidth(640))
	card            = s.Of(s.Width(s.Fill), s.Padding(12), s.Gap(8), s.Background(s.Palette.Surface), s.Radius(8))
	small           = s.Of(s.FontSize(12), s.TextColor(s.Palette.TextMuted))
)

// conversationPane shows a thread: its rows, what waits for the owner, the
// messages that wait for its run, where its run stands and the composer.
func conversationPane(m *model, st *threadState) {
	ui.Column().Style(fill).Children(func() {
		ui.Show(func() bool { return st.failure.Get() != "" }, func() {
			ui.Text(st.failure).Style(muted, danger)
		})
		keys := ui.NewMemoFunc(func() []string {
			rows := st.conversation.Get().Rows
			keys := make([]string, 0, len(rows))
			for _, row := range rows {
				keys = append(keys, row.Key)
			}
			return keys
		}, slices.Equal)
		ui.List(keys, func(key string) string { return key }, func(key string, _ ui.ListRow) {
			rowView(st, key)
		}).FollowEnd().RowStyle(s.Padding(6, 16)).Style(s.Width(s.Fill), s.Grow(1))
		ui.Column().Style(s.Width(s.Fill), s.Padding(8, 16), s.Gap(8)).Children(func() {
			ui.For(st.pending, func(a api.PendingActionSummary) string { return a.ActionID }, func(a api.PendingActionSummary) {
				actionCard(m, st, a)
			})
			ui.For(st.queued, func(q api.QueuedMessage) string { return q.ID }, func(q api.QueuedMessage) {
				ui.Text("排队中：" + q.Text).Style(small)
			})
			statusRow(m, st)
			composer(m, st)
		})
	})
}

// findRow is the row with key, or none when it went.
func findRow(rows []Row, key string) Row {
	for _, row := range rows {
		if row.Key == key {
			return row
		}
	}
	return Row{}
}

// rowView shows one row, following it as its run changes it.
func rowView(st *threadState, key string) {
	row := func() Row { return findRow(st.conversation.Get().Rows, key) }
	switch findRow(st.conversation.Peek().Rows, key).Kind {
	case RowOwner:
		ui.Row().Style(s.Width(s.Fill), s.Justify(s.End)).Children(func() {
			ui.Text(func() string { return row().Text }).Style(ownerBubble)
		})
	case RowReply:
		markdown.Stream(func() string { return row().Text }, func() bool { return !row().Streaming }, &markdownOptions)
	case RowSteps:
		ui.Column().Style(s.Gap(2)).Children(func() {
			ui.Text(func() string { return fmt.Sprintf("%d 个步骤", len(row().Steps)) }).Style(small)
			ui.For(func() []Step { return row().Steps }, func(step Step) string { return step.CallID }, func(step Step) {
				ui.Text(stepLine(step)).Style(stepStyle(step))
			})
		})
	case RowPlan:
		ui.Column().Style(s.Gap(2)).Children(func() {
			ui.Text("计划").Style(small)
			ui.For(func() []api.PlanStepData { return row().Plan }, func(step api.PlanStepData) string { return step.Label }, func(step api.PlanStepData) {
				ui.Text(planLine(step))
			})
		})
	case RowSubRun:
		ui.Text(func() string { return subRunLine(row().SubRun) })
	case RowWake, RowNote:
		ui.Text(func() string { return row().Text }).Style(small)
	}
}

func stepLine(step Step) string {
	mark := map[string]string{api.ToolStepRunning: "…", api.ToolStepSucceeded: "✓", api.ToolStepFailed: "✗"}[step.Outcome]
	line := strings.TrimSpace(mark + " " + step.Tool + " " + step.Summary)
	if step.Error != "" {
		line += "：" + step.Error
	}
	return line
}

func stepStyle(step Step) s.Attr {
	if step.Outcome == api.ToolStepFailed {
		return danger
	}
	return s.TextColor(s.Palette.Text)
}

func planLine(step api.PlanStepData) string {
	mark := map[string]string{"done": "☑", "running": "▸", "failed": "☒"}[step.Status]
	if mark == "" {
		mark = "☐"
	}
	line := mark + " " + step.Label
	if step.Note != "" {
		line += "（" + step.Note + "）"
	}
	return line
}

func subRunLine(sub api.SubRunData) string {
	state := map[string]string{
		core.SubRunStateRunning: "在做", core.SubRunStateReported: "交回了", core.SubRunStateFailed: "失败", core.SubRunStateAccepted: "收下了",
	}[sub.State]
	line := fmt.Sprintf("子任务 %d：%s（%s）", sub.Task, sub.Objective, state)
	switch {
	case sub.Error != "":
		line += "\n" + sub.Error
	case sub.Summary != "":
		line += "\n" + sub.Summary
	}
	return line
}

// statusRow says where the thread's run stands, with a button stopping a
// run at work.
func statusRow(m *model, st *threadState) {
	state := func() RunState { return st.conversation.Get().State }
	ui.Row().Style(s.Gap(8), s.Align(s.Center)).Children(func() {
		ui.Show(func() bool { return state() == RunRunning }, func() {
			ui.Spinner()
			ui.Text("在跑")
			ui.Button("停止").OnClick(func() { m.stop(st) })
		})
		ui.Show(func() bool { return state() == RunWaiting }, func() {
			ui.Text("等你决定")
		})
		ui.Show(func() bool { return state() == RunFailed }, func() {
			ui.Text(func() string { return "失败：" + st.conversation.Get().Error }).Style(danger)
		})
		ui.Show(func() bool { return state() == RunCut }, func() {
			ui.Text("Oak 退出时这个 run 停下了")
		})
	})
}

// composer is where the owner writes: Enter sends, Shift+Enter breaks the
// line. A message sent while a run goes waits for it.
func composer(m *model, st *threadState) {
	send := func() {
		text := strings.TrimSpace(st.draft.Peek())
		if text == "" {
			return
		}
		st.draft.Set("")
		m.send(st, text)
	}
	ui.Row().Style(s.Width(s.Fill), s.Gap(8), s.Align(s.End)).Children(func() {
		ui.TextArea(st.draft).Lines(1, 8).OnTextKey(func(k ui.TextKey) bool {
			if k.Key != ui.KeyEnter || k.Mods != 0 {
				return false
			}
			send()
			return true
		}).Placeholder("给 agent 写点什么").Label("消息").Style(s.Grow(1))
		ui.PrimaryButton("发送").Disabled(func() bool { return strings.TrimSpace(st.draft.Get()) == "" }).OnClick(send)
	})
}

// send sends text in the thread, then follows the run that takes it; a
// send that fails puts the text back in the draft and says why.
func (m *model) send(st *threadState, text string) {
	c := ui.Current()
	clientID := newClientID()
	go func() {
		_, err := m.services.Runs.SendMessage(m.ctx, st.id, text, nil, clientID)
		if err == nil {
			err = m.refreshActions(st)
		}
		m.post(func() {
			if err != nil {
				if st.draft.Peek() == "" {
					st.draft.Set(text)
				}
				c.Toast(err.Error())
				return
			}
			m.follow(st)
			m.reloadList()
		})
	}()
}

// stop interrupts the thread's run at work.
func (m *model) stop(st *threadState) {
	c := ui.Current()
	runID := st.conversation.Peek().RunID
	go func() {
		if err := m.services.Runs.InterruptRun(m.ctx, runID); err != nil {
			m.post(func() { c.Toast(err.Error()) })
		}
	}()
}

// actionCard is something waiting for the owner: a tool call to approve, a
// question of the agent's, or an MCP server's request.
func actionCard(m *model, st *threadState, a api.PendingActionSummary) {
	ui.Column().Style(card).Children(func() {
		switch core.PendingActionKind(a.Kind) {
		case core.PendingActionKindToolApproval:
			approvalCard(m, st, a)
		case core.PendingActionKindOperatorQuestion:
			questionCard(m, st, a)
		default:
			ui.Text(a.Title).Style(s.FontWeight(s.Bold))
			if a.Body != "" {
				ui.Text(a.Body)
			}
			ui.Row().Style(s.Gap(8)).Children(func() {
				ui.PrimaryButton("接受").OnClick(func() { m.decide(st, a.ActionID, api.PendingActionDecisionInput{Decision: "accept"}) })
				ui.Button("拒绝").OnClick(func() { m.decide(st, a.ActionID, api.PendingActionDecisionInput{Decision: "decline"}) })
			})
		}
	})
}

// approvalCard shows a tool call waiting for approval: the tool, what the
// call does, why it waits and the rule it met, with its whole text on
// request.
func approvalCard(m *model, st *threadState, a api.PendingActionSummary) {
	ui.Text(a.ToolName + " 等你批准").Style(s.FontWeight(s.Bold))
	if a.ToolSummary != "" {
		ui.Text(a.ToolSummary)
	}
	opened := ui.NewSignal(false)
	ui.Errored(func(err error, _ func()) {
		ui.Text(err.Error()).Style(danger)
	}, func() {
		ui.Loading(func() {}, func() {
			detail := ui.NewAsync[struct{}](nil, func(ctx context.Context, _ struct{}) (*api.PendingActionDetail, error) {
				return m.services.PendingAction.Get(ctx, a.ActionID)
			})
			ui.Text(func() string { return approvalWhy(detail.Get()) }).Style(small)
			ui.Show(opened, func() {
				ui.Text(func() string { return approvalText(detail.Get()) }).Style(s.Font("monospace"))
			})
		})
	})
	ui.Row().Style(s.Gap(8)).Children(func() {
		ui.PrimaryButton("批准").OnClick(func() { m.decide(st, a.ActionID, api.PendingActionDecisionInput{Decision: "accept"}) })
		ui.Button("拒绝").OnClick(func() { m.decide(st, a.ActionID, api.PendingActionDecisionInput{Decision: "decline"}) })
		ui.Button(func() string {
			if opened.Get() {
				return "收起详情"
			}
			return "详情"
		}).OnClick(func() { opened.Set(!opened.Peek()) })
	})
}

// approvalWhy is why a call waits for approval, and the rule it met.
func approvalWhy(detail *api.PendingActionDetail) string {
	var parts []string
	if detail.Reason != "" {
		parts = append(parts, detail.Reason)
	}
	if detail.Rule != "" {
		parts = append(parts, "规则："+detail.Rule)
	}
	return strings.Join(parts, " · ")
}

// approvalText is the whole of what a call waiting for approval does.
func approvalText(detail *api.PendingActionDetail) string {
	if detail.ToolDetail != "" {
		return detail.ToolDetail
	}
	if arguments, ok := detail.Payload["arguments"].(string); ok {
		return arguments
	}
	return ""
}

// questionCard shows a question of the agent's, with its options, and a
// field for an answer of the owner's own where it takes one.
func questionCard(m *model, st *threadState, a api.PendingActionSummary) {
	ui.Text(a.Title).Style(s.FontWeight(s.Bold))
	if a.Body != "" {
		ui.Text(a.Body)
	}
	ui.Row().Style(s.Gap(8)).Children(func() {
		for _, option := range a.Options {
			ui.Button(option.Label).OnClick(func() {
				m.decide(st, a.ActionID, api.PendingActionDecisionInput{Decision: core.OperatorQuestionDecisionAnswer, SelectedOptionID: option.ID})
			})
		}
		ui.Button("不回答").OnClick(func() {
			m.decide(st, a.ActionID, api.PendingActionDecisionInput{Decision: core.OperatorQuestionDecisionDecline})
		})
	})
	if a.AllowFreeform {
		answer := ui.NewSignal("")
		ui.Row().Style(s.Gap(8)).Children(func() {
			ui.TextInput(answer).Placeholder("你的回答").Label("回答").Style(s.Grow(1))
			ui.Button("回答").Disabled(func() bool { return strings.TrimSpace(answer.Get()) == "" }).OnClick(func() {
				m.decide(st, a.ActionID, api.PendingActionDecisionInput{Decision: core.OperatorQuestionDecisionAnswer, Answer: answer.Peek()})
			})
		})
	}
}

// decide records the owner's decision on an action, then reads the
// thread's actions again and follows the run it lets go on.
func (m *model) decide(st *threadState, actionID string, input api.PendingActionDecisionInput) {
	c := ui.Current()
	go func() {
		_, err := m.services.PendingAction.Decide(m.ctx, actionID, input)
		if err == nil {
			err = m.refreshActions(st)
		}
		m.post(func() {
			if err != nil {
				c.Toast(err.Error())
				return
			}
			m.follow(st)
		})
	}()
}
