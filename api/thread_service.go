package api

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/ycvk/acorn/config"
	"github.com/ycvk/acorn/core"
)

// threadForgetter forgets a conversation the owner deletes.
type threadForgetter interface {
	ForgetThreadForOwner(ctx context.Context, threadID, title string) (core.MemoryForgotten, error)
}

// ThreadService owns thread and message CRUD: it reads/writes session records,
// derives thread state from the latest run, and projects stored messages into
// client-facing DTOs.
type ThreadService struct {
	store     core.SessionStore
	files     core.ThreadFiles
	subRuns   threadSubRunStore
	usage     threadUsageStore
	forgetter threadForgetter
	barrier   func(context.Context, core.MemoryExclusion, string) error
	// maxUploadBytes is the largest file the owner can send.
	maxUploadBytes int64
	// agents are the configured agents a thread can be opened with.
	agents []config.AgentConfig
}

// threadSubRunStore reads the tasks the runs of a thread delegated.
type threadSubRunStore interface {
	SubRunsOf(ctx context.Context, parentRunIDs []string) (map[string][]core.SubRun, error)
}

// NewThreadService constructs a ThreadService backed by the given store, the
// files and delegated tasks of its threads and what their agents used.
// Deleting a thread forgets it through forgetter, then waits at barrier for
// the executions that saw it to stop. The owner sends files of at most
// maxUploadBytes. A thread can be opened with one of agents.
func NewThreadService(store core.SessionStore, files core.ThreadFiles, subRuns threadSubRunStore, usage threadUsageStore, forgetter threadForgetter, barrier func(context.Context, core.MemoryExclusion, string) error, maxUploadBytes int64, agents []config.AgentConfig) (*ThreadService, error) {
	if store == nil || files == nil || subRuns == nil || usage == nil || forgetter == nil || barrier == nil {
		return nil, errors.New("thread service: store, files, sub-runs, usage, forgetter and barrier are required")
	}
	if maxUploadBytes < 1 {
		return nil, errors.New("thread service: maxUploadBytes must be positive")
	}
	return &ThreadService{
		store:          store,
		files:          files,
		subRuns:        subRuns,
		usage:          usage,
		forgetter:      forgetter,
		barrier:        barrier,
		maxUploadBytes: maxUploadBytes,
		agents:         slices.Clone(agents),
	}, nil
}

const generatedThreadTitleMaxRunes = 64

func (s *ThreadService) ListThreads(ctx context.Context, limit int) ([]Thread, error) {
	sessions, err := s.store.ListSessions(ctx, limit)
	if err != nil {
		return nil, err
	}
	sessionIDs := make([]string, 0, len(sessions))
	for _, session := range sessions {
		sessionIDs = append(sessionIDs, session.SessionID)
	}
	latestRuns, err := s.store.LoadLatestRunsForSessions(ctx, sessionIDs)
	if err != nil {
		return nil, err
	}
	replies, err := s.store.LoadLatestRepliesForSessions(ctx, sessionIDs)
	if err != nil {
		return nil, err
	}
	items := make([]Thread, 0, len(sessions))
	for _, session := range sessions {
		if strings.TrimSpace(session.Title) == "" {
			title, err := s.threadTitleFromRecentUserMessage(ctx, session.SessionID)
			if err != nil {
				return nil, err
			}
			session.Title = title
		}
		thread, err := s.projectThread(session, latestRuns[session.SessionID])
		if err != nil {
			return nil, err
		}
		if reply, ok := replies[session.SessionID]; ok {
			thread.Preview = threadPreview(reply.Content)
			thread.PreviewRole = reply.Role
		}
		items = append(items, thread)
	}
	return items, nil
}

// CreateThread starts a thread whose commands run in workDir, an existing
// absolute directory, or in the agent's own directory when workDir is empty.
// Its turns run on agent, one of the configured agents, or on the kernel's
// own runtime when agent is empty.
func (s *ThreadService) CreateThread(ctx context.Context, title, workDir, agent string) (*Thread, error) {
	if agent != "" && !slices.ContainsFunc(s.agents, func(a config.AgentConfig) bool { return a.Name == agent }) {
		return nil, fmt.Errorf("%w: %q", core.ErrUnknownAgent, agent)
	}
	if agent != "" && workDir == "" {
		return nil, fmt.Errorf("%w: a thread run by an agent needs a working directory", ErrInvalidRequest)
	}
	if workDir != "" {
		if err := requireDirectory(workDir); err != nil {
			return nil, err
		}
		workDir = filepath.Clean(workDir)
	}
	session, err := s.store.CreateSessionInDir(ctx, core.NewSessionID(), strings.TrimSpace(title), workDir, agent)
	if err != nil {
		return nil, err
	}
	thread, err := s.projectThread(*session, nil)
	if err != nil {
		return nil, err
	}
	return &thread, nil
}

