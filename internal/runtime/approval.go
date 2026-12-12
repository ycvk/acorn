package runtime

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/cloudwego/eino/schema"

	"github.com/cloudwego/eino/adk"
	einotool "github.com/cloudwego/eino/components/tool"
	"github.com/ycvk/acorn/internal/core"
	"github.com/ycvk/acorn/internal/local"
	"github.com/ycvk/acorn/internal/review"
	"github.com/ycvk/acorn/internal/tools"
)

const toolApprovalInterruptKind = "tool_approval"

// toolApprovalState is checkpointed with the interrupt so the resumed call can
// prove it executes exactly the arguments the owner approved.
type toolApprovalState struct {
	ActionID  string
	ToolName  string
	Arguments string
}

type approvalStore interface {
	CreatePendingAction(ctx context.Context, input core.PendingActionInput) (*core.PendingActionRecord, error)
	AppendEvent(ctx context.Context, runID, kind string, payload any) (core.EventRecord, error)
	LoadRun(ctx context.Context, runID string) (*core.RunRecord, error)
	SubRuns(ctx context.Context, parentRunID string) ([]core.SubRun, error)
}

// ApprovalDescriber says, in the owner's words, what a call the owner decides
// on does, for the approval the owner reads.
type ApprovalDescriber interface {
	DescribeApproval(ctx context.Context, toolName, arguments string) (string, error)
}

// ActionReviewer judges whether a call needs the owner's approval.
type ActionReviewer interface {
	Review(ctx context.Context, call review.Call) (review.Verdict, error)
}

// scriptFiles reads the agent's files, for the scripts a command runs, and
// resolves paths as the agent's tools do.
type scriptFiles interface {
	Resolve(base, path string) string
	ReadFile(ctx context.Context, req local.ReadRequest) (local.ReadResult, error)
}

// maxScriptBytes bounds the text of the scripts one command brings to
// review.
const maxScriptBytes = 32 << 10

// approvalMiddleware gates tool calls by the owner's rules and, for calls the
// rules leave open, by review. A gated call records a tool_approval pending
// action and interrupts; on resume an accepted call runs with the recorded
// arguments and a declined call returns a notice to the model instead. In a
// sub-run a gated call is refused: a sub-run cannot wait for the owner.
type approvalMiddleware struct {
	*adk.TypedBaseChatModelAgentMiddleware[*schema.AgenticMessage]
	rules    core.ApprovalRules
	reviewer ActionReviewer
	describe ApprovalDescriber
	store    approvalStore
	files    scriptFiles
	// workDir is where the run's commands start; files writes there and in
	// ownDir, Acorn's own directory, without asking.
	workDir string
	ownDir  string
	// decides are the tools besides files whose calls the owner decides on.
	decides map[string]OwnerDecision
	subRun  bool

	mu    sync.Mutex
	pages map[pageKey]review.Page
}

// pageKey names a bsk session.
type pageKey struct {
	session string
}

// approvalRequest is why a call waits for the owner and how to show it.
type approvalRequest struct {
	reason string
	// rule is the approval.require pattern the call matched.
	rule    string
	summary string
	verdict *review.Verdict
}

// newApprovalMiddleware builds the gate for one run. A nil reviewer leaves
// calls no rule settles to run unreviewed. files reads the scripts commands
// run; workDir is where the run's commands start and ownDir Acorn's own
// directory. decides are the tools besides files the owner decides on.
func newApprovalMiddleware(rules core.ApprovalRules, reviewer ActionReviewer, describe ApprovalDescriber, store approvalStore, files scriptFiles, workDir, ownDir string, decides map[string]OwnerDecision) (*approvalMiddleware, error) {
	if store == nil || describe == nil {
		return nil, errors.New("approval middleware requires a store and an approval describer")
	}
	for _, patterns := range [][]string{rules.Require, rules.Block, rules.Allow} {
		for i, p := range patterns {
			if _, err := path.Match(p, ""); err != nil {
				return nil, fmt.Errorf("approval pattern [%d] %q: %w", i, p, err)
			}
		}
	}
	return &approvalMiddleware{
		TypedBaseChatModelAgentMiddleware: &adk.TypedBaseChatModelAgentMiddleware[*schema.AgenticMessage]{},
		rules: core.ApprovalRules{
			Require: slices.Clone(rules.Require),
			Block:   slices.Clone(rules.Block),
			Allow:   slices.Clone(rules.Allow),
		},
		reviewer: reviewer,
		describe: describe,
		store:    store,
		files:    files,
		workDir:  workDir,
		ownDir:   ownDir,
		decides:  decides,
		pages:    map[pageKey]review.Page{},
	}, nil
}

