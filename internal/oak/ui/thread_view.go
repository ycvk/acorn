package ui

import (
	"bytes"
	"context"
	"encoding/json"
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
	mono            = s.Of(s.Font("monospace"), s.FontSize(12))
	// detailBox holds what a step was called with and returned, or an
	// error in full: as high as its text, up to a height it scrolls in.
	detailBox = s.Of(s.Width(s.Fill), s.MaxHeight(240), s.Padding(8), s.Background(s.Palette.Surface), s.Radius(6))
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
			rowView(m, st, key)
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
func rowView(m *model, st *threadState, key string) {
	row := func() Row { return findRow(st.conversation.Get().Rows, key) }
	first := findRow(st.conversation.Peek().Rows, key)
	switch first.Kind {
	case RowOwner:
		ui.Row().Style(s.Width(s.Fill), s.Justify(s.End)).Children(func() {
			ui.Text(func() string { return row().Text }).Style(ownerBubble)
		})
	case RowReply:
		markdown.Stream(func() string { return row().Text }, func() bool { return !row().Streaming }, &markdownOptions)
	case RowSteps:
		ui.Column().Style(s.Width(s.Fill), s.Gap(2)).Children(func() {
			ui.Text(func() string { return fmt.Sprintf("%d 个步骤", len(row().Steps)) }).Style(small)
			ui.For(func() []Step { return row().Steps }, func(step Step) string { return step.CallID }, func(step Step) {
				stepView(m, st, first.RunID, step)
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
	case RowEnd:
		endView(st, first)
	}
}

// stepView shows a tool call as one line that opens on what it was called
// with and what it returned. It is made anew as the call changes, so
// whether it is open is kept with the thread.
func stepView(m *model, st *threadState, runID string, step Step) {
	ui.Collapsible(stepLine(step), st.open("step:"+runID+":"+step.CallID), func() {
		ui.Errored(func(err error, _ func()) {
			ui.Text(err.Error()).Style(small, danger)
		}, func() {
			ui.Loading(func() { ui.Text("读取中…").Style(small) }, func() {
				detail := ui.NewAsync[struct{}](nil, func(ctx context.Context, _ struct{}) (api.StepOutput, error) {
					return m.services.Threads.StepOutput(ctx, runID, step.CallID)
				})
				ui.Dynamic(func() {
					d := detail.Get()
					ui.Column().Style(s.Width(s.Fill), s.Gap(4)).Children(func() {
						detailText("调用", readable(d.Arguments))
						if d.Output != "" {
							detailText("结果", readable(d.Output))
						}
						if d.Error != "" {
							detailText("错误", d.Error)
						}
						if d.Truncated {
							ui.Text("内容太长，后面的没有显示").Style(small)
						}
					}).Selectable()
				})
			})
		})
	}).Style(s.Width(s.Fill))
}

// detailText shows text under a label, scrolling past a few lines.
func detailText(label, text string) {
	ui.Text(label).Style(small)
	ui.ScrollView().Style(detailBox).Children(func() {
		ui.Text(text).Style(mono)
	})
}

// readable is the text of a JSON object, as a tool is called with and
// returns, with a line for each field and the text of its strings as
// written; other text stays as it is.
func readable(text string) string {
	dec := json.NewDecoder(strings.NewReader(text))
	if tok, err := dec.Token(); err != nil || tok != json.Delim('{') {
		return text
	}
	var b strings.Builder
	for dec.More() {
		key, err := dec.Token()
		if err != nil {
			return text
		}
		var value json.RawMessage
		if err := dec.Decode(&value); err != nil {
			return text
		}
		var str string
		var indented bytes.Buffer
		switch {
		case json.Unmarshal(value, &str) != nil:
			if err := json.Indent(&indented, value, "", "  "); err != nil {
				return text
			}
			fmt.Fprintf(&b, "%v: %s\n", key, indented.String())
		case strings.Contains(str, "\n"):
			fmt.Fprintf(&b, "%v:\n%s\n", key, strings.TrimRight(str, "\n"))
		default:
			fmt.Fprintf(&b, "%v: %s\n", key, str)
		}
	}
	return strings.TrimRight(b.String(), "\n")
}

// endView tells how a run that did not finish ended: a run that failed
// with the first line of why, and the rest on request.
func endView(st *threadState, row Row) {
	switch row.End {
	case EndStopped:
		ui.Text("已停止").Style(small)
	case EndCut:
		ui.Text("Oak 退出时这个 run 停下了").Style(small)
	default:
		first, rest, _ := strings.Cut(row.Text, "\n")
		ui.Column().Style(s.Width(s.Fill), s.Gap(4)).Children(func() {
			ui.Text("失败：" + first).Style(danger)
			if strings.TrimSpace(rest) != "" {
				ui.Collapsible("完整的错误", st.open(row.Key), func() {
					ui.ScrollView().Style(detailBox).Children(func() {
						ui.Text(row.Text).Style(mono)
					}).Selectable()
				})
			}
		})
	}
}

func stepLine(step Step) string {
	mark := map[string]string{api.ToolStepRunning: "…", api.ToolStepSucceeded: "✓", api.ToolStepFailed: "✗", StepCut: "◼"}[step.Outcome]
	line := strings.TrimSpace(mark + " " + step.Tool + " " + step.Summary)
	if step.Outcome == StepCut {
		line += "（没跑完）"
	}
	return line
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

// statusRow says where the thread's run stands, with what the owner can do
// about it: stop a run at work, send again what a failed run began from.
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
		ui.Show(func() bool { return state() == RunFailed && lastOwnerText(st.conversation.Get().Rows) != "" }, func() {
			ui.Button("重试").OnClick(func() { m.send(st, lastOwnerText(st.conversation.Peek().Rows)) })
		})
	})
}

// lastOwnerText is the last message the owner wrote in the conversation.
func lastOwnerText(rows []Row) string {
	for _, row := range slices.Backward(rows) {
		if row.Kind == RowOwner {
			return row.Text
		}
	}
	return ""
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