func (s *ThreadService) GetThread(ctx context.Context, threadID string) (*Thread, error) {
	session, err := s.store.LoadSession(ctx, threadID)
	if err != nil {
		return nil, err
	}
	if strings.TrimSpace(session.Title) == "" {
		title, err := s.threadTitleFromRecentUserMessage(ctx, threadID)
		if err != nil {
			return nil, err
		}
		session.Title = title
	}
	latestRun, err := s.store.LoadLatestRunForSession(ctx, threadID)
	if err != nil {
		return nil, err
	}
	thread, err := s.projectThread(*session, latestRun)
	if err != nil {
		return nil, err
	}
	return &thread, nil
}

func (s *ThreadService) UpdateThread(ctx context.Context, threadID, title string) (*Thread, error) {
	if err := s.store.UpdateSessionTitle(ctx, threadID, strings.TrimSpace(title)); err != nil {
		return nil, err
	}
	return s.GetThread(ctx, threadID)
}

// SetThreadAgent switches who runs the thread's turns and clears any recorded
// agent session so the next turn opens a fresh session. Passing the thread's
// current agent resets its session without changing the executor.
func (s *ThreadService) SetThreadAgent(ctx context.Context, threadID, agent string) (*Thread, error) {
	if agent != "" && !slices.ContainsFunc(s.agents, func(a config.AgentConfig) bool { return a.Name == agent }) {
		return nil, fmt.Errorf("%w: %q", core.ErrUnknownAgent, agent)
	}
	session, err := s.store.LoadSession(ctx, threadID)
	if err != nil {
		return nil, err
	}
	if agent != "" && session.WorkDir == "" {
		return nil, fmt.Errorf("%w: a thread run by an agent needs a working directory", ErrInvalidRequest)
	}
	if err := s.store.SetSessionAgent(ctx, threadID, agent); err != nil {
		return nil, err
	}
	return s.GetThread(ctx, threadID)
}

// DeleteThread deletes a conversation and forgets it: its messages
// and tool results are excluded from memory before its records are removed. A
// thread whose latest run is still running is refused with core.ErrThreadBusy.
func (s *ThreadService) DeleteThread(ctx context.Context, threadID string) error {
	session, err := s.store.LoadSession(ctx, threadID)
	if err != nil {
		return err
	}
	latest, err := s.store.LoadLatestRunForSession(ctx, threadID)
	if err != nil {
		return err
	}
	if latest != nil && latest.Status == core.RunStatusRunning {
		return fmt.Errorf("%w: %s", core.ErrThreadBusy, threadID)
	}
	forgotten, err := s.forgetter.ForgetThreadForOwner(ctx, threadID, session.Title)
	if err != nil {
		return err
	}
	if err := s.barrier(ctx, forgotten.Exclusion, ""); err != nil {
		return err
	}
	return s.store.DeleteThread(ctx, threadID)
}

func (s *ThreadService) threadTitleFromRecentUserMessage(ctx context.Context, threadID string) (string, error) {
	records, err := s.store.ListSessionMessages(ctx, threadID, 20)
	if err != nil {
		return "", err
	}
	for _, record := range records {
		if record.Role != "user" {
			continue
		}
		title := generatedThreadTitle(record.Content)
		if title != "" {
			return title, nil
		}
	}
	return "", nil
}

func generatedThreadTitle(content string) string {
	compact := CompactWhitespace(content)
	if compact == "" {
		return ""
	}
	if utf8.RuneCountInString(compact) <= generatedThreadTitleMaxRunes {
		return compact
	}
	runes := []rune(compact)
	return string(runes[:generatedThreadTitleMaxRunes]) + "..."
}