func matchesAny(patterns []string, name string) bool {
	return matchingPattern(patterns, name) != ""
}

// matchingPattern is the first pattern that matches name, or "". It takes
// patterns newApprovalMiddleware already validated, so path.Match cannot fail
// on them.
func matchingPattern(patterns []string, name string) string {
	for _, p := range patterns {
		if ok, err := path.Match(p, name); err == nil && ok {
			return p
		}
	}
	return ""
}

// Why a call waits for the owner, as the owner reads it on the approval.
const (
	requireReason   = "这个工具在你的「每次等我批准」名单里"
	reviewReason    = "审查判断这一步需要你确认"
	loginFileReason = "这个文件会在你的 shell 启动时执行"
	outsideReason   = "这个文件在线程的工作目录之外"
	publishReason   = "这条命令会推送代码或改动 GitHub 上的内容"
)

// shellCheck returns the check of a shell call no rule settles: a command
// that pushes code or changes what is on GitHub waits for the owner, and
// the rest goes to review when it is on.
func (m *approvalMiddleware) shellCheck() func(context.Context, string) (*approvalRequest, error) {
	reviewed := m.review("shell")
	return func(ctx context.Context, args string) (*approvalRequest, error) {
		if command, _, ok := shellCall(args); ok && review.Publishes(command) {
			return &approvalRequest{reason: publishReason}, nil
		}
		if m.reviewer == nil {
			return nil, nil
		}
		return reviewed(ctx, args)
	}
}

// ownerDecides reports a tool whose calls wait for the owner unless
// approval.allow names it: files, which changes what every later command
// runs when it writes a file bash runs at login, and the tools of decides.
func (m *approvalMiddleware) ownerDecides(name string) bool {
	return name == "files" || m.decides[name] != nil
}

// writesSkill reports a tool that stores a revision of a skill: its text and
// files, or its retirement.
func writesSkill(name string) bool {
	return name == "skill_write" || name == "skill_import" || name == "skill_retire"
}

// reviewed are the tools whose effects can reach beyond the files the agent
// works on.
func reviewed(name string) bool {
	return name == "shell" || strings.HasPrefix(name, "mcp__")
}

func (m *approvalMiddleware) WrapInvokableToolCall(_ context.Context, endpoint adk.InvokableToolCallEndpoint, tCtx *adk.ToolContext) (adk.InvokableToolCallEndpoint, error) {
	// submit only hands the sub-run's result to the run that delegated it.
	if m.subRun && tCtx.Name == "submit" {
		return endpoint, nil
	}
	run := endpoint
	switch tCtx.Name {
	case "shell":
		run = m.observing(endpoint)
	case "delegate":
		run = m.delegating(endpoint)
	}
	required := matchingPattern(m.rules.Require, tCtx.Name)
	switch {
	case matchesAny(m.rules.Block, tCtx.Name):
		return func(context.Context, string, ...einotool.Option) (string, error) {
			return fmt.Sprintf("The owner's rules block %s (approval.block). Do not retry it; tell the owner what you wanted to do.", tCtx.Name), nil
		}, nil
	case required != "":
		return m.gated(run, tCtx, m.required(tCtx.Name, required)), nil
	case tCtx.Name == "shell" && !matchesAny(m.rules.Allow, tCtx.Name):
		return m.gated(run, tCtx, m.shellCheck()), nil
	case m.ownerDecides(tCtx.Name) && !matchesAny(m.rules.Allow, tCtx.Name):
		return m.gated(run, tCtx, m.ownerDecision(tCtx.Name)), nil
	case matchesAny(m.rules.Allow, tCtx.Name) || m.reviewer == nil || !reviewed(tCtx.Name):
		return run, nil
	default:
		return m.gated(run, tCtx, m.review(tCtx.Name)), nil
	}
}

// required returns the check for a tool the owner's rule sends to them. A
// skill write waits with what it would change in the stored skills.
func (m *approvalMiddleware) required(toolName, rule string) func(context.Context, string) (*approvalRequest, error) {
	return func(ctx context.Context, args string) (*approvalRequest, error) {
		request := &approvalRequest{reason: requireReason, rule: rule}
		if !writesSkill(toolName) {
			return request, nil
		}
		summary, err := m.describe.DescribeApproval(ctx, toolName, args)
		if err != nil {
			return nil, fmt.Errorf("describe %s for approval: %w", toolName, err)
		}
		request.summary = summary
		return request, nil
	}
}

