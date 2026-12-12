package ui

import (
	"fmt"
	"slices"
	"strings"

	"github.com/ycvk/acorn/internal/api"
	"github.com/ycvk/acorn/internal/core"
	"github.com/ycvk/acorn/internal/oak/domain"
)

// RowKind is what a row of a conversation shows. A run's rows stand in the
// order of the kinds: what it began from and took, its plan, its tool calls,
// the tasks it delegated, the notes about it, its reply and how it ended.
type RowKind int

const (
	// RowOwner is a message the owner wrote.
	RowOwner RowKind = iota
	// RowWake is what woke a run Oak started itself.
	RowWake
	// RowPlan is a run's plan as it now stands.
	RowPlan
	// RowSteps is a run's tool calls.
	RowSteps
	// RowSubRun is a task a run handed a sub-agent.
	RowSubRun
	// RowNote is one line about the run: something it asks the owner, what
	// they decided, or a view it showed.
	RowNote
	// RowReply is the agent's reply.
	RowReply
	// RowEnd is how a run that did not finish ended.
	RowEnd
)

// Row is one row of a conversation. Key is unique in the conversation and
// stays as the row changes.
type Row struct {
	Key   string
	Kind  RowKind
	RunID string
	Text  string
	// Asked is what a note about something that waits for the owner asks,
	// and Options the answers a question offers.
	Asked   api.Decision
	Options []core.PendingActionOption
	// Streaming is set on a reply the agent is still writing.
	Streaming bool
	Steps     []Step
	Plan      []api.PlanStepData
	SubRun    api.SubRunData
	// End is how the run of a RowEnd ended, with Text its error.
	End RunEnd
}

// Step is one tool call of a run.
type Step struct {
	CallID  string
	Tool    string
	Summary string
	// Outcome is api.ToolStepRunning, api.ToolStepSucceeded,
	// api.ToolStepFailed, or StepCut for a call its run ended before.
	Outcome string
	Error   string
}

// StepCut is the outcome of a call still going when its run ended.
const StepCut = "cut"

// RunEnd is how a run that did not finish ended.
type RunEnd int

const (
	// EndFailed is a run that failed.
	EndFailed RunEnd = iota
	// EndStopped is a run the owner stopped.
	EndStopped
	// EndCut is a run Oak stopped as it quit.
	EndCut
)

