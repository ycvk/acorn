package claudecode

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/ycvk/acorn/core"
)

// turn is a run's turn on a process: it reads what Claude Code writes until
// the turn ends, turns it into the run's stream items and relays Claude
// Code's permission requests to the owner.
//
// The reply arrives in segments: a segment streams as deltas under one
// message id and ends as an assistant message when a tool call starts or the
// turn ends. A tool call is a step from the moment Claude Code makes it until
// its result arrives; a call to the todo list updates the run's plan instead.
type turn struct {
	p             *process
	turn          core.AgentTurn
	hooks         core.AgentTurnHooks
	ctx           context.Context
	done          chan struct{}
	messagePrefix string

	// joining says the turn joined a turn Claude Code started on its own,
	// which goes on until Claude Code is idle. sent is the id of the owner's
	// message once it is written, and completed says Claude Code finished
	// it. stopping says the turn asked Claude Code to stop.
	joining   bool
	sent      string
	completed bool
	stopping  bool
	finished  bool
	exited    bool
	aborted   chan struct{}
	abortOnce sync.Once
	asking    sync.WaitGroup

	mu       sync.Mutex
	segments int
	segment  *segment
	// streamed says the content block that streams sent deltas, so the
	// message that repeats it whole adds nothing.
	streamed bool
	calls    map[string]*call
	order    []string
	asks     map[string]context.CancelFunc
	limits   string
	// err is the first error of the turn's hooks; cause is why the turn
	// stops, nil while it goes on.
	err   error
	cause error
	// apiError is the API error Claude Code reported in place of a reply,
	// and failure what a result that ended in error says.
	apiError   string
	needsLogin bool
	failure    string
}

type segment struct {
	id       string
	text     strings.Builder
	sequence int
}

// call is a tool call Claude Code makes. A call to the todo list is no step.
type call struct {
	name    string
	input   json.RawMessage
	step    bool
	started bool
	ended   bool
}

func newTurn(ctx context.Context, p *process, agentTurn core.AgentTurn, hooks core.AgentTurnHooks) *turn {
	return &turn{
		p:             p,
		turn:          agentTurn,
		hooks:         hooks,
		ctx:           ctx,
		done:          make(chan struct{}),
		messagePrefix: fmt.Sprintf("%s:agent:%d", agentTurn.RunID, time.Now().UnixNano()),
		aborted:       make(chan struct{}),
		calls:         map[string]*call{},
		asks:          map[string]context.CancelFunc{},
	}
}

// abort ends the turn because one of its hooks failed.
func (t *turn) abort(err error) {
	t.mu.Lock()
	if t.err == nil {
		t.err = err
	}
	t.mu.Unlock()
	t.abortOnce.Do(func() { close(t.aborted) })
}

// fail records a hook's error; callers hold t.mu.
func (t *turn) fail(err error) {
	if err == nil {
		return
	}
	if t.err == nil {
		t.err = err
	}
	t.abortOnce.Do(func() { close(t.aborted) })
}

// loop reads what the process writes until the turn ends. When ctx ends, or
// a hook fails, it asks Claude Code to stop and kills the process when the
// turn goes on past the grace.
func (t *turn) loop(ctx context.Context) {
	stop, aborted := ctx.Done(), (<-chan struct{})(t.aborted)
	var kill <-chan time.Time
	for !t.finished {
		select {
		case <-t.p.wake:
			items := t.p.take()
			for i, it := range items {
				t.handle(it)
				if t.finished {
					t.p.putBack(items[i+1:])
					break
				}
			}
		case <-stop:
			stop, aborted = nil, nil
			t.stop(context.Cause(ctx))
			kill = time.After(stopGrace)
		case <-aborted:
			stop, aborted = nil, nil
			t.mu.Lock()
			cause := t.err
			t.mu.Unlock()
			t.stop(cause)
			kill = time.After(stopGrace)
		case <-kill:
			kill = nil
			if err := t.p.kill(); err != nil {
				t.abort(err)
			}
		}
	}
}