// ownerDecision returns the check for a tool the owner decides on: a files
// call waits when it changes a file a shell runs as it starts or one outside
// the thread's directory and Acorn's own, a call of the tools of decides
// when its decision gives a reason.
func (m *approvalMiddleware) ownerDecision(toolName string) func(context.Context, string) (*approvalRequest, error) {
	return func(ctx context.Context, args string) (*approvalRequest, error) {
		if toolName != "files" {
			reason, summary, err := m.decides[toolName](ctx, args)
			if err != nil || reason == "" {
				return nil, err
			}
			return &approvalRequest{reason: reason, summary: summary}, nil
		}
		call, changes := filesChange(args)
		if !changes {
			return nil, nil
		}
		var reason string
		switch {
		case review.LoginFile(call.Path):
			reason = loginFileReason
		case m.outside(m.files.Resolve(m.workDir, call.Path)):
			reason = outsideReason
		default:
			return nil, nil
		}
		summary, err := m.describe.DescribeApproval(ctx, toolName, args)
		if err != nil {
			return nil, fmt.Errorf("describe %s for approval: %w", toolName, err)
		}
		return &approvalRequest{reason: reason, summary: summary}, nil
	}
}

// filesChange reads a files call that writes or edits a file. The tool
// rejects arguments it cannot read without touching a file.
func filesChange(args string) (tools.FilesInput, bool) {
	var call tools.FilesInput
	if err := json.Unmarshal([]byte(args), &call); err != nil {
		return tools.FilesInput{}, false
	}
	return call, call.Action != "read" && strings.TrimSpace(call.Path) != ""
}

// outside reports whether path lies outside the run's working directory and
// Acorn's own directory, symbolic links followed.
func (m *approvalMiddleware) outside(path string) bool {
	return !within(path, m.workDir) && !within(path, m.ownDir)
}

// within reports whether path is dir or under it, comparing the real paths
// of both: of path, its nearest ancestor that exists.
func within(path, dir string) bool {
	real, err := filepath.EvalSymlinks(dir)
	if err != nil {
		return false
	}
	rel, err := filepath.Rel(real, realPath(path))
	return err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}

// realPath resolves the symbolic links in path's nearest existing ancestor
// and keeps the rest as it is.
func realPath(path string) string {
	path = filepath.Clean(path)
	rest := ""
	for dir := path; ; dir = filepath.Dir(dir) {
		if real, err := filepath.EvalSymlinks(dir); err == nil {
			return filepath.Join(real, rest)
		}
		if parent := filepath.Dir(dir); parent == dir {
			return path
		}
		rest = filepath.Join(filepath.Base(dir), rest)
	}
}

// gated runs check on the first execution; a non-nil request interrupts for
// the owner's decision, nil runs the call.
func (m *approvalMiddleware) gated(endpoint adk.InvokableToolCallEndpoint, tCtx *adk.ToolContext, check func(context.Context, string) (*approvalRequest, error)) adk.InvokableToolCallEndpoint {
	return func(ctx context.Context, args string, opts ...einotool.Option) (string, error) {
		wasInterrupted, hasState, state := einotool.GetInterruptState[toolApprovalState](ctx)
		if !wasInterrupted {
			request, err := check(ctx, args)
			if err != nil {
				return "", err
			}
			if request == nil {
				return endpoint(ctx, args, opts...)
			}
			if m.subRun {
				return fmt.Sprintf("This %s call needs the owner's approval, which a sub-agent cannot ask for. Do not retry it; name what you wanted to do under limitations when you submit, so the agent that delegated to you can do it.", tCtx.Name), nil
			}
			return "", m.requestApproval(ctx, tCtx, args, *request)
		}
		if !hasState {
			return "", fmt.Errorf("tool approval resume for %s has no saved state", tCtx.Name)
		}
		if state.Arguments != args {
			return "", fmt.Errorf("tool approval %s: arguments changed between interrupt and resume", state.ActionID)
		}
		isTarget, hasData, data := einotool.GetResumeContext[map[string]any](ctx)
		if !isTarget {
			return "", einotool.StatefulInterrupt(ctx, approvalInterruptInfo(state), state)
		}
		if !hasData {
			return "", fmt.Errorf("tool approval %s resumed without a decision", state.ActionID)
		}
		decision, ok := data["action"].(string)
		if !ok {
			return "", fmt.Errorf("tool approval %s: decision has no action", state.ActionID)
		}
		switch decision {
		case "accept":
			return endpoint(ctx, args, opts...)
		case "decline":
			return fmt.Sprintf("The owner declined this %s call. Do not retry it; continue without it or ask the owner what to do instead.", tCtx.Name), nil
		default:
			return "", fmt.Errorf("tool approval %s: unsupported decision %q", state.ActionID, decision)
		}
	}
}