// requireDirectory refuses a working directory that is not an existing
// absolute directory.
func requireDirectory(dir string) error {
	if !filepath.IsAbs(dir) {
		return fmt.Errorf("%w: work_dir must be an absolute path: %q", ErrInvalidRequest, dir)
	}
	info, err := os.Stat(dir)
	if err != nil {
		return fmt.Errorf("%w: work_dir: %w", ErrInvalidRequest, err)
	}
	if !info.IsDir() {
		return fmt.Errorf("%w: work_dir %s is not a directory", ErrInvalidRequest, dir)
	}
	return nil
}

func (s *ThreadService) projectThread(record core.SessionRecord, latestRun *core.RunRecord) (Thread, error) {
	thread := Thread{
		ID:        record.SessionID,
		Title:     record.Title,
		WorkDir:   record.WorkDir,
		Agent:     record.Agent,
		CreatedAt: record.CreatedAt,
		UpdatedAt: record.UpdatedAt,
		State:     "new",
	}
	if latestRun == nil {
		return thread, nil
	}
	state, err := projectRunStatus(latestRun.Status)
	if err != nil {
		return Thread{}, err
	}
	// A run the owner stopped is recorded as failed; its thread is not.
	if latestRun.Status == core.RunStatusFailed && latestRun.Error == core.ErrRunStopped.Error() {
		state = "stopped"
	}
	thread.LatestRunID = latestRun.RunID
	thread.State = state
	return thread, nil
}

func (s *ThreadService) ListMessages(ctx context.Context, threadID string, limit int) ([]Message, error) {
	if _, err := s.store.LoadSession(ctx, threadID); err != nil {
		return nil, err
	}
	records, err := s.store.ListSessionMessages(ctx, threadID, limit)
	if err != nil {
		return nil, err
	}
	// runIDs are the runs the messages belong to, and lastInput the last
	// message each run without a stored reply began from or took.
	runIDs := make([]string, 0, len(records))
	replied := map[string]bool{}
	lastInput := map[string]int64{}
	for _, record := range records {
		if record.RunID == "" {
			continue
		}
		switch {
		case record.Role == "assistant":
			replied[record.RunID] = true
			runIDs = append(runIDs, record.RunID)
		case isRunInput(record):
			lastInput[record.RunID] = record.ID
			runIDs = append(runIDs, record.RunID)
		}
	}
	stepEvents, err := s.store.LoadStepEvents(ctx, runIDs)
	if err != nil {
		return nil, err
	}
	delegated, err := s.subRuns.SubRunsOf(ctx, runIDs)
	if err != nil {
		return nil, err
	}
	files, err := s.files.ThreadFiles(ctx, threadID)
	if err != nil {
		return nil, err
	}
	sent, attached := map[string][]ThreadFileInfo{}, map[int64][]ThreadFileInfo{}
	for _, file := range files {
		switch {
		case file.Origin == core.ThreadFileFromAgent:
			sent[file.RunID] = append(sent[file.RunID], threadFileInfo(file))
		case file.MessageID > 0:
			attached[file.MessageID] = append(attached[file.MessageID], threadFileInfo(file))
		}
	}
	// describe fills the assistant message of a run with what the run did.
	describe := func(message *Message) error {
		events := stepEvents[message.RunID]
		var err error
		if message.Steps, err = toolSteps(events); err != nil {
			return err
		}
		if message.Plan, err = latestPlan(events); err != nil {
			return err
		}
		if message.Decisions, err = decisions(events); err != nil {
			return err
		}
		if message.RunError, err = runFailure(events); err != nil {
			return err
		}
		message.Files = sent[message.RunID]
		message.SubRuns = projectSubRuns(delegated[message.RunID])
		return nil
	}
	messages := make([]Message, 0, len(records))
	for _, record := range records {
		message, err := projectMessage(record)
		if err != nil {
			return nil, err
		}
		switch record.Role {
		case "assistant":
			if err := describe(&message); err != nil {
				return nil, err
			}
		case "user":
			message.Files = attached[record.ID]
		}
		messages = append(messages, message)
		if !isRunInput(record) || replied[record.RunID] || lastInput[record.RunID] != record.ID {
			continue
		}
		unreplied := UnrepliedRunMessage(record.SessionID, record.RunID, record.CreatedAt)
		if err := describe(&unreplied); err != nil {
			return nil, err
		}
		if events := stepEvents[record.RunID]; len(events) > 0 {
			unreplied.CreatedAt = events[len(events)-1].CreatedAt
		}
		if n := len(unreplied.Files); n > 0 && unreplied.Files[n-1].CreatedAt.After(unreplied.CreatedAt) {
			unreplied.CreatedAt = unreplied.Files[n-1].CreatedAt
		}
		if len(unreplied.Steps)+len(unreplied.Plan)+len(unreplied.Decisions)+len(unreplied.Files)+len(unreplied.SubRuns) > 0 || unreplied.RunError != "" {
			messages = append(messages, unreplied)
		}
	}
	return messages, nil
}

