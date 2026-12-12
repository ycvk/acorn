package ui

import (
	"fmt"
	"strings"

	"github.com/ycvk/acorn/internal/api"
	"github.com/ycvk/acorn/internal/core"
	"github.com/ycvk/acorn/internal/oak/domain"
)

// RowKind is what a row of a conversation shows.
type RowKind int

const (
	// RowOwner is a message the owner wrote.
	RowOwner RowKind = iota
	// RowWake is what woke a run Oak started itself.
	RowWake
	// RowReply is the agent's reply.
	RowReply
	// RowSteps is a run's tool calls in a row.
	RowSteps
	// RowPlan is a run's plan as it now stands.
	RowPlan
	// RowSubRun is a task a run handed a sub-agent.
	RowSubRun
	// RowNote is one line about the run, such as a decision of the owner's
	// or a view it showed.
	RowNote
)

// Row is one row of a conversation. Key is unique in the conversation and
// stays as the row changes.
type Row struct {
	Key   string
	Kind  RowKind
	RunID string
	Text  string
	// Tool is the tool a note about an approval names.
	Tool string
	// Streaming is set on a reply the agent is still writing.
	Streaming bool
	Steps     []Step
	Plan      []api.PlanStepData
	SubRun    api.SubRunData
}

// Step is one tool call of a run.
type Step struct {
	CallID  string
	Tool    string
	Summary string
	// Outcome is api.ToolStepRunning, api.ToolStepSucceeded or
	// api.ToolStepFailed.
	Outcome string
	Error   string
}

// RunState is where a thread's latest run stands.
type RunState int

const (
	// RunIdle is a thread with no run going: none yet, or the last one
	// finished.
	RunIdle RunState = iota
	// RunRunning is a run at work.
	RunRunning
	// RunWaiting is a run waiting for the owner.
	RunWaiting
	// RunFailed is a run that failed, with Conversation.Error.
	RunFailed
	// RunCut is a run Oak stopped as it quit.
	RunCut
)

// Conversation is a thread as the window shows it: its rows, and its latest
// run, followed up to Seq. NextRunID names the run that started as the
// latest one ended, which the window follows next.
type Conversation struct {
	Rows      []Row
	RunID     string
	State     RunState
	Error     string
	Seq       int64
	NextRunID string
}

// NewConversation is the conversation of messages, as ThreadService lists
// them, with live, the run whose events follow, left out of the replies:
// its events give them.
func NewConversation(messages []api.Message, live string) Conversation {
	rows := make([]Row, 0, len(messages))
	for _, message := range messages {
		if message.Role == "assistant" && live != "" && message.RunID == live {
			continue
		}
		rows = append(rows, messageRows(message)...)
	}
	return Conversation{Rows: rows, RunID: live}
}

// Settle replaces the rows with those of messages once the followed run has
// ended, keeping where it stands. Rows only events gave stay: the notes of
// a run go before its reply, and the rows of a run with no reply among
// messages, as one that failed, after the message it began from.
func Settle(c Conversation, messages []api.Message) Conversation {
	replied := map[string]bool{}
	for _, message := range messages {
		if message.Role == "assistant" {
			replied[message.RunID] = true
		}
	}
	kept := map[string][]Row{}
	var order []string
	for _, row := range c.Rows {
		if row.Kind == RowOwner || row.Kind == RowWake || replied[row.RunID] && row.Kind != RowNote {
			continue
		}
		if _, ok := kept[row.RunID]; !ok {
			order = append(order, row.RunID)
		}
		kept[row.RunID] = append(kept[row.RunID], row)
	}
	settled := NewConversation(messages, "").Rows
	rows := make([]Row, 0, len(settled)+len(c.Rows))
	for i, row := range settled {
		if row.Kind == RowReply && replied[row.RunID] {
			rows = append(rows, kept[row.RunID]...)
			delete(kept, row.RunID)
		}
		rows = append(rows, row)
		if !replied[row.RunID] && (i == len(settled)-1 || settled[i+1].RunID != row.RunID) {
			rows = append(rows, kept[row.RunID]...)
			delete(kept, row.RunID)
		}
	}
	for _, runID := range order {
		rows = append(rows, kept[runID]...)
	}
	c.Rows = rows
	return c
}