// review returns the check for a reviewed tool. A failed review needs the
// owner's approval and says so.
func (m *approvalMiddleware) review(toolName string) func(context.Context, string) (*approvalRequest, error) {
	return func(ctx context.Context, args string) (*approvalRequest, error) {
		calls, err := m.reviewCalls(ctx, toolName, args)
		if err != nil || len(calls) == 0 {
			return nil, err
		}
		verdicts := make([]review.Verdict, len(calls))
		errs := make([]error, len(calls))
		started := time.Now()
		var wg sync.WaitGroup
		for i, call := range calls {
			wg.Go(func() { verdicts[i], errs[i] = m.reviewer.Review(ctx, call) })
		}
		wg.Wait()
		var request *approvalRequest
		for i, call := range calls {
			v := verdicts[i]
			if errs[i] != nil {
				v = review.Verdict{NeedsApproval: true, Reasons: []string{"审查服务不可用"}}
			}
			if err := m.recordReview(ctx, toolName, call, v, errs[i], time.Since(started)); err != nil {
				return nil, err
			}
			if v.NeedsApproval && request == nil {
				request = &approvalRequest{
					reason:  reviewReason,
					summary: review.Describe(call) + " —— " + strings.Join(v.Reasons, "、"),
					verdict: &v,
				}
			}
		}
		return request, nil
	}
}

// reviewCalls turns a tool call into what review judges. Read-only shell
// commands need none; each bsk page action is judged with the page bsk last
// showed of its session, and any other part as the whole command, with the
// text of the files it runs as programs. An action review cannot place is
// judged without a page or a target, a command that may hide one is marked
// so, and so is one that runs a file review has no text of; all go to the
// owner.
func (m *approvalMiddleware) reviewCalls(ctx context.Context, toolName, args string) ([]review.Call, error) {
	owner, err := m.ownerRequest(ctx)
	if err != nil {
		return nil, err
	}
	if toolName != "shell" {
		return []review.Call{{OwnerRequest: owner, Tool: toolName, Arguments: args}}, nil
	}
	command, dir, ok := shellCall(args)
	if !ok {
		// The shell tool rejects the same arguments, so the call fails as a
		// tool result without running a command.
		return nil, nil
	}
	shell := review.ParseShell(command)
	if shell.ReadOnly {
		return nil, nil
	}
	var calls []review.Call
	known, err := m.pagesKnown(ctx)
	if err != nil {
		return nil, err
	}
	m.mu.Lock()
	for _, a := range shell.Actions() {
		var page review.Page
		target := ""
		if !a.Unsure && known {
			page = m.pages[pageKey{a.Session}]
			target = page.Refs[a.Ref]
			if a.Selector != "" {
				target = "CSS selector " + a.Selector
			}
		}
		action := a.Action
		value := a.Value
		if action == "press" {
			action, value = "press "+a.Value, ""
		}
		calls = append(calls, review.Call{OwnerRequest: owner, Browser: &review.BrowserAction{
			Action: action, Value: value, Target: target, URL: page.URL, Title: page.Title,
		}})
	}
	m.mu.Unlock()
	if shell.Other {
		start := m.files.Resolve(m.workDir, dir)
		call := review.Call{OwnerRequest: owner, Tool: "shell", Command: command, WorkDir: m.workDir, Dir: start, Hidden: shell.Hidden}
		if call.Scripts, call.Unread, err = m.scripts(ctx, shell.Runs, start); err != nil {
			return nil, err
		}
		calls = append(calls, call)
	}
	return calls, nil
}