// QueuedMessages lists the owner messages that wait in the thread for its
// run, in the order they were sent.
func (s *ThreadService) QueuedMessages(ctx context.Context, threadID string) ([]QueuedMessage, error) {
	queued, err := s.store.ListQueuedMessages(ctx, threadID)
	if err != nil {
		return nil, err
	}
	files, err := s.files.ThreadFiles(ctx, threadID)
	if err != nil {
		return nil, err
	}
	out := make([]QueuedMessage, 0, len(queued))
	for _, message := range queued {
		out = append(out, queuedMessage(message, files))
	}
	return out, nil
}

// queuedMessage projects a waiting owner message with the thread files it sends.
func queuedMessage(message core.QueuedMessage, files []core.ThreadFile) QueuedMessage {
	out := QueuedMessage{ID: fmt.Sprintf("%d", message.ID), Text: message.Content, CreatedAt: message.CreatedAt}
	for _, file := range files {
		if slices.Contains(message.FileIDs, file.ID) {
			out.Files = append(out.Files, threadFileInfo(file))
		}
	}
	return out
}

func isRunInput(record core.SessionMessageRecord) bool {
	switch record.Role {
	case "user", core.MessageRoleWake:
		return record.RunID != ""
	}
	return false
}

// UnrepliedRunMessage is the assistant message, without text, of a run that
// stored no reply, because it failed, was stopped or is still going, and has
// something to show for itself: steps, a plan, what the owner decided, files
// it sent or why it failed. It takes the run id as its id, follows the run's
// input and is dated by the last thing the run did.
func UnrepliedRunMessage(threadID, runID string, at time.Time) Message {
	return Message{
		ID:        runID,
		ThreadID:  threadID,
		Role:      "assistant",
		Content:   MessageContent{Type: "text"},
		CreatedAt: at,
		RunID:     runID,
	}
}

func threadFileInfo(file core.ThreadFile) ThreadFileInfo {
	return ThreadFileInfo{ID: file.ID, Name: file.Name, MIMEType: file.MIME, SizeBytes: file.Size, Origin: file.Origin, CreatedAt: file.CreatedAt}
}

// UploadFile stores a file the owner sends in a thread as it reads content; a
// run sends it with the owner's message. A file larger than the upload limit
// fails with core.ErrThreadFileTooLarge.
func (s *ThreadService) UploadFile(ctx context.Context, threadID, name string, content io.Reader) (ThreadFileInfo, error) {
	file, err := s.files.SaveThreadFile(ctx, core.ThreadFileWrite{SessionID: threadID, Origin: core.ThreadFileFromOwner, Name: name, Content: content, MaxBytes: s.maxUploadBytes})
	if err != nil {
		return ThreadFileInfo{}, err
	}
	return threadFileInfo(file), nil
}

// OpenFile opens a file of a thread for reading.
func (s *ThreadService) OpenFile(ctx context.Context, threadID, fileID string) (core.ThreadFile, io.ReadCloser, error) {
	return s.files.OpenThreadFile(ctx, threadID, fileID)
}

// MaxUploadBytes is the largest file UploadFile takes.
func (s *ThreadService) MaxUploadBytes() int64 { return s.maxUploadBytes }

// runMessages is how many of a thread's newest messages runFiles looks for a
// run's among.
const runMessages = 200

// runFiles lists the files the owner sent with the messages runID started
// on.
func (s *ThreadService) runFiles(ctx context.Context, threadID, runID string) ([]string, error) {
	messages, err := s.store.ListSessionMessages(ctx, threadID, runMessages)
	if err != nil {
		return nil, err
	}
	files, err := s.files.ThreadFiles(ctx, threadID)
	if err != nil {
		return nil, err
	}
	var ids []string
	for _, message := range messages {
		if message.RunID != runID || message.Role != core.MessageRoleUser {
			continue
		}
		for _, file := range files {
			if file.MessageID == message.ID && file.Origin == core.ThreadFileFromOwner {
				ids = append(ids, file.ID)
			}
		}
	}
	return ids, nil
}

