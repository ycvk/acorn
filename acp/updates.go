package acp

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"

	sdk "github.com/coder/acp-go-sdk"

	"github.com/ycvk/acorn/core"
)

// turnClient is the kernel's side of one turn: it turns what the agent
// reports into the run's stream items and relays its permission requests.
//
// The agent's text arrives in segments: a segment streams as deltas under
// one message id and ends as an assistant message when a tool call starts
// or the turn ends. A tool call becomes a step once it leaves pending, is
// the subject of a permission request, or ends, by when the agent has given
// it its kind and title.
type turnClient struct {
	hooks         core.AgentTurnHooks
	messagePrefix string
	// mounted names the MCP servers the turn mounted.
	mounted []string

	mu        sync.Mutex
	session   sdk.SessionId
	openedNew bool
	confirmed bool
	replaying bool
	segments  int
	segment   *segment
	calls     map[sdk.ToolCallId]*toolCall
	order     []sdk.ToolCallId
	err       error
	// cause is why the kernel cancelled the turn, nil while it goes on.
	cause error
}

type segment struct {
	id       string
	text     strings.Builder
	sequence int
}

type toolCall struct {
	kind    sdk.ToolKind
	title   string
	input   json.RawMessage
	output  json.RawMessage
	content []sdk.ToolCallContent
	status  sdk.ToolCallStatus
	started bool
	ended   bool
}

func newTurnClient(turn core.AgentTurn, hooks core.AgentTurnHooks) *turnClient {
	mounted := make([]string, 0, len(turn.MCPServers))
	for _, server := range turn.MCPServers {
		mounted = append(mounted, strings.TrimSpace(server.Name))
	}
	return &turnClient{
		hooks:         hooks,
		messagePrefix: fmt.Sprintf("%s:agent:%d", turn.RunID, time.Now().UnixNano()),
		mounted:       mounted,
		calls:         map[sdk.ToolCallId]*toolCall{},
	}
}

// opened records the session the turn prompts. A newly created session is
// persisted through SessionOpened and marked prompted once the agent shows
// turn activity or ends the turn, since adapters such as claude-agent-acp
// persist a new session's transcript only once its first turn runs.
func (c *turnClient) opened(id sdk.SessionId, isNew bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.session = id
	c.openedNew = isNew
}

// confirmNew persists a newly opened session and marks the run prompted if
// the turn produced no updates before ending cleanly.
func (c *turnClient) confirmNew() error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.err != nil {
		return c.err
	}
	c.err = c.confirmNewSession()
	return c.err
}

// confirmNewSession records a newly opened session once the agent responds
// to its first prompt; callers hold c.mu.
func (c *turnClient) confirmNewSession() error {
	if !c.openedNew || c.confirmed || c.session == "" {
		return nil
	}
	if err := c.hooks.SessionOpened(string(c.session)); err != nil {
		return err
	}
	if err := c.hooks.Prompting(); err != nil {
		return err
	}
	c.confirmed = true
	return nil
}

// sessionID is the session the turn prompts, empty before it has one.
func (c *turnClient) sessionID() sdk.SessionId {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.session
}

// cut records why the kernel cancels the turn: the calls that end in failure
// from now on, and those still open when it ends, ended for that reason,
// whatever the agent says of them.
func (c *turnClient) cut(cause error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.cause = cause
}

// replay sets whether the agent is replaying the session's history, which
// the thread already holds.
func (c *turnClient) replay(on bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.replaying = on
}

func (c *turnClient) SessionUpdate(_ context.Context, n sdk.SessionNotification) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.replaying || c.err != nil {
		return c.err
	}
	c.err = c.apply(n.Update)
	return c.err
}