// stop asks Claude Code to stop the turn for cause; a turn that has nothing
// running ends at once.
func (t *turn) stop(cause error) {
	t.mu.Lock()
	t.cause = cause
	for _, cancel := range t.asks {
		cancel()
	}
	t.mu.Unlock()
	if !t.joining && t.sent == "" {
		t.finished = true
		return
	}
	t.stopping = true
	go func() {
		ctx, cancel := context.WithTimeout(context.WithoutCancel(t.ctx), stopGrace)
		defer cancel()
		if _, err := t.p.request(ctx, "interrupt", nil); err != nil {
			slog.Debug("ask Claude Code to stop its turn", "agent", t.p.agent.Name, "error", err)
		}
	}()
}

// handle reads one thing the process wrote and ends the turn once Claude
// Code is idle after it: after the turn it joined, when it joined one and
// was opened for it, or after answering the owner's message.
func (t *turn) handle(it item) {
	if it.exited {
		t.exited, t.finished = true, true
		return
	}
	f := it.frame
	switch f.Type {
	case "control_request":
		t.controlRequest(f)
	case "control_cancel_request":
		t.mu.Lock()
		if cancel, ok := t.asks[f.RequestID]; ok {
			cancel()
		}
		t.mu.Unlock()
	case "command_lifecycle":
		if f.CommandUUID == t.sent && f.State != "queued" && f.State != "started" {
			t.completed = true
		}
	default:
		t.mu.Lock()
		t.translate(f)
		t.mu.Unlock()
	}
	if state, ok := f.stateChange(); !ok || state != "idle" {
		return
	}
	switch {
	case t.stopping, t.completed:
		t.finished = true
	case t.joining:
		t.joining = false
		if t.turn.Initiated {
			t.finished = true
			return
		}
		if err := t.send(); err != nil {
			t.abort(err)
			t.finished = true
		}
	}
}

// send sets the session's model and permission mode as the turn asks, then
// writes the owner's message.
func (t *turn) send() error {
	if err := t.p.settle(t.ctx, t.turn.Settings); err != nil {
		return err
	}
	if t.p.confirmedSession() {
		if err := t.hooks.Prompting(); err != nil {
			return err
		}
	}
	id, err := t.p.sendMessage(t.turn.Input)
	if err != nil {
		return err
	}
	t.sent = id
	return nil
}

// translate turns a frame into what the run records; callers hold t.mu.
func (t *turn) translate(f frame) {
	if f.SessionID != "" {
		t.p.noteSession(f.SessionID)
	}
	switch f.Type {
	case "system":
		if f.Subtype == "init" || f.Subtype == "status" {
			t.p.noteMode(f.PermissionMode)
		}
	case "stream_event":
		if !f.topLevel() || f.Event == nil {
			return
		}
		switch {
		case f.Event.Type == "content_block_start":
			t.streamed = false
		case f.Event.Type == "content_block_delta" && f.Event.Delta != nil:
			switch f.Event.Delta.Type {
			case "text_delta":
				t.streamed = true
				t.delta(f.Event.Delta.Text, "")
			case "thinking_delta":
				t.streamed = true
				t.delta("", f.Event.Delta.Thinking)
			}
		}
	case "assistant":
		if !f.topLevel() {
			return
		}
		blocks, err := f.Message.blocks()
		if err != nil {
			t.fail(err)
			return
		}
		if code := f.apiError(); code != "" {
			var texts []string
			for _, b := range blocks {
				texts = append(texts, b.Text)
			}
			t.apiError, t.needsLogin = strings.TrimSpace(strings.Join(texts, "\n")), code == "authentication_failed"
			return
		}
		for _, b := range blocks {
			switch b.Type {
			case "text":
				if !t.streamed && b.Text != "" {
					t.delta(b.Text, "")
				}
			case "thinking":
				if !t.streamed && b.Thinking != "" {
					t.delta("", b.Thinking)
				}
			case "tool_use":
				t.confirm()
				t.startCall(b.ID, b.Name, b.Input)
			}
		}
	case "user":
		if !f.topLevel() {
			return
		}
		blocks, err := f.Message.blocks()
		if err != nil {
			t.fail(err)
			return
		}
		for _, b := range blocks {
			if b.Type == "tool_result" {
				t.endCall(b.ToolUse, b.IsError, b.text())
			}
		}
	case "result":
		// A result ends one of Claude Code's turns, and with it the reply.
		t.closeSegment()
		t.fail(t.hooks.Usage(core.AgentUsage{Usage: f.Usage, ModelUsage: f.ModelUsage, CostUSD: f.CostUSD}))
		if f.IsError && t.cause == nil {
			t.failure = f.failure()
		}
	case "rate_limit_event":
		if f.RateLimit != nil {
			t.recordLimits(*f.RateLimit)
		}
	}
}