// MaxMessageFiles caps the files one message sends.
const MaxMessageFiles = 10

// unsentFiles checks that fileIDs name owner files of the thread no message
// has sent yet.
func (s *ThreadService) unsentFiles(ctx context.Context, threadID string, fileIDs []string) error {
	if len(fileIDs) > MaxMessageFiles {
		return fmt.Errorf("%w: a message sends at most %d files", core.ErrInvalidThreadFile, MaxMessageFiles)
	}
	files, err := s.files.ThreadFiles(ctx, threadID)
	if err != nil {
		return err
	}
	unsent := map[string]bool{}
	for _, file := range files {
		if file.Origin == core.ThreadFileFromOwner && file.MessageID == 0 {
			unsent[file.ID] = true
		}
	}
	for _, id := range fileIDs {
		if !unsent[id] {
			return fmt.Errorf("%w: %s is not a file sent to thread %s and waiting for a message", core.ErrInvalidThreadFile, id, threadID)
		}
		delete(unsent, id)
	}
	return nil
}

const threadPreviewRunes = 120

// threadPreview is the latest reply flattened to one short line.
func threadPreview(content string) string {
	return Clip(CompactWhitespace(content), threadPreviewRunes)
}

// latestPlan is the plan the last plan.updated among a run's step events
// wrote, nil when the run wrote none.
func latestPlan(events []core.EventRecord) ([]PlanStepData, error) {
	for _, event := range slices.Backward(events) {
		if event.Kind != core.EventPlanUpdated {
			continue
		}
		payload, ok := event.Payload.(map[string]any)
		if !ok {
			return nil, projectionError("plan event payload must be object: run_id=%s sequence=%d", event.RunID, event.Sequence)
		}
		return projectPlan(payload)
	}
	return nil, nil
}

// toolCall is the call a tool.call.* event of a run tells of; ok is false for
// other events and for calls of the plan tool, which reach clients as the
// plan itself.
func toolCall(event core.EventRecord) (ToolCallData, map[string]any, bool, error) {
	if !strings.HasPrefix(event.Kind, "tool.call.") || planToolCall(event) {
		return ToolCallData{}, nil, false, nil
	}
	payload, ok := event.Payload.(map[string]any)
	if !ok {
		return ToolCallData{}, nil, false, projectionError("tool call event payload must be object: run_id=%s sequence=%d", event.RunID, event.Sequence)
	}
	data, err := runEventData(event.Kind, payload)
	if err != nil {
		return ToolCallData{}, nil, false, err
	}
	call, ok := data.(ToolCallData)
	if !ok {
		return ToolCallData{}, nil, false, projectionError("event %q is not a tool call: run_id=%s sequence=%d", event.Kind, event.RunID, event.Sequence)
	}
	return call, payload, true, nil
}

// toolSteps folds a run's tool.call.* events into the calls it made, in the
// order they started, leaving out the calls that wrote the plan. Runs
// recorded before tool.call.started existed only have results, which become
// steps without a summary.
func toolSteps(events []core.EventRecord) ([]ToolStep, error) {
	steps := []ToolStep{}
	index := map[string]int{}
	for _, event := range events {
		call, _, ok, err := toolCall(event)
		if err != nil {
			return nil, err
		}
		if !ok {
			continue
		}
		position, seen := index[call.ToolCallID]
		if !seen {
			index[call.ToolCallID] = len(steps)
			position = len(steps)
			steps = append(steps, ToolStep{CallID: call.ToolCallID, ToolName: call.ToolName, Outcome: ToolStepRunning})
		}
		switch event.Kind {
		case "tool.call.started":
			steps[position].Summary = call.Summary
		case "tool.call.succeeded":
			steps[position].Outcome = ToolStepSucceeded
		case "tool.call.failed":
			steps[position].Outcome = ToolStepFailed
			steps[position].Error = call.Error
		}
	}
	return steps, nil
}

// maxStepOutputRunes bounds the arguments and the output StepOutput returns.
const maxStepOutputRunes = 20000

