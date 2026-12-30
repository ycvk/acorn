package codex

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"time"

	"github.com/ycvk/acorn/core"
)

const (
	queuePoll    = 250 * time.Millisecond
	steerTimeout = 5 * time.Second
)

type turn struct {
	p             *process
	threadID      string
	turn          core.AgentTurn
	hooks         core.AgentTurnHooks
	ctx           context.Context
	modelID       string
	effort        string
	spec          modeSpec
	messagePrefix string

	turnID   string
	stopping bool
	finished bool
	exited   bool
	aborted  chan struct{}
	abortOne sync.Once
	asking   sync.WaitGroup
	offered  int64

	mu          sync.Mutex
	segments    int
	segment     *segment
	streamed    map[string]bool
	calls       map[string]*call
	order       []string
	replied     bool
	asks        map[string]context.CancelFunc
	limitsKey   string
	filled      core.AgentContext
	latestUsage *tokenUsageBreakdown
	err         error
	cause       error
	turnErr     *turnError
	interrupted bool
}

type segment struct {
	id       string
	text     strings.Builder
	sequence int
}

type call struct {
	itemType string
	started  bool
	ended    bool
	changes  []fileUpdateChange
}

func newTurn(ctx context.Context, p *process, threadID string, agentTurn core.AgentTurn, hooks core.AgentTurnHooks, modelID, effort string, spec modeSpec) *turn {
	return &turn{
		p:             p,
		threadID:      threadID,
		turn:          agentTurn,
		hooks:         hooks,
		ctx:           ctx,
		modelID:       modelID,
		effort:        effort,
		spec:          spec,
		messagePrefix: fmt.Sprintf("%s:agent:%d", agentTurn.RunID, time.Now().UnixNano()),
		aborted:       make(chan struct{}),
		streamed:      map[string]bool{},
		calls:         map[string]*call{},
		asks:          map[string]context.CancelFunc{},
	}
}

func (t *turn) abort(err error) {
	t.mu.Lock()
	if t.err == nil {
		t.err = err
	}
	t.mu.Unlock()
	t.abortOne.Do(func() { close(t.aborted) })
}

func (t *turn) fail(err error) {
	if err == nil {
		return
	}
	if t.err == nil {
		t.err = err
	}
	t.abortOne.Do(func() { close(t.aborted) })
}

func (t *turn) start() error {
	if t.p.confirmedSession() {
		if err := t.hooks.Prompting(); err != nil {
			return err
		}
	}
	params := map[string]any{
		"threadId":          t.threadID,
		"input":             buildTurnInput(t.turn.Input, t.turn.Images),
		"cwd":               t.turn.WorkDir,
		"approvalPolicy":    t.spec.approvalPolicy,
		"approvalsReviewer": "user",
		"sandboxPolicy":     sandboxPolicyFor(t.spec, t.turn.WorkDir),
	}
	if t.modelID != "" {
		params["model"] = t.modelID
	}
	if t.effort != "" {
		params["effort"] = t.effort
	}
	raw, err := t.p.call(t.ctx, "turn/start", params)
	if err != nil {
		return fmt.Errorf("agent %s failed turn/start: %w", t.p.agent.Name, err)
	}
	var started turnEnvelope
	if err := json.Unmarshal(raw, &started); err != nil {
		return fmt.Errorf("agent %s answered turn/start with what the kernel cannot read: %w", t.p.agent.Name, err)
	}
	t.mu.Lock()
	if started.Turn.ID != "" {
		t.turnID = started.Turn.ID
	}
	t.mu.Unlock()
	t.p.mu.Lock()
	t.p.activeTurn = started.Turn.ID
	t.p.mu.Unlock()
	return nil
}