// scripts reads the files a command that starts in dir runs as programs.
// unread names those that bring no text, each with why: the command's words
// do not say which file it is, it cannot be read, a shell,
// python or node is given one that is not text, or the texts together pass
// maxScriptBytes. A program named by its path that is not text is a compiled
// one and has none to bring.
func (m *approvalMiddleware) scripts(ctx context.Context, runs []review.Run, dir string) (scripts []review.Script, unread []string, err error) {
	left := maxScriptBytes
	read := map[string]bool{}
	for _, run := range runs {
		name := run.In(dir)
		switch {
		case run.Path == "":
			unread = append(unread, "the command does not say which file, or writes it itself")
			continue
		case read[name]:
			continue

		case left == 0:
			unread = append(unread, fmt.Sprintf("%s: the scripts are longer than %d bytes together", name, maxScriptBytes))
			continue
		}
		read[name] = true
		got, failed := m.files.ReadFile(ctx, local.ReadRequest{Path: name, MaxBytes: left})
		switch {
		case failed == nil && got.Truncated:
			unread = append(unread, fmt.Sprintf("%s: the scripts are longer than %d bytes together", name, maxScriptBytes))
		case failed == nil:
			scripts = append(scripts, review.Script{Path: got.Path, Text: got.Content})
			left -= len(got.Content)
		case ctx.Err() != nil:
			return nil, nil, fmt.Errorf("read script %s for review: %w", name, failed)
		case run.Program && errors.Is(failed, local.ErrNotText):
		default:
			unread = append(unread, name+": "+failed.Error())
		}
	}
	return scripts, unread, nil
}

// shellCall reads the command and the directory it starts in from shell
// arguments; ok is false when the command does not decode, which the shell
// tool rejects too. A dir that is not text is one the tool rejects as well.
func shellCall(args string) (command, dir string, ok bool) {
	var input struct {
		Command string `json:"command"`
		Dir     any    `json:"dir"`
	}
	if json.Unmarshal([]byte(args), &input) != nil {
		return "", "", false
	}
	if text, isText := input.Dir.(string); isText {
		dir = text
	}
	return input.Command, dir, true
}

// observing keeps what bsk showed of each session, so a later click on @eN
// is reviewed with the element's name and the page it is on. The memory
// holds only what bsk itself printed, in full, about one session: a page
// shown any other way, or a command that may have given a session new refs
// out of sight, leaves nothing to review a ref against.
func (m *approvalMiddleware) observing(endpoint adk.InvokableToolCallEndpoint) adk.InvokableToolCallEndpoint {
	return func(ctx context.Context, args string, opts ...einotool.Option) (string, error) {
		out, err := endpoint(ctx, args, opts...)
		if err != nil {
			return out, err
		}
		command, _, ok := shellCall(args)
		if !ok {
			// The shell tool rejected the arguments without running a command.
			return out, nil
		}
		// A failed call arrives as the tool error handler's text: it shows no
		// page, and its command may have run all the same.
		var result tools.ShellOutput
		if json.Valid([]byte(out)) {
			if err := json.Unmarshal([]byte(out), &result); err != nil {
				return "", fmt.Errorf("observe shell result: %w", err)
			}
		}
		shell := review.ParseShell(command)
		known, err := m.pagesKnown(ctx)
		if err != nil {
			return "", err
		}
		m.mu.Lock()
		defer m.mu.Unlock()
		switch key := (pageKey{shell.Shows}); {
		case !known:
			// Another run may give the browser's elements new names at any
			// moment, so what this one saw is no memory to review by.
			clear(m.pages)
		case shell.Moves:
			clear(m.pages)
		case shell.Shows == "":
			for _, a := range shell.Actions() {
				if page, seen := m.pages[pageKey{a.Session}]; seen && leaves(a) {
					page.URL = ""
					m.pages[pageKey{a.Session}] = page
				}
			}
		case result.ExitCode == nil || result.OutputTruncated:
			// The session may be past what the output holds: the command
			// still runs, or the middle of what it printed was left out.
			delete(m.pages, key)
		default:
			page, whole := shell.Page(result.Output)
			if !whole {
				delete(m.pages, key)
				break
			}
			m.pages[key] = m.pages[key].Shown(page, slices.ContainsFunc(shell.Actions(), leaves))
		}
		return out, nil
	}
}