// StepOutput is a tool call of a run in full: what it was called with and
// what it returned, or the error it failed with. Truncated says the
// arguments or the output were longer than maxStepOutputRunes and were cut.
type StepOutput struct {
	Arguments string
	Output    string
	Error     string
	Truncated bool
}

// StepOutput reads a tool call of a run in full, for the owner who opens a
// step; a call the run did not make fails with core.ErrToolCallNotFound.
func (s *ThreadService) StepOutput(ctx context.Context, runID, callID string) (StepOutput, error) {
	events, err := s.store.LoadStepEvents(ctx, []string{runID})
	if err != nil {
		return StepOutput{}, err
	}
	var out StepOutput
	found := false
	for _, event := range events[runID] {
		call, payload, ok, err := toolCall(event)
		if err != nil {
			return StepOutput{}, err
		}
		if !ok || call.ToolCallID != callID {
			continue
		}
		found = true
		switch event.Kind {
		case "tool.call.started":
			out.Arguments = topLevelString(payload, "arguments")
		case "tool.call.succeeded":
			out.Output = topLevelString(payload, "output")
		case "tool.call.failed":
			out.Error = topLevelString(payload, "error")
		}
	}
	if !found {
		return StepOutput{}, fmt.Errorf("%w: %s in run %s", core.ErrToolCallNotFound, callID, runID)
	}
	for _, text := range []*string{&out.Arguments, &out.Output} {
		if runes := []rune(*text); len(runes) > maxStepOutputRunes {
			*text, out.Truncated = string(runes[:maxStepOutputRunes]), true
		}
	}
	return out, nil
}

// decisions folds what a run asked the owner and what they decided into the
// decisions made, in the order they were made. What still waits is left out:
// the pending actions list it.
func decisions(events []core.EventRecord) ([]Decision, error) {
	asked := map[string]Decision{}
	options := map[string][]core.PendingActionOption{}
	var decided []Decision
	for _, event := range events {
		kind, state, ok := strings.Cut(event.Kind, ".")
		if !ok || (state != "pending" && state != "decided") {
			continue
		}
		payload, ok := event.Payload.(map[string]any)
		if !ok {
			return nil, projectionError("%s event payload must be object: run_id=%s sequence=%d", event.Kind, event.RunID, event.Sequence)
		}
		data, err := runEventData(event.Kind, payload)
		if err != nil {
			return nil, err
		}
		var id string
		decision := Decision{Kind: kind, Unanswered: topLevelString(payload, "decision") == core.PendingActionUnanswered}
		switch data := data.(type) {
		case ToolApprovalData:
			id, decision.Subject, decision.Accepted = data.ActionID, data.ToolName, data.Decision == "accept"
		case OperatorQuestionData:
			id, decision.Subject, decision.Accepted, decision.Answer = data.ActionID, data.Question, data.Decision == core.OperatorQuestionDecisionAnswer, data.Answer
			if state == "pending" {
				options[id] = data.Options
			}
			for _, option := range options[id] {
				if option.ID == data.SelectedOptionID {
					decision.Answer = option.Label
				}
			}
		case ElicitationData:
			id, decision.Subject, decision.Accepted = data.ActionID, data.Message, data.Decision == "accept"
		default:
			return nil, projectionError("event %q is not a decision: run_id=%s sequence=%d", event.Kind, event.RunID, event.Sequence)
		}
		decision.ActionID = id
		if state == "pending" {
			asked[id] = decision
			continue
		}
		if decision.Subject == "" {
			decision.Subject = asked[id].Subject
		}
		if i := slices.IndexFunc(decided, func(d Decision) bool { return d.ActionID == id }); i >= 0 {
			decided[i] = decision
			continue
		}
		decided = append(decided, decision)
	}
	return decided, nil
}

// runFailure is why a run failed, from its run.failed event; empty for a run
// that did not fail.
func runFailure(events []core.EventRecord) (string, error) {
	for _, event := range slices.Backward(events) {
		if event.Kind != "run.failed" {
			continue
		}
		payload, ok := event.Payload.(map[string]any)
		if !ok {
			return "", projectionError("run.failed event payload must be object: run_id=%s sequence=%d", event.RunID, event.Sequence)
		}
		return topLevelString(payload, "error"), nil
	}
	return "", nil
}