func (c *turnClient) apply(u sdk.SessionUpdate) error {
	switch {
	case u.AgentMessageChunk != nil:
		if err := c.confirmNewSession(); err != nil {
			return err
		}
		if text := u.AgentMessageChunk.Content.Text; text != nil {
			return c.delta(text.Text, "")
		}
	case u.AgentThoughtChunk != nil:
		if err := c.confirmNewSession(); err != nil {
			return err
		}
		if text := u.AgentThoughtChunk.Content.Text; text != nil {
			return c.delta("", text.Text)
		}
	case u.ToolCall != nil:
		if err := c.confirmNewSession(); err != nil {
			return err
		}
		call := c.call(u.ToolCall.ToolCallId)
		call.kind, call.title, call.status = u.ToolCall.Kind, u.ToolCall.Title, u.ToolCall.Status
		call.input, call.output, call.content = u.ToolCall.RawInput, u.ToolCall.RawOutput, u.ToolCall.Content
		return c.advance(u.ToolCall.ToolCallId, call)
	case u.ToolCallUpdate != nil:
		if err := c.confirmNewSession(); err != nil {
			return err
		}
		call := c.call(u.ToolCallUpdate.ToolCallId)
		patchCall(call, sdk.ToolCallUpdate{
			Kind: u.ToolCallUpdate.Kind, Title: u.ToolCallUpdate.Title, Status: u.ToolCallUpdate.Status,
			RawInput: u.ToolCallUpdate.RawInput, RawOutput: u.ToolCallUpdate.RawOutput, Content: u.ToolCallUpdate.Content,
		})
		return c.advance(u.ToolCallUpdate.ToolCallId, call)
	case u.Plan != nil:
		if err := c.confirmNewSession(); err != nil {
			return err
		}
		return c.hooks.Plan(planUpdate(u.Plan.Entries))
	}
	return nil
}

func (c *turnClient) delta(text, reasoning string) error {
	if c.segment == nil {
		c.segments++
		c.segment = &segment{id: fmt.Sprintf("%s:%d", c.messagePrefix, c.segments)}
	}
	c.segment.text.WriteString(text)
	c.segment.sequence++
	return c.hooks.Emit(core.StreamItem{Kind: core.StreamKindAssistantDelta, Payload: map[string]any{
		"assistant_delta": &core.StreamAssistantDelta{
			Role:      "assistant",
			Delta:     text,
			Reasoning: reasoning,
			Sequence:  c.segment.sequence,
			MessageID: c.segment.id,
		},
	}})
}

// closeSegment ends the segment that streams, as an assistant message.
func (c *turnClient) closeSegment() error {
	if c.segment == nil {
		return nil
	}
	text := c.segment.text.String()
	c.segment = nil
	return c.hooks.Emit(core.StreamItem{Kind: core.StreamKindAssistantMessage, Payload: map[string]any{
		"message": &core.StreamMessage{Role: "assistant", Content: text},
	}})
}

func (c *turnClient) call(id sdk.ToolCallId) *toolCall {
	call := c.calls[id]
	if call == nil {
		call = &toolCall{}
		c.calls[id] = call
		c.order = append(c.order, id)
	}
	return call
}

func patchCall(call *toolCall, u sdk.ToolCallUpdate) {
	if kind, ok := u.Kind.Value(); ok {
		call.kind = kind
	}
	if title, ok := u.Title.Value(); ok {
		call.title = title
	}
	if status, ok := u.Status.Value(); ok {
		call.status = status
	}
	if input, ok := u.RawInput.Value(); ok {
		call.input = input
	}
	if output, ok := u.RawOutput.Value(); ok {
		call.output = output
	}
	if content, ok := u.Content.Value(); ok {
		call.content = content
	}
}

// advance makes the call a step once it has left pending, and ends the step
// once the call has.
func (c *turnClient) advance(id sdk.ToolCallId, call *toolCall) error {
	if call.status != "" && call.status != sdk.ToolCallStatusPending {
		if err := c.startStep(id, call); err != nil {
			return err
		}
	}
	switch call.status {
	case sdk.ToolCallStatusCompleted:
		return c.endStep(id, call, "")
	case sdk.ToolCallStatusFailed:
		failure := call.text()
		switch {
		case c.cause != nil:
			failure = c.cause.Error()
		case failure == "":
			failure = "the call failed"
		}
		return c.endStep(id, call, failure)
	}
	return nil
}

func (c *turnClient) startStep(id sdk.ToolCallId, call *toolCall) error {
	if call.started {
		return nil
	}
	if err := c.closeSegment(); err != nil {
		return err
	}
	call.started = true
	arguments := "{}"
	if len(call.input) > 0 && string(call.input) != "null" {
		arguments = string(call.input)
	}
	return c.hooks.Emit(core.StreamItem{Kind: core.StreamKindToolCallStarted, Payload: map[string]any{
		"tool_call_id": string(id), "tool_name": call.toolName(), "arguments": arguments, "summary": call.title,
	}})
}