func (t *turn) loop(ctx context.Context) {
	stop, aborted := ctx.Done(), (<-chan struct{})(t.aborted)
	var kill <-chan time.Time
	queue := time.NewTicker(queuePoll)
	defer queue.Stop()
	// Drain anything queued during turn/start immediately.
	t.read()
	for !t.finished {
		select {
		case <-t.p.wake:
			t.read()
		case <-queue.C:
			t.offer()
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

func (t *turn) read() {
	items := t.p.take()
	for i, it := range items {
		t.handle(it)
		if t.finished {
			t.p.putBack(items[i+1:])
			return
		}
	}
}

func (t *turn) offer() {
	t.mu.Lock()
	active := t.turnID != "" && !t.stopping && !t.finished && t.cause == nil && t.err == nil
	turnID := t.turnID
	t.mu.Unlock()
	if !active || t.hooks.Queued == nil {
		return
	}
	queued, err := t.hooks.Queued(t.offered)
	if err != nil {
		t.abort(err)
		return
	}
	for _, msg := range queued {
		steerCtx, cancel := context.WithTimeout(t.ctx, steerTimeout)
		_, err := t.p.call(steerCtx, "turn/steer", map[string]any{
			"threadId":       t.threadID,
			"expectedTurnId": turnID,
			"input":          buildTurnInput(msg.Text, msg.Images),
		})
		cancel()
		if err != nil {
			// Turn may have finished or stopped accepting steering; keep message
			// queued for the thread's next run.
			return
		}
		t.offered = msg.QueuedID
		t.mu.Lock()
		t.closeSegment()
		replied := t.replied
		t.replied = false
		t.fail(t.hooks.Take(msg.QueuedID, replied))
		t.mu.Unlock()
	}
}

func (t *turn) stop(cause error) {
	t.mu.Lock()
	t.cause = cause
	turnID := t.turnID
	for _, cancel := range t.asks {
		cancel()
	}
	t.mu.Unlock()
	if t.stopping {
		return
	}
	t.stopping = true
	if turnID == "" {
		t.finished = true
		return
	}
	go func() {
		ctx, cancel := context.WithTimeout(context.WithoutCancel(t.ctx), stopGrace)
		defer cancel()
		if _, err := t.p.call(ctx, "turn/interrupt", map[string]any{
			"threadId": t.threadID,
			"turnId":   turnID,
		}); err != nil {
			slog.Debug("ask Codex to stop its turn", "agent", t.p.agent.Name, "error", err)
		}
	}()
}

func (t *turn) handle(it queueItem) {
	if it.exited {
		t.exited, t.finished = true, true
		return
	}
	if it.msg.isRequest() {
		t.handleRequest(it.msg)
		return
	}
	if it.msg.isNotification() {
		t.handleNotification(it.msg)
	}
}

func (t *turn) handleNotification(msg rpcMessage) {
	t.mu.Lock()
	defer t.mu.Unlock()

	switch msg.Method {
	case "turn/started":
		var n turnNotification
		if json.Unmarshal(msg.Params, &n) == nil && n.ThreadID == t.threadID && n.Turn.ID != "" && t.turnID == "" {
			t.turnID = n.Turn.ID
			t.p.mu.Lock()
			t.p.activeTurn = n.Turn.ID
			t.p.mu.Unlock()
		}

	case "item/agentMessage/delta":
		var n deltaNotification
		if json.Unmarshal(msg.Params, &n) == nil && n.ThreadID == t.threadID && n.Delta != "" {
			t.streamed[n.ItemID] = true
			t.delta(n.Delta, "")
		}

	case "item/reasoning/summaryTextDelta", "item/reasoning/textDelta":
		var n deltaNotification
		if json.Unmarshal(msg.Params, &n) == nil && n.ThreadID == t.threadID && n.Delta != "" {
			t.delta("", n.Delta)
		}

	case "item/started":
		var n itemNotification
		if json.Unmarshal(msg.Params, &n) != nil || n.ThreadID != t.threadID {
			return
		}
		switch n.Item.Type {
		case "userMessage", "reasoning", "contextCompaction", "plan":
			return
		case "agentMessage":
			t.confirm()
		default:
			t.confirm()
			t.startItem(n.Item)
		}

	case "item/fileChange/patchUpdated":
		var n fileChangePatchUpdatedNotification
		if json.Unmarshal(msg.Params, &n) == nil && n.ThreadID == t.threadID && n.ItemID != "" {
			c := t.call(n.ItemID)
			c.changes = n.Changes
		}

	case "item/completed":
		var n itemNotification
		if json.Unmarshal(msg.Params, &n) != nil || n.ThreadID != t.threadID {
			return
		}
		switch n.Item.Type {
		case "userMessage", "reasoning", "contextCompaction", "plan":
			return
		case "agentMessage":
			if !t.streamed[n.Item.ID] && n.Item.Text != "" {
				t.delta(n.Item.Text, "")
			}
			t.closeSegment()
			t.replied = true
		default:
			if c := t.calls[n.Item.ID]; c != nil && len(n.Item.Changes) > 0 {
				c.changes = n.Item.Changes
			}
			out, isErr := itemOutput(n.Item)
			t.endItem(n.Item.ID, n.Item.Type, isErr, out)
		}

	case "turn/plan/updated":
		var n turnPlanNotification
		if json.Unmarshal(msg.Params, &n) != nil || n.ThreadID != t.threadID {
			return
		}
		t.confirm()
		steps := make([]core.PlanStep, 0, len(n.Plan))
		for _, p := range n.Plan {
			status := core.PlanStepPending
			switch p.Status {
			case "inProgress":
				status = core.PlanStepRunning
			case "completed":
				status = core.PlanStepDone
			}
			steps = append(steps, core.PlanStep{Label: strings.Join(strings.Fields(p.Step), " "), Status: status})
		}
		t.fail(t.hooks.Plan(core.PlanUpdate{Steps: steps}))

	case "thread/tokenUsage/updated":
		var n tokenUsageNotification
		if json.Unmarshal(msg.Params, &n) != nil || n.ThreadID != t.threadID {
			return
		}
		total := n.TokenUsage.Total
		t.latestUsage = &total
		t.recordContext(n.TokenUsage.Last.TotalTokens, n.TokenUsage.ModelContextWindow)

	case "account/rateLimits/updated":
		var n rateLimitsNotification
		if json.Unmarshal(msg.Params, &n) == nil && n.RateLimits != nil {
			t.recordLimits(*n.RateLimits)
		}

	case "error":
		var n errorNotification
		if json.Unmarshal(msg.Params, &n) == nil && n.ThreadID == t.threadID && !n.WillRetry && n.Error != nil {
			t.turnErr = n.Error
		}

	case "turn/completed":
		var n turnNotification
		if json.Unmarshal(msg.Params, &n) != nil || n.ThreadID != t.threadID {
			return
		}
		if t.turnID != "" && n.Turn.ID != "" && n.Turn.ID != t.turnID {
			return
		}
		t.closeSegment()
		if t.latestUsage != nil && t.hooks.Usage != nil {
			t.fail(t.hooks.Usage(core.AgentUsage{Usage: t.latestUsage.asMap()}))
		}
		switch n.Turn.Status {
		case "failed":
			if n.Turn.Error != nil {
				t.turnErr = n.Turn.Error
			} else if t.turnErr == nil {
				t.turnErr = &turnError{Message: "Codex ended the turn with an error"}
			}
		case "interrupted":
			t.interrupted = true
		}
		t.finished = true
	}
}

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

func (t *turn) startItem(it threadItem) {
	if it.ID == "" {
		return
	}
	c := t.call(it.ID)
	if len(it.Changes) > 0 {
		c.changes = it.Changes
	}
	if c.started {
		return
	}
	c.started, c.itemType = true, it.Type
	t.closeSegment()
	t.fail(t.hooks.Emit(core.StreamItem{Kind: core.StreamKindToolCallStarted, Payload: map[string]any{
		"tool_call_id": it.ID,
		"tool_name":    itemKind(it.Type),
		"arguments":    itemArguments(it),
		"summary":      itemSummary(it),
	}}))
}

func (t *turn) endItem(id, itemType string, isError bool, output string) {
	c := t.calls[id]
	if c == nil || !c.started || c.ended {
		return
	}
	c.ended = true
	kind := itemKind(cmp.Or(c.itemType, itemType))
	if !isError {
		t.fail(t.hooks.Emit(core.StreamItem{Kind: core.StreamKindToolCallSucceeded, Payload: map[string]any{
			"tool_call_id": id,
			"tool_name":    kind,
			"output":       output,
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
		"tool_call_id": id,
		"tool_name":    kind,
		"error":        failure,
	}}))
}

func (t *turn) recordContext(used, window int64) {
	if t.hooks.Context == nil || used <= 0 {
		return
	}
	next := core.AgentContext{Used: used, Window: window, Model: t.modelID}
	if next == t.filled {
		return
	}
	t.filled = next
	t.fail(t.hooks.Context(next))
}

func (t *turn) recordLimits(snap rateLimitSnapshot) {
	if t.hooks.Limits == nil {
		return
	}
	limits := snap.toAgentLimits()
	if len(limits.Windows) == 0 {
		return
	}
	key, err := json.Marshal(limits)
	if err != nil {
		t.fail(err)
		return
	}
	if string(key) == t.limitsKey {
		return
	}
	t.limitsKey = string(key)
	t.fail(t.hooks.Limits(limits))
}

func (t *turn) handleRequest(msg rpcMessage) {
	reqKey := idKey(msg.ID)
	switch msg.Method {
	case "item/commandExecution/requestApproval",
		"item/fileChange/requestApproval",
		"item/permissions/requestApproval",
		"item/tool/requestUserInput",
		"mcpServer/elicitation/request",
		"execCommandApproval",
		"applyPatchApproval":
	default:
		if err := t.p.respondError(msg.ID, -32601, "the kernel does not answer "+msg.Method); err != nil {
			t.abort(err)
			return
		}
		t.abort(fmt.Errorf("agent %s asked the kernel for %q, which it does not answer", t.p.agent.Name, msg.Method))
		return
	}

	t.mu.Lock()
	t.confirm()
	askCtx, cancel := context.WithCancel(t.ctx)
	t.asks[reqKey] = cancel
	t.mu.Unlock()

	t.asking.Add(1)
	go func() {
		defer t.asking.Done()
		defer cancel()
		resp, err := t.answerRequest(askCtx, msg)
		t.mu.Lock()
		delete(t.asks, reqKey)
		t.mu.Unlock()
		if resp != nil {
			if writeErr := t.p.respond(msg.ID, resp); writeErr != nil && err == nil {
				err = writeErr
			}
		}
		if err != nil {
			t.abort(err)
		}
	}()
}

func (t *turn) answerRequest(ctx context.Context, msg rpcMessage) (any, error) {
	switch msg.Method {
	case "item/commandExecution/requestApproval":
		var req commandApprovalParams
		if err := json.Unmarshal(msg.Params, &req); err != nil {
			return nil, fmt.Errorf("agent %s asked for command approval the kernel cannot read: %w", t.p.agent.Name, err)
		}
		perm := core.AgentPermission{
			ToolCallID: cmp.Or(req.ItemID, idKey(msg.ID)),
			Kind:       "execute",
			Title:      cmp.Or(firstLine(req.Command), req.Reason, "Run command"),
			Arguments:  marshalJSON(map[string]any{"command": req.Command, "cwd": req.Cwd, "description": req.Reason}),
		}
		return t.askDecision(ctx, perm, "accept", "decline")

	case "item/fileChange/requestApproval":
		var req fileChangeApprovalParams
		if err := json.Unmarshal(msg.Params, &req); err != nil {
			return nil, fmt.Errorf("agent %s asked for file change approval the kernel cannot read: %w", t.p.agent.Name, err)
		}
		t.mu.Lock()
		var changes []fileUpdateChange
		if c := t.calls[req.ItemID]; c != nil {
			changes = append([]fileUpdateChange(nil), c.changes...)
		}
		t.mu.Unlock()
		diffs := fileChangeDiffs(t.p.thread.WorkDir, changes)
		title := cmp.Or(req.Reason, "Edit files")
		if len(diffs) == 1 {
			title = diffs[0].Path
		} else if len(diffs) > 1 {
			title = fmt.Sprintf("%s (+%d files)", diffs[0].Path, len(diffs)-1)
		}
		perm := core.AgentPermission{
			ToolCallID: cmp.Or(req.ItemID, idKey(msg.ID)),
			Kind:       "edit",
			Title:      title,
			Arguments:  marshalJSON(map[string]any{"reason": req.Reason, "grantRoot": req.GrantRoot}),
			Diffs:      diffs,
		}
		return t.askDecision(ctx, perm, "accept", "decline")

	case "item/permissions/requestApproval":
		var req permissionsApprovalParams
		if err := json.Unmarshal(msg.Params, &req); err != nil {
			return nil, fmt.Errorf("agent %s asked for permissions the kernel cannot read: %w", t.p.agent.Name, err)
		}
		args := "{}"
		if len(req.Permissions) > 0 && string(req.Permissions) != "null" {
			args = string(req.Permissions)
		}
		perm := core.AgentPermission{
			ToolCallID: cmp.Or(req.ItemID, idKey(msg.ID)),
			Kind:       "other",
			Title:      cmp.Or(req.Reason, "Additional permissions"),
			Arguments:  args,
		}
		ans, err := t.hooks.Ask(ctx, perm)
		if err != nil {
			return map[string]any{"permissions": map[string]any{}, "scope": "turn"}, err
		}
		if ans == core.AgentAllowed {
			var granted any = map[string]any{}
			if len(req.Permissions) > 0 && string(req.Permissions) != "null" {
				granted = req.Permissions
			}
			return map[string]any{"permissions": granted, "scope": "turn"}, nil
		}
		return map[string]any{"permissions": map[string]any{}, "scope": "turn"}, nil

	case "mcpServer/elicitation/request":
		var req mcpElicitationParams
		if err := json.Unmarshal(msg.Params, &req); err != nil {
			return nil, fmt.Errorf("agent %s asked for MCP elicitation the kernel cannot read: %w", t.p.agent.Name, err)
		}
		if req.Meta == nil || req.Meta.CodexApprovalKind != "mcp_tool_call" {
			return map[string]any{"action": "decline"}, nil
		}
		args := "{}"
		if len(req.Meta.ToolParams) > 0 && string(req.Meta.ToolParams) != "null" {
			args = string(req.Meta.ToolParams)
		}
		title := req.ServerName
		if req.Meta.ToolName != "" {
			title = req.ServerName + ": " + req.Meta.ToolName
		}
		perm := core.AgentPermission{
			ToolCallID: idKey(msg.ID),
			Kind:       "other",
			Title:      cmp.Or(title, req.Message, "MCP tool call"),
			Arguments:  args,
			MCP:        t.p.mcpTool(req.ServerName, req.Meta.ToolName),
		}
		ans, err := t.hooks.Ask(ctx, perm)
		if err != nil {
			return map[string]any{"action": "decline"}, err
		}
		if ans == core.AgentAllowed {
			return map[string]any{"action": "accept"}, nil
		}
		return map[string]any{"action": "decline"}, nil

	case "item/tool/requestUserInput":
		var req userInputParams
		if err := json.Unmarshal(msg.Params, &req); err != nil {
			return nil, fmt.Errorf("agent %s asked questions the kernel cannot read: %w", t.p.agent.Name, err)
		}
		answers := map[string]any{}
		for _, q := range req.Questions {
			question := core.AgentQuestion{
				ToolCallID: cmp.Or(req.ItemID, idKey(msg.ID)),
				Header:     q.Header,
				Question:   q.Question,
			}
			for _, opt := range q.Options {
				question.Options = append(question.Options, core.AgentQuestionOption{Label: opt.Label, Description: opt.Description})
			}
			answer, answered, err := t.hooks.Question(ctx, question)
			if err != nil {
				return map[string]any{"answers": map[string]any{}}, err
			}
			if !answered {
				return map[string]any{"answers": map[string]any{}}, nil
			}
			answers[q.ID] = map[string]any{"answers": []string{answer}}
		}
		return map[string]any{"answers": answers}, nil

	case "execCommandApproval":
		var req legacyExecApprovalParams
		if err := json.Unmarshal(msg.Params, &req); err != nil {
			return nil, fmt.Errorf("agent %s asked for exec approval the kernel cannot read: %w", t.p.agent.Name, err)
		}
		cmd := strings.Join(req.Command, " ")
		perm := core.AgentPermission{
			ToolCallID: cmp.Or(req.CallID, idKey(msg.ID)),
			Kind:       "execute",
			Title:      cmp.Or(firstLine(cmd), req.Reason, "Run command"),
			Arguments:  marshalJSON(map[string]any{"command": cmd, "cwd": req.Cwd, "description": req.Reason}),
		}
		return t.askDecision(ctx, perm, "approved", "denied")

	case "applyPatchApproval":
		var req legacyApplyPatchApprovalParams
		if err := json.Unmarshal(msg.Params, &req); err != nil {
			return nil, fmt.Errorf("agent %s asked for patch approval the kernel cannot read: %w", t.p.agent.Name, err)
		}
		perm := core.AgentPermission{
			ToolCallID: cmp.Or(req.CallID, idKey(msg.ID)),
			Kind:       "edit",
			Title:      cmp.Or(req.Reason, "Apply patch"),
			Arguments:  marshalJSON(map[string]any{"reason": req.Reason}),
		}
		return t.askDecision(ctx, perm, "approved", "denied")
	}
	return nil, fmt.Errorf("unexpected server request %q", msg.Method)
}

func (t *turn) askDecision(ctx context.Context, perm core.AgentPermission, accept, decline string) (map[string]any, error) {
	ans, err := t.hooks.Ask(ctx, perm)
	if err != nil {
		return map[string]any{"decision": decline}, err
	}
	if ans == core.AgentAllowed {
		return map[string]any{"decision": accept}, nil
	}
	return map[string]any{"decision": decline}, nil
}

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
		if c := t.calls[id]; c.started && !c.ended {
			c.ended = true
			t.fail(t.hooks.Emit(core.StreamItem{Kind: core.StreamKindToolCallFailed, Payload: map[string]any{
				"tool_call_id": id,
				"tool_name":    itemKind(c.itemType),
				"error":        failure,
			}}))
		}
	}
	switch {
	case t.cause != nil:
		return t.cause
	case t.err != nil:
		return t.err
	case t.turnErr != nil && t.turnErr.isAuth():
		return fmt.Errorf("agent %s needs a login: %s", name, formatTurnError(t.turnErr))
	case t.exited:
		return t.p.explain(fmt.Errorf("agent %s exited in the middle of the turn", name))
	case t.turnErr != nil:
		return fmt.Errorf("agent %s failed the turn: %s", name, formatTurnError(t.turnErr))
	case t.interrupted:
		return fmt.Errorf("agent %s interrupted the turn", name)
	}
	t.confirm()
	return t.err
}