// confirm records the session as the thread's once Claude Code first
// answers in a session the thread has not recorded; callers hold t.mu.
func (t *turn) confirm() {
	if t.err != nil {
		return
	}
	session, ok := t.p.unconfirmedSession()
	if !ok {
		return
	}
	if err := t.hooks.SessionOpened(session); err != nil {
		t.fail(err)
		return
	}
	if err := t.hooks.Prompting(); err != nil {
		t.fail(err)
		return
	}
	t.p.confirmSession(session)
}

func (t *turn) delta(text, reasoning string) {
	t.confirm()
	if t.segment == nil {
		t.segments++
		t.segment = &segment{id: fmt.Sprintf("%s:%d", t.messagePrefix, t.segments)}
	}
	t.segment.text.WriteString(text)
	t.segment.sequence++
	t.fail(t.hooks.Emit(core.StreamItem{Kind: core.StreamKindAssistantDelta, Payload: map[string]any{
		"assistant_delta": &core.StreamAssistantDelta{
			Role:      "assistant",
			Delta:     text,
			Reasoning: reasoning,
			Sequence:  t.segment.sequence,
			MessageID: t.segment.id,
		},
	}}))
}

// closeSegment ends the segment that streams, as an assistant message.
func (t *turn) closeSegment() {
	if t.segment == nil {
		return
	}
	text := t.segment.text.String()
	t.segment = nil
	t.fail(t.hooks.Emit(core.StreamItem{Kind: core.StreamKindAssistantMessage, Payload: map[string]any{
		"message": &core.StreamMessage{Role: "assistant", Content: text},
	}}))
}

func (t *turn) call(id string) *call {
	c := t.calls[id]
	if c == nil {
		c = &call{}
		t.calls[id] = c
		t.order = append(t.order, id)
	}
	return c
}

// startCall makes a call a step, or updates the plan with a call to the todo
// list.
func (t *turn) startCall(id, name string, input json.RawMessage) {
	c := t.call(id)
	if c.started {
		return
	}
	c.started, c.name, c.input = true, name, input
	if name == todoTool {
		plan, err := todoPlan(input)
		if err != nil {
			t.fail(err)
			return
		}
		t.fail(t.hooks.Plan(plan))
		return
	}
	c.step = true
	t.closeSegment()
	arguments := "{}"
	if len(input) > 0 && string(input) != "null" {
		arguments = string(input)
	}
	t.fail(t.hooks.Emit(core.StreamItem{Kind: core.StreamKindToolCallStarted, Payload: map[string]any{
		"tool_call_id": id, "tool_name": kindOf(name), "arguments": arguments, "summary": summary(name, input),
	}}))
}

// endCall ends a step with the call's result. A result of a call the turn
// did not see start, as one a run before it made, is no step of this run.
func (t *turn) endCall(id string, isError bool, output string) {
	c := t.calls[id]
	if c == nil || !c.step || c.ended {
		return
	}
	c.ended = true
	if !isError {
		t.fail(t.hooks.Emit(core.StreamItem{Kind: core.StreamKindToolCallSucceeded, Payload: map[string]any{
			"tool_call_id": id, "tool_name": kindOf(c.name), "output": output,
		}}))
		return
	}
	failure := strings.TrimSpace(output)
	switch {
	case t.cause != nil:
		failure = t.cause.Error()
	case failure == "":
		failure = "the call failed"
	}
	t.fail(t.hooks.Emit(core.StreamItem{Kind: core.StreamKindToolCallFailed, Payload: map[string]any{
		"tool_call_id": id, "tool_name": kindOf(c.name), "error": failure,
	}}))
}