// messageRows are the rows of one message: an assistant's steps, plan and
// delegated tasks come before its reply.
func messageRows(message api.Message) []Row {
	key := "message:" + message.ID
	switch message.Role {
	case "user":
		return []Row{{Key: key, Kind: RowOwner, RunID: message.RunID, Text: message.Content.Text}}
	case core.MessageRoleWake:
		return []Row{{Key: key, Kind: RowWake, RunID: message.RunID, Text: wakeText(message.Content.Text)}}
	}
	var rows []Row
	if len(message.Steps) > 0 {
		steps := make([]Step, 0, len(message.Steps))
		for i, step := range message.Steps {
			steps = append(steps, Step{CallID: fmt.Sprint(i), Tool: step.ToolName, Summary: step.Summary, Outcome: step.Outcome, Error: step.Error})
		}
		rows = append(rows, Row{Key: key + ":steps", Kind: RowSteps, RunID: message.RunID, Steps: steps})
	}
	if len(message.Plan) > 0 {
		rows = append(rows, Row{Key: key + ":plan", Kind: RowPlan, RunID: message.RunID, Plan: message.Plan})
	}
	for _, sub := range message.SubRuns {
		rows = append(rows, Row{Key: fmt.Sprintf("%s:task:%d", key, sub.Task), Kind: RowSubRun, RunID: message.RunID, SubRun: sub})
	}
	return append(rows, Row{Key: key, Kind: RowReply, RunID: message.RunID, Text: message.Content.Text})
}

// wakeText is the line that stands for what woke a run: its input's first
// line, and for a run that continues one Oak cut off, what happened.
func wakeText(input string) string {
	if strings.HasPrefix(input, "[resume]") {
		return "Oak 退出时上一个 run 停在半路，这个 run 接着做"
	}
	first, _, _ := strings.Cut(strings.TrimSpace(input), "\n")
	return first
}

// Apply is c with event, one of its latest run's, taken in. An event of a
// kind the window does not know is an error.
func Apply(c Conversation, event api.RunEvent) (Conversation, error) {
	if c.RunID != event.RunID {
		c.RunID, c.State, c.Error, c.NextRunID = event.RunID, RunRunning, "", ""
	}
	c.Seq = event.Seq
	switch data := event.Data.(type) {
	case api.RunStartedData:
		c.State = RunRunning
	case api.AssistantDeltaData:
		c = appendDelta(c, data)
	case api.ToolCallData:
		c = applyToolCall(c, event.Type, data)
	case api.PlanData:
		c = upsert(c, Row{Key: "plan:" + c.RunID, Kind: RowPlan, RunID: c.RunID, Plan: data.Steps})
	case api.SubRunData:
		c = upsert(c, Row{Key: fmt.Sprintf("task:%s:%d", c.RunID, data.Task), Kind: RowSubRun, RunID: c.RunID, SubRun: data})
	case api.RunInputData:
		c = upsert(endReply(c), Row{Key: "message:" + data.MessageID, Kind: RowOwner, RunID: c.RunID, Text: data.Text})
	case api.ToolApprovalData:
		c = applyApproval(c, event.Type, data)
	case api.OperatorQuestionData:
		text := "问你：" + data.Question
		if event.Type == "operator_question.decided" {
			text = answerText(data)
		}
		c = addNote(c, Row{Key: data.ActionID, Text: text})
	case api.ElicitationData:
		text := data.Message + "（等你回复）"
		if event.Type == "elicitation.decided" {
			text = data.Message + "（已回复）"
		}
		c = addNote(c, Row{Key: data.ActionID, Text: text})
	case api.RunInterruptedData:
		c = endReply(c)
		c.State = RunWaiting
	case api.RunResumeRequestedData:
		c.State = RunRunning
	case api.RunCompletedData:
		c = endReply(c)
		c.State, c.NextRunID = RunIdle, data.NextRunID
	case api.RunFailedData:
		c = stopSteps(endReply(c))
		c.State, c.Error, c.NextRunID = RunFailed, data.Error, data.NextRunID
		if data.Error == core.ErrShuttingDown.Error() || data.Error == core.AbandonedRunError {
			c.State = RunCut
		}
	case domain.ViewShownData:
		c = addNote(c, Row{Key: fmt.Sprint(event.Seq), Text: "这里有一个视图「" + data.View.Title + "」，Oak 还不能显示"})
	default:
		return c, fmt.Errorf("run %s event %d: Oak cannot show %s events", event.RunID, event.Seq, event.Type)
	}
	return c, nil
}

// appendDelta adds a piece of the agent's reply to the reply it belongs to.
func appendDelta(c Conversation, data api.AssistantDeltaData) Conversation {
	text := field(data.AssistantDelta, "delta")
	if text == "" {
		return c
	}
	key := "reply:" + c.RunID + ":" + field(data.AssistantDelta, "message_id")
	rows := cloneRows(c.Rows)
	if last := len(rows) - 1; last >= 0 && rows[last].Key == key {
		rows[last].Text += text
		c.Rows = rows
		return c
	}
	c.Rows = append(rows, Row{Key: key, Kind: RowReply, RunID: c.RunID, Text: text, Streaming: true})
	return c
}