// runEnd tells how a run with error ended.
func runEnd(err string) RunEnd {
	switch err {
	case core.ErrRunStopped.Error():
		return EndStopped
	case core.ErrShuttingDown.Error(), core.AbandonedRunError:
		return EndCut
	}
	return EndFailed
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
	// RunStopped is a run the owner stopped.
	RunStopped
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
// them, with live, the run whose events follow, left to its events: they
// give what it did and replied. The notes about views that only events gave
// c stay.
func NewConversation(c Conversation, messages []api.Message, live string) Conversation {
	out := Conversation{Rows: make([]Row, 0, len(messages)), RunID: live}
	for _, message := range messages {
		if message.Role == "assistant" && live != "" && message.RunID == live {
			continue
		}
		out.Rows = append(out.Rows, messageRows(message)...)
	}
	for _, row := range c.Rows {
		if strings.HasPrefix(row.Key, viewNote) && row.RunID != live {
			out = out.put(row)
		}
	}
	return out
}

// Settle is c with its rows taken from messages once the followed run has
// ended, keeping where it stands.
func Settle(c Conversation, messages []api.Message) Conversation {
	c.Rows = NewConversation(c, messages, "").Rows
	return c
}

// messageRows are the rows of one message. Those of an assistant's are what
// its run did, in the order of their kinds.
func messageRows(message api.Message) []Row {
	key := "message:" + message.ID
	switch message.Role {
	case "user":
		return []Row{{Key: key, Kind: RowOwner, RunID: message.RunID, Text: message.Content.Text}}
	case core.MessageRoleWake:
		return []Row{{Key: key, Kind: RowWake, RunID: message.RunID, Text: wakeText(message.Content.Text)}}
	}
	run := message.RunID
	var rows []Row
	if len(message.Plan) > 0 {
		rows = append(rows, Row{Key: "plan:" + run, Kind: RowPlan, RunID: run, Plan: message.Plan})
	}
	if len(message.Steps) > 0 {
		steps := make([]Step, 0, len(message.Steps))
		for _, step := range message.Steps {
			steps = append(steps, Step{CallID: step.CallID, Tool: step.ToolName, Summary: step.Summary, Outcome: step.Outcome, Error: step.Error})
		}
		row := Row{Key: "steps:" + run, Kind: RowSteps, RunID: run, Steps: steps}
		if message.RunError != "" {
			row = cutSteps(row)
		}
		rows = append(rows, row)
	}
	for _, sub := range message.SubRuns {
		rows = append(rows, Row{Key: fmt.Sprintf("task:%s:%d", run, sub.Task), Kind: RowSubRun, RunID: run, SubRun: sub})
	}
	for _, decision := range message.Decisions {
		rows = append(rows, Row{Key: "note:" + run + ":" + decision.ActionID, Kind: RowNote, RunID: run, Text: decisionText(decision)})
	}
	if message.Content.Text != "" {
		rows = append(rows, Row{Key: key, Kind: RowReply, RunID: run, Text: message.Content.Text})
	}
	if message.RunError != "" {
		rows = append(rows, Row{Key: "end:" + run, Kind: RowEnd, RunID: run, Text: message.RunError, End: runEnd(message.RunError)})
	}
	return rows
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

// decisionText is the line that tells what the owner decided.
func decisionText(d api.Decision) string {
	switch core.PendingActionKind(d.Kind) {
	case core.PendingActionKindToolApproval:
		if d.Accepted {
			return "批准了 " + d.Subject
		}
		return "拒绝了 " + d.Subject
	case core.PendingActionKindOperatorQuestion:
		if d.Accepted {
			return "回答「" + d.Subject + "」：" + d.Answer
		}
		return "没有回答「" + d.Subject + "」"
	}
	if d.Accepted {
		return "接受了「" + d.Subject + "」"
	}
	return "拒绝了「" + d.Subject + "」"
}

// askedText is the line that tells what waits for the owner.
func askedText(d api.Decision) string {
	switch core.PendingActionKind(d.Kind) {
	case core.PendingActionKindToolApproval:
		return d.Subject + " 等你批准"
	case core.PendingActionKindOperatorQuestion:
		return "问你：" + d.Subject
	}
	return d.Subject + "（等你回复）"
}

// viewNote starts the key of a note about a view, which only events tell of.
const viewNote = "view:"

// put puts row in place of the row with its key, or, new, among the rows of
// its run where its kind stands: after the run's rows of its kind and of the
// kinds before, and before those of the kinds after. The first row of a run,
// and a row of no run, go at the end.
func (c Conversation) put(row Row) Conversation {
	rows := cloneRows(c.Rows)
	at := len(rows)
	for i := range rows {
		if rows[i].Key == row.Key {
			rows[i] = row
			c.Rows = rows
			return c
		}
	}
	if row.RunID != "" {
		for i := range rows {
			if rows[i].RunID != row.RunID {
				continue
			}
			if stands(rows[i].Kind) > stands(row.Kind) {
				at = i
				break
			}
			at = i + 1
		}
	}
	c.Rows = slices.Insert(rows, at, row)
	return c
}

// stands is where a kind stands among a run's rows: what woke a run and the
// messages it took stand together, in the order they came.
func stands(kind RowKind) RowKind {
	if kind == RowWake {
		return RowOwner
	}
	return kind
}

// find is the row with key.
func (c Conversation) find(key string) (Row, bool) {
	for _, row := range c.Rows {
		if row.Key == key {
			return row, true
		}
	}
	return Row{}, false
}

// Apply is c with event, one of its latest run's, taken in. An event of a
// kind the window does not know is an error.
func Apply(c Conversation, event api.RunEvent) (Conversation, error) {
	if c.RunID != event.RunID {
		c.RunID, c.State, c.Error, c.NextRunID = event.RunID, RunRunning, "", ""
	}
	c.Seq = event.Seq
	run := c.RunID
	switch data := event.Data.(type) {
	case api.RunStartedData:
		c.State = RunRunning
	case api.AssistantDeltaData:
		c = appendDelta(c, data)
	case api.ToolCallData:
		c = applyToolCall(endReply(c), event.Type, data)
	case api.PlanData:
		c = c.put(Row{Key: "plan:" + run, Kind: RowPlan, RunID: run, Plan: data.Steps})
	case api.SubRunData:
		c = c.put(Row{Key: fmt.Sprintf("task:%s:%d", run, data.Task), Kind: RowSubRun, RunID: run, SubRun: data})
	case api.RunInputData:
		c = endReply(c).put(Row{Key: "message:" + data.MessageID, Kind: RowOwner, RunID: run, Text: data.Text})
	case api.ToolApprovalData:
		decision := api.Decision{ActionID: data.ActionID, Kind: string(core.PendingActionKindToolApproval), Subject: data.ToolName, Accepted: data.Decision == "accept"}
		c = applyDecision(c, event.Type, decision, nil, "")
	case api.OperatorQuestionData:
		decision := api.Decision{
			ActionID: data.ActionID, Kind: string(core.PendingActionKindOperatorQuestion), Subject: data.Question,
			Accepted: data.Decision == core.OperatorQuestionDecisionAnswer, Answer: data.Answer,
		}
		c = applyDecision(c, event.Type, decision, data.Options, data.SelectedOptionID)
	case api.ElicitationData:
		decision := api.Decision{ActionID: data.ActionID, Kind: string(core.PendingActionKindElicitation), Subject: data.Message, Accepted: data.Decision == "accept"}
		c = applyDecision(c, event.Type, decision, nil, "")
	case api.RunInterruptedData:
		c = endReply(c)
		c.State = RunWaiting
	case api.RunResumeRequestedData:
		c.State = RunRunning
	case api.RunCompletedData:
		c = endReply(c)
		c.State, c.NextRunID = RunIdle, data.NextRunID
	case api.RunFailedData:
		c = endReply(c)
		if steps, ok := c.find("steps:" + run); ok {
			c = c.put(cutSteps(steps))
		}
		end := runEnd(data.Error)
		c = c.put(Row{Key: "end:" + run, Kind: RowEnd, RunID: run, Text: data.Error, End: end})
		c.State, c.Error, c.NextRunID = RunFailed, data.Error, data.NextRunID
		switch end {
		case EndStopped:
			c.State = RunStopped
		case EndCut:
			c.State = RunCut
		}
	case domain.ViewShownData:
		c = endReply(c).put(Row{Key: fmt.Sprintf("%s%s:%d", viewNote, run, event.Seq), Kind: RowNote, RunID: run, Text: "这里有一个视图「" + data.View.Title + "」，Oak 还不能显示"})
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
	row, ok := c.find(key)
	if !ok {
		row = Row{Key: key, Kind: RowReply, RunID: c.RunID, Streaming: true}
	}
	row.Text += text
	return c.put(row)
}

// applyToolCall adds a call to the run's steps, or updates the step it was.
func applyToolCall(c Conversation, kind string, data api.ToolCallData) Conversation {
	row, ok := c.find("steps:" + c.RunID)
	if !ok {
		row = Row{Key: "steps:" + c.RunID, Kind: RowSteps, RunID: c.RunID}
	}
	steps := slices.Clone(row.Steps)
	at := slices.IndexFunc(steps, func(step Step) bool { return step.CallID == data.ToolCallID })
	if at < 0 {
		steps, at = append(steps, Step{CallID: data.ToolCallID, Tool: data.ToolName, Outcome: api.ToolStepRunning}), len(steps)
	}
	switch kind {
	case "tool.call.started":
		steps[at].Summary = data.Summary
	case "tool.call.succeeded":
		steps[at].Outcome = api.ToolStepSucceeded
	case "tool.call.failed":
		steps[at].Outcome, steps[at].Error = api.ToolStepFailed, data.Error
	}
	row.Steps = steps
	return c.put(row)
}

// cutSteps is a run's steps once it ended: the calls still going were cut.
func cutSteps(row Row) Row {
	steps := slices.Clone(row.Steps)
	for i := range steps {
		if steps[i].Outcome == api.ToolStepRunning {
			steps[i].Outcome = StepCut
		}
	}
	row.Steps = steps
	return row
}

// applyDecision notes what waits for the owner, and then, in its place, what
// they decided. The event of a decision does not say again what was asked:
// the note of what waited does, with the answers a question offered, of
// which selected is the one the owner chose.
func applyDecision(c Conversation, kind string, decision api.Decision, options []core.PendingActionOption, selected string) Conversation {
	key := "note:" + c.RunID + ":" + decision.ActionID
	c = endReply(c)
	if strings.HasSuffix(kind, ".pending") {
		return c.put(Row{Key: key, Kind: RowNote, RunID: c.RunID, Text: askedText(decision), Asked: decision, Options: options})
	}
	if asked, ok := c.find(key); ok {
		if decision.Subject == "" {
			decision.Subject = asked.Asked.Subject
		}
		options = asked.Options
	}
	for _, option := range options {
		if option.ID == selected {
			decision.Answer = option.Label
		}
	}
	return c.put(Row{Key: key, Kind: RowNote, RunID: c.RunID, Text: decisionText(decision)})
}

// endReply marks the reply being written as done.
func endReply(c Conversation) Conversation {
	at := slices.IndexFunc(c.Rows, func(row Row) bool { return row.Streaming })
	if at < 0 {
		return c
	}
	rows := cloneRows(c.Rows)
	rows[at].Streaming = false
	c.Rows = rows
	return c
}

func cloneRows(rows []Row) []Row {
	return append(make([]Row, 0, len(rows)+1), rows...)
}

// field is the string at key of an event's object, or "".
func field(object map[string]any, key string) string {
	if value, ok := object[key].(string); ok {
		return value
	}
	return ""
}