// recordLimits records the owner's rate limits unless they are the ones the
// run recorded last; callers hold t.mu.
func (t *turn) recordLimits(info rateLimitInfo) {
	limits := core.AgentLimits{Status: info.Status, Windows: []core.AgentLimitWindow{}}
	for _, name := range slices.Sorted(maps.Keys(info.Windows)) {
		w := info.Windows[name]
		limits.Windows = append(limits.Windows, core.AgentLimitWindow{Name: name, Utilization: w.Utilization, ResetsAt: time.Unix(w.ResetsAt, 0).UTC(), Status: w.Status})
	}
	key, err := json.Marshal(limits)
	if err != nil {
		t.fail(err)
		return
	}
	if string(key) == t.limits {
		return
	}
	t.limits = string(key)
	t.fail(t.hooks.Limits(limits))
}

// controlRequest answers what Claude Code asks: a permission request goes to
// the owner, and anything else fails the turn, as Claude Code waits for an
// answer the kernel cannot give.
func (t *turn) controlRequest(f frame) {
	subtype := f.requestSubtype()
	if subtype != "can_use_tool" {
		if err := t.p.refuse(f.RequestID, "the kernel does not answer "+subtype); err != nil {
			t.abort(err)
			return
		}
		t.abort(fmt.Errorf("agent %s asked the kernel for %q, which it does not answer", t.p.agent.Name, subtype))
		return
	}
	var req canUseTool
	if err := json.Unmarshal(f.Request, &req); err != nil {
		t.abort(errors.Join(fmt.Errorf("agent %s asked to allow a call the kernel cannot read: %w", t.p.agent.Name, err), t.p.refuse(f.RequestID, "the kernel cannot read the request")))
		return
	}
	t.mu.Lock()
	t.confirm()
	if c := t.call(req.ToolUseID); !c.started {
		t.startCall(req.ToolUseID, req.ToolName, req.Input)
	}
	permission := t.permission(req)
	askCtx, cancel := context.WithCancel(t.ctx)
	t.asks[f.RequestID] = cancel
	t.mu.Unlock()
	t.asking.Add(1)
	go func() {
		defer t.asking.Done()
		defer cancel()
		response := t.decide(askCtx, req, permission)
		t.mu.Lock()
		delete(t.asks, f.RequestID)
		t.mu.Unlock()
		if err := t.p.respond(f.RequestID, response); err != nil {
			t.abort(err)
		}
	}()
}

// permission is the call Claude Code asks about as the kernel asks the
// owner about it; callers hold t.mu.
func (t *turn) permission(req canUseTool) core.AgentPermission {
	title := summary(req.ToolName, req.Input)
	if title == req.ToolName && req.Description != "" {
		title = req.Description
	}
	arguments := "{}"
	if len(req.Input) > 0 && string(req.Input) != "null" {
		arguments = string(req.Input)
	}
	permission := core.AgentPermission{
		ToolCallID: req.ToolUseID,
		Kind:       kindOf(req.ToolName),
		Title:      title,
		Arguments:  arguments,
		Diffs:      diffs(t.p.thread.WorkDir, req.ToolName, req.Input),
		MCP:        t.p.mcpTool(req.ToolName),
	}
	if req.ToolName == "ExitPlanMode" {
		var input struct {
			Plan string `json:"plan"`
		}
		if json.Unmarshal(req.Input, &input) == nil {
			permission.Plan = input.Plan
		}
		permission.Title = "Carry out this plan"
	}
	return permission
}