// applyToolCall adds a call to the steps that end the conversation, or
// updates the step it was.
func applyToolCall(c Conversation, kind string, data api.ToolCallData) Conversation {
	c = endReply(c)
	rows := cloneRows(c.Rows)
	for i := len(rows) - 1; i >= 0; i-- {
		if rows[i].Kind != RowSteps || rows[i].RunID != c.RunID {
			continue
		}
		for j, step := range rows[i].Steps {
			if step.CallID == data.ToolCallID {
				steps := append([]Step(nil), rows[i].Steps...)
				steps[j] = toolStep(steps[j], kind, data)
				rows[i].Steps = steps
				c.Rows = rows
				return c
			}
		}
	}
	step := toolStep(Step{CallID: data.ToolCallID, Tool: data.ToolName, Outcome: api.ToolStepRunning}, kind, data)
	if last := len(rows) - 1; last >= 0 && rows[last].Kind == RowSteps && rows[last].RunID == c.RunID {
		rows[last].Steps = append(append([]Step(nil), rows[last].Steps...), step)
		c.Rows = rows
		return c
	}
	c.Rows = append(rows, Row{Key: "steps:" + c.RunID + ":" + data.ToolCallID, Kind: RowSteps, RunID: c.RunID, Steps: []Step{step}})
	return c
}

func toolStep(step Step, kind string, data api.ToolCallData) Step {
	switch kind {
	case "tool.call.started":
		step.Summary = data.Summary
	case "tool.call.succeeded":
		step.Outcome = api.ToolStepSucceeded
	case "tool.call.failed":
		step.Outcome, step.Error = api.ToolStepFailed, data.Error
	}
	return step
}

// stopSteps marks the calls of the run still going as failed: the run
// ended without them.
func stopSteps(c Conversation) Conversation {
	rows := cloneRows(c.Rows)
	for i, row := range rows {
		if row.Kind != RowSteps || row.RunID != c.RunID {
			continue
		}
		steps := append([]Step(nil), row.Steps...)
		for j := range steps {
			if steps[j].Outcome == api.ToolStepRunning {
				steps[j].Outcome, steps[j].Error = api.ToolStepFailed, "run 停下时它还没结束"
			}
		}
		rows[i].Steps = steps
	}
	c.Rows = rows
	return c
}

// upsert puts row in place of the row with its key, or at the end.
func upsert(c Conversation, row Row) Conversation {
	rows := cloneRows(c.Rows)
	for i := range rows {
		if rows[i].Key == row.Key {
			rows[i] = row
			c.Rows = rows
			return c
		}
	}
	c.Rows = append(rows, row)
	return c
}

// addNote puts note, keyed within the run by its Key, in its place or at
// the end.
func addNote(c Conversation, note Row) Conversation {
	c = endReply(c)
	note.Key, note.Kind, note.RunID = "note:"+c.RunID+":"+note.Key, RowNote, c.RunID
	return upsert(c, note)
}

// applyApproval notes a call waiting for the owner's approval, and then
// the owner's decision, which names no tool, in its place.
func applyApproval(c Conversation, kind string, data api.ToolApprovalData) Conversation {
	if kind == "tool_approval.pending" {
		return addNote(c, Row{Key: data.ActionID, Tool: data.ToolName, Text: data.ToolName + " 等你批准"})
	}
	tool := data.ToolName
	for _, row := range c.Rows {
		if row.Key == "note:"+c.RunID+":"+data.ActionID {
			tool = row.Tool
		}
	}
	text := "批准了 " + tool
	if data.Decision != "accept" {
		text = "拒绝了 " + tool
	}
	return addNote(c, Row{Key: data.ActionID, Tool: tool, Text: text})
}

// endReply marks the reply being written as done.
func endReply(c Conversation) Conversation {
	last := len(c.Rows) - 1
	if last < 0 || !c.Rows[last].Streaming {
		return c
	}
	rows := cloneRows(c.Rows)
	rows[last].Streaming = false
	c.Rows = rows
	return c
}

func cloneRows(rows []Row) []Row {
	return append(make([]Row, 0, len(rows)+1), rows...)
}

func answerText(data api.OperatorQuestionData) string {
	answer := data.Answer
	for _, option := range data.Options {
		if option.ID == data.SelectedOptionID {
			answer = option.Label
		}
	}
	if data.Decision != core.OperatorQuestionDecisionAnswer {
		return "没有回答「" + data.Question + "」"
	}
	return "回答「" + data.Question + "」：" + answer
}

// field is the string at key of an event's object, or "".
func field(object map[string]any, key string) string {
	if value, ok := object[key].(string); ok {
		return value
	}
	return ""
}