func (c *turnClient) endStep(id sdk.ToolCallId, call *toolCall, failure string) error {
	if call.ended {
		return nil
	}
	call.ended = true
	if failure != "" {
		return c.hooks.Emit(core.StreamItem{Kind: core.StreamKindToolCallFailed, Payload: map[string]any{
			"tool_call_id": string(id), "tool_name": call.toolName(), "error": failure,
		}})
	}
	return c.hooks.Emit(core.StreamItem{Kind: core.StreamKindToolCallSucceeded, Payload: map[string]any{
		"tool_call_id": string(id), "tool_name": call.toolName(), "output": call.text(),
	}})
}

// finish ends the turn's reporting: the segment that streams becomes a
// message and the steps still open fail. It returns the first error the
// turn's reporting met.
func (c *turnClient) finish() error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.err != nil {
		return c.err
	}
	if c.err = c.closeSegment(); c.err != nil {
		return c.err
	}
	failure := "the turn ended before the call finished"
	if c.cause != nil {
		failure = c.cause.Error()
	}
	for _, id := range c.order {
		call := c.calls[id]
		if call.started && !call.ended {
			if c.err = c.endStep(id, call, failure); c.err != nil {
				return c.err
			}
		}
	}
	return nil
}

func (c *turnClient) RequestPermission(ctx context.Context, p sdk.RequestPermissionRequest) (sdk.RequestPermissionResponse, error) {
	c.mu.Lock()
	if c.err == nil {
		c.err = c.confirmNewSession()
	}
	call := c.call(p.ToolCall.ToolCallId)
	patchCall(call, p.ToolCall)
	if c.err == nil {
		c.err = c.startStep(p.ToolCall.ToolCallId, call)
	}
	err := c.err
	permission := core.AgentPermission{
		ToolCallID: string(p.ToolCall.ToolCallId), Kind: call.toolName(), Title: call.title, Arguments: string(call.input), Diffs: call.diffs(),
		MCP: c.mcpTool(p.ToolCall.Meta),
	}
	c.mu.Unlock()
	if err != nil {
		return sdk.RequestPermissionResponse{}, err
	}
	answer, err := c.hooks.Ask(ctx, permission)
	if err != nil {
		c.mu.Lock()
		if c.err == nil {
			c.err = err
		}
		c.mu.Unlock()
		return sdk.RequestPermissionResponse{}, err
	}
	var prefer []sdk.PermissionOptionKind
	switch answer {
	case core.AgentAllowed:
		prefer = []sdk.PermissionOptionKind{sdk.PermissionOptionKindAllowOnce, sdk.PermissionOptionKindAllowAlways}
	case core.AgentRefused:
		prefer = []sdk.PermissionOptionKind{sdk.PermissionOptionKindRejectOnce, sdk.PermissionOptionKindRejectAlways}
	}
	for _, kind := range prefer {
		for _, option := range p.Options {
			if option.Kind == kind {
				return sdk.RequestPermissionResponse{Outcome: sdk.RequestPermissionOutcome{Selected: &sdk.RequestPermissionOutcomeSelected{OptionId: option.OptionId}}}, nil
			}
		}
	}
	return cancelledOutcome(), nil
}

// mcpTool is the tool of a server the turn mounted that a permission
// request's call goes to, as the agent attests it, or nil. Claude Code's
// adapter names the call's tool mcp__<server>__<tool> in _meta.claudeCode
// and the server serving it with where the server came from, dynamic for
// one the client mounted; the name alone could be any server's.
func (c *turnClient) mcpTool(meta sdk.Patch[sdk.Meta]) *core.AgentMCPTool {
	fields, ok := meta.Value()
	if !ok {
		return nil
	}
	var claude struct {
		ToolName  string `json:"toolName"`
		MCPServer *struct {
			Name   string `json:"name"`
			Source string `json:"source"`
		} `json:"mcpServer"`
	}
	if fields.Get("claudeCode", &claude) != nil || claude.MCPServer == nil || claude.MCPServer.Source != "dynamic" {
		return nil
	}
	server := claude.MCPServer.Name
	if !slices.Contains(c.mounted, server) {
		return nil
	}
	tool, ok := strings.CutPrefix(claude.ToolName, "mcp__"+server+"__")
	if !ok || tool == "" {
		return nil
	}
	return &core.AgentMCPTool{Server: server, Tool: tool}
}

func cancelledOutcome() sdk.RequestPermissionResponse {
	return sdk.RequestPermissionResponse{Outcome: sdk.RequestPermissionOutcome{Cancelled: &sdk.RequestPermissionOutcomeCancelled{}}}
}