// decide asks the owner about a call, or the questions Claude Code asks, and
// returns Claude Code's answer.
func (t *turn) decide(ctx context.Context, req canUseTool, permission core.AgentPermission) map[string]any {
	if req.ToolName == questionTool {
		return t.questions(ctx, req)
	}
	answer, err := t.hooks.Ask(ctx, permission)
	if err != nil {
		t.abort(err)
		return deny("The kernel could not ask the owner about this call.")
	}
	switch answer {
	case core.AgentAllowed:
		return allow(req.Input)
	case core.AgentRefused:
		return deny("The owner refused this call.")
	default:
		return deny("The turn was stopped before the owner decided.")
	}
}

// questions asks the owner Claude Code's questions one by one and answers
// with their answers by question.
func (t *turn) questions(ctx context.Context, req canUseTool) map[string]any {
	var input map[string]any
	var asked struct {
		Questions []struct {
			Question    string `json:"question"`
			Header      string `json:"header"`
			MultiSelect bool   `json:"multiSelect"`
			Options     []struct {
				Label       string `json:"label"`
				Description string `json:"description"`
			} `json:"options"`
		} `json:"questions"`
	}
	if err := errors.Join(json.Unmarshal(req.Input, &input), json.Unmarshal(req.Input, &asked)); err != nil {
		t.abort(fmt.Errorf("agent %s asked questions the kernel cannot read: %w", t.p.agent.Name, err))
		return deny("The kernel cannot read these questions.")
	}
	answers := map[string]any{}
	for _, q := range asked.Questions {
		question := core.AgentQuestion{ToolCallID: req.ToolUseID, Header: q.Header, Question: q.Question, MultiSelect: q.MultiSelect}
		for _, option := range q.Options {
			question.Options = append(question.Options, core.AgentQuestionOption{Label: option.Label, Description: option.Description})
		}
		answer, answered, err := t.hooks.Question(ctx, question)
		switch {
		case err != nil:
			t.abort(err)
			return deny("The kernel could not ask the owner.")
		case !answered && ctx.Err() != nil:
			return deny("The turn was stopped before the owner answered.")
		case !answered:
			return deny("The owner declined to answer.")
		}
		answers[q.Question] = answer
	}
	input["answers"] = answers
	body, err := json.Marshal(input)
	if err != nil {
		t.abort(err)
		return deny("The kernel could not answer.")
	}
	return allow(body)
}

func allow(input json.RawMessage) map[string]any {
	if len(input) == 0 || string(input) == "null" {
		input = json.RawMessage("{}")
	}
	return map[string]any{"behavior": "allow", "updatedInput": input}
}

func deny(message string) map[string]any {
	return map[string]any{"behavior": "deny", "message": message}
}

// finish ends the turn's reporting: the segment that streams becomes a
// message, the steps still open fail and the permission requests still
// waiting are given up. A turn that ended cleanly records a session Claude
// Code opened for it. It returns why the turn failed, or nil.
func (t *turn) finish(name string) error {
	t.mu.Lock()
	for _, cancel := range t.asks {
		cancel()
	}
	t.mu.Unlock()
	t.asking.Wait()
	t.mu.Lock()
	defer t.mu.Unlock()
	t.closeSegment()
	failure := "the turn ended before the call finished"
	if t.cause != nil {
		failure = t.cause.Error()
	}
	for _, id := range t.order {
		if c := t.calls[id]; c.step && c.started && !c.ended {
			c.ended = true
			t.fail(t.hooks.Emit(core.StreamItem{Kind: core.StreamKindToolCallFailed, Payload: map[string]any{
				"tool_call_id": id, "tool_name": kindOf(c.name), "error": failure,
			}}))
		}
	}
	switch {
	case t.cause != nil:
		return t.cause
	case t.err != nil:
		return t.err
	case t.needsLogin:
		return fmt.Errorf("agent %s needs a login: run its command line in a terminal and sign in, then send the message again", name)
	case t.exited:
		return t.p.explain(fmt.Errorf("agent %s exited in the middle of the turn", name))
	case t.failure != "":
		return fmt.Errorf("agent %s failed the turn: %s", name, t.failure)
	case t.apiError != "":
		return fmt.Errorf("agent %s failed the turn: %s", name, t.apiError)
	}
	t.confirm()
	return t.err
}