// pagesKnown reports whether this run's page memory names the elements the
// browser has. A sub-run's never does, and neither does its parent's while a
// sub-run it delegated has not ended: each works the browser beside the
// other, and an observe in one renames the elements under the other. Page
// actions are then reviewed without a page, which asks the owner, and a
// sub-run cannot.
func (m *approvalMiddleware) pagesKnown(ctx context.Context) (bool, error) {
	if m.subRun {
		return false, nil
	}
	runID := core.CurrentRunID(ctx)
	if runID == "" {
		return false, errors.New("page memory needs the current run")
	}
	subs, err := m.store.SubRuns(ctx, runID)
	if err != nil {
		return false, fmt.Errorf("page memory: %w", err)
	}
	return !slices.ContainsFunc(subs, func(sub core.SubRun) bool {
		return sub.Status == core.RunStatusRunning || sub.Status == core.RunStatusInterrupted
	}), nil
}

// delegating drops the page memory once a delegate call ran: a sub-run it
// started may rename the browser's elements before this run looks again.
func (m *approvalMiddleware) delegating(endpoint adk.InvokableToolCallEndpoint) adk.InvokableToolCallEndpoint {
	return func(ctx context.Context, args string, opts ...einotool.Option) (string, error) {
		out, err := endpoint(ctx, args, opts...)
		m.mu.Lock()
		clear(m.pages)
		m.mu.Unlock()
		return out, err
	}
}

// leaves reports whether a page action may take its session to another page:
// a click, a key or a choice can, typing into a field does not.
func leaves(a review.BrowserCall) bool {
	return a.Action != "fill"
}

func (m *approvalMiddleware) ownerRequest(ctx context.Context) (string, error) {
	runID := core.CurrentRunID(ctx)
	if runID == "" {
		return "", errors.New("review requires a run id in context")
	}
	run, err := m.store.LoadRun(ctx, runID)
	if err != nil {
		return "", fmt.Errorf("load run for review: %w", err)
	}
	return run.Input, nil
}

func (m *approvalMiddleware) recordReview(ctx context.Context, toolName string, call review.Call, v review.Verdict, reviewErr error, took time.Duration) error {
	payload := map[string]any{
		"tool_name":      toolName,
		"summary":        review.Describe(call),
		"needs_approval": v.NeedsApproval,
		"reasons":        v.Reasons,
		"scores":         v.Scores,
		"model":          v.Model,
		"duration_ms":    took.Milliseconds(),
		"state":          review.State(call),
	}
	if len(call.Unread) > 0 {
		payload["unread_scripts"] = call.Unread
	}
	if reviewErr != nil {
		payload["error"] = reviewErr.Error()
	}
	if _, err := m.store.AppendEvent(ctx, core.CurrentRunID(ctx), "tool_review", payload); err != nil {
		return fmt.Errorf("append tool_review event: %w", err)
	}
	return nil
}

func (m *approvalMiddleware) requestApproval(ctx context.Context, tCtx *adk.ToolContext, args string, request approvalRequest) error {
	runID := core.CurrentRunID(ctx)
	if runID == "" {
		return errors.New("tool approval requires a run id in context")
	}
	state := toolApprovalState{
		ActionID:  core.NewActionID(),
		ToolName:  tCtx.Name,
		Arguments: args,
	}
	payload := map[string]any{
		"message":   fmt.Sprintf("%s wants to run with arguments:\n%s", tCtx.Name, args),
		"tool_name": tCtx.Name,
		"arguments": args,
	}
	if request.summary != "" {
		payload["summary"] = request.summary
		payload["message"] = request.summary
	}
	if request.verdict != nil {
		payload["review"] = request.verdict
	}
	if request.rule != "" {
		payload["rule"] = request.rule
	}
	payloadJSON, err := json.Marshal(payload)
	if err != nil {
		return fmt.Errorf("marshal tool approval payload: %w", err)
	}
	if _, err := m.store.CreatePendingAction(ctx, core.PendingActionInput{
		ActionID:    state.ActionID,
		RunID:       runID,
		Kind:        core.PendingActionKindToolApproval,
		Subject:     "Approve " + tCtx.Name,
		PayloadJSON: string(payloadJSON),
		Reason:      request.reason,
	}); err != nil {
		return err
	}
	if _, err := m.store.AppendEvent(ctx, runID, "tool_approval.pending", map[string]any{
		"action_id": state.ActionID,
		"tool_name": tCtx.Name,
		"arguments": args,
	}); err != nil {
		return fmt.Errorf("append tool_approval.pending event: %w", err)
	}
	return einotool.StatefulInterrupt(ctx, approvalInterruptInfo(state), state)
}

func approvalInterruptInfo(state toolApprovalState) map[string]any {
	return map[string]any{
		"kind":      toolApprovalInterruptKind,
		"action_id": state.ActionID,
		"tool_name": state.ToolName,
	}
}