// toolName is the step's tool name: the kind of tool the agent reports.
func (call *toolCall) toolName() string {
	if call.kind == "" {
		return string(sdk.ToolKindOther)
	}
	return string(call.kind)
}

// text is what the call returned: its text and diffs, or its raw output.
func (call *toolCall) text() string {
	var parts []string
	for _, item := range call.content {
		switch {
		case item.Content != nil && item.Content.Content.Text != nil:
			parts = append(parts, item.Content.Content.Text.Text)
		case item.Diff != nil:
			parts = append(parts, item.Diff.Path+"\n"+item.Diff.NewText)
		}
	}
	if len(parts) > 0 {
		return strings.Join(parts, "\n")
	}
	if len(call.output) > 0 && string(call.output) != "null" {
		return string(call.output)
	}
	return ""
}

// diffs are the file changes the call shows.
func (call *toolCall) diffs() []core.AgentDiff {
	var diffs []core.AgentDiff
	for _, item := range call.content {
		if item.Diff == nil {
			continue
		}
		diff := core.AgentDiff{Path: item.Diff.Path, New: item.Diff.NewText}
		if item.Diff.OldText != nil {
			diff.Old = *item.Diff.OldText
		}
		diffs = append(diffs, diff)
	}
	return diffs
}

// planUpdate is the agent's plan as the kernel records plans.
func planUpdate(entries []sdk.PlanEntry) core.PlanUpdate {
	steps := make([]core.PlanStep, 0, len(entries))
	for _, entry := range entries {
		status := core.PlanStepPending
		switch entry.Status {
		case sdk.PlanEntryStatusInProgress:
			status = core.PlanStepRunning
		case sdk.PlanEntryStatusCompleted:
			status = core.PlanStepDone
		}
		steps = append(steps, core.PlanStep{Label: strings.Join(strings.Fields(entry.Content), " "), Status: status})
	}
	return core.PlanUpdate{Steps: steps}
}

func (*turnClient) ReadTextFile(context.Context, sdk.ReadTextFileRequest) (sdk.ReadTextFileResponse, error) {
	return sdk.ReadTextFileResponse{}, sdk.NewMethodNotFound(sdk.ClientMethodFsReadTextFile)
}

func (*turnClient) WriteTextFile(context.Context, sdk.WriteTextFileRequest) (sdk.WriteTextFileResponse, error) {
	return sdk.WriteTextFileResponse{}, sdk.NewMethodNotFound(sdk.ClientMethodFsWriteTextFile)
}

func (*turnClient) CreateTerminal(context.Context, sdk.CreateTerminalRequest) (sdk.CreateTerminalResponse, error) {
	return sdk.CreateTerminalResponse{}, sdk.NewMethodNotFound(sdk.ClientMethodTerminalCreate)
}

func (*turnClient) KillTerminal(context.Context, sdk.KillTerminalRequest) (sdk.KillTerminalResponse, error) {
	return sdk.KillTerminalResponse{}, sdk.NewMethodNotFound(sdk.ClientMethodTerminalKill)
}

func (*turnClient) TerminalOutput(context.Context, sdk.TerminalOutputRequest) (sdk.TerminalOutputResponse, error) {
	return sdk.TerminalOutputResponse{}, sdk.NewMethodNotFound(sdk.ClientMethodTerminalOutput)
}

func (*turnClient) ReleaseTerminal(context.Context, sdk.ReleaseTerminalRequest) (sdk.ReleaseTerminalResponse, error) {
	return sdk.ReleaseTerminalResponse{}, sdk.NewMethodNotFound(sdk.ClientMethodTerminalRelease)
}

func (*turnClient) WaitForTerminalExit(context.Context, sdk.WaitForTerminalExitRequest) (sdk.WaitForTerminalExitResponse, error) {
	return sdk.WaitForTerminalExitResponse{}, sdk.NewMethodNotFound(sdk.ClientMethodTerminalWaitForExit)
}

func (*turnClient) CreateElicitation(context.Context, sdk.CreateElicitationRequest) (sdk.CreateElicitationResponse, error) {
	return sdk.CreateElicitationResponse{}, sdk.NewMethodNotFound(sdk.ClientMethodElicitationCreate)
}

func (*turnClient) CompleteElicitation(context.Context, sdk.CompleteElicitationNotification) error {
	return nil
}