// createWakeMessage records the input of a run Acorn starts itself (role
// wake) and returns the stored record (including its id and turn index) so the
// run can bind to that exact id.
func (s *ThreadService) createWakeMessage(ctx context.Context, threadID, content string) (*core.SessionMessageRecord, error) {
	if _, err := s.store.LoadSession(ctx, threadID); err != nil {
		return nil, err
	}
	turnIndex, err := s.store.NextSessionMessageTurnIndex(ctx, threadID)
	if err != nil {
		return nil, err
	}
	trimmed := strings.TrimSpace(content)
	record, err := s.store.AppendSessionMessage(ctx, threadID, turnIndex, core.MessageRoleWake, trimmed, "")
	if err != nil {
		return nil, err
	}
	if err := s.store.UpdateSessionTitleIfEmpty(ctx, threadID, generatedThreadTitle(trimmed)); err != nil {
		return nil, err
	}
	return record, nil
}

func projectMessage(record core.SessionMessageRecord) (Message, error) {
	switch record.Role {
	case "user", core.MessageRoleWake, "assistant", "system", "tool":
	default:
		return Message{}, projectionError("message %d has unsupported role %q", record.ID, record.Role)
	}
	return Message{
		ID:       fmt.Sprintf("%d", record.ID),
		ThreadID: record.SessionID,
		Role:     record.Role,
		Content: MessageContent{
			Type: "text",
			Text: record.Content,
		},
		CreatedAt: record.CreatedAt,
		RunID:     record.RunID,
	}, nil
}

// Thread is a user-facing thread DTO.
type Thread struct {
	ID    string
	Title string
	// WorkDir is where the thread's commands run; empty for a thread that
	// runs them in the agent's own directory.
	WorkDir string
	// Agent names the configured agent that runs the thread's turns; empty
	// for the kernel's own runtime.
	Agent       string
	CreatedAt   time.Time
	UpdatedAt   time.Time
	LatestRunID string
	// State is "new" for a thread with no run, and otherwise where its
	// latest run stands: "running", "interrupted", "completed", "failed",
	// or "stopped" for one the owner stopped.
	State       string
	Preview     string
	PreviewRole string
}

// Message is a user-facing message DTO.
type Message struct {
	ID        string
	ThreadID  string
	Role      string
	Content   MessageContent
	CreatedAt time.Time
	RunID     string
	Steps     []ToolStep
	// Plan is the latest plan the run behind an assistant message wrote.
	Plan []PlanStepData
	// Files are what an owner message sent, or what the run behind an
	// assistant message sent the owner.
	Files []ThreadFileInfo
	// SubRuns are the tasks the run behind an assistant message delegated.
	SubRuns []SubRunData
	// Decisions are what the owner decided for the run behind an assistant
	// message, in the order they decided.
	Decisions []Decision
	// RunError is why the run behind an assistant message failed, as
	// core.ErrRunStopped's text for a run the owner stopped; empty for a
	// run that did not fail.
	RunError string
}

// Decision is what the owner decided on something a run asked of them.
type Decision struct {
	ActionID string
	// Kind is the kind of pending action, as core.PendingActionKind.
	Kind string
	// Subject is what was asked: the tool of a call to approve, the
	// question, or an MCP server's message.
	Subject string
	// Accepted says the owner approved the call, answered the question or
	// accepted the request.
	Accepted bool
	// Answer is the owner's answer to a question: the label of the option
	// they chose, or their own words.
	Answer string
	// Unanswered says Acorn declined the action because its run stopped
	// waiting before the owner decided.
	Unanswered bool
}

// QueuedMessage is an owner message that waits for the thread's run.
type QueuedMessage struct {
	ID        string
	Text      string
	CreatedAt time.Time
	Files     []ThreadFileInfo
}

// ThreadFileInfo describes a file in a thread.
type ThreadFileInfo struct {
	ID        string
	Name      string
	MIMEType  string
	SizeBytes int64
	Origin    string
	CreatedAt time.Time
}

// ToolStep is one tool call behind an assistant message; StepOutput reads
// it in full by CallID.
type ToolStep struct {
	CallID   string
	ToolName string
	Summary  string
	Outcome  string
	Error    string
}

const (
	ToolStepRunning   = "running"
	ToolStepSucceeded = "succeeded"
	ToolStepFailed    = "failed"
)

// MessageContent holds the content of a message.
type MessageContent struct {
	Type string
	Text string
}
