package api

import (
	"context"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/ycvk/acorn/internal/core"
	"github.com/ycvk/acorn/internal/oak/domain"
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
	views     threadViewStore
	stories   threadStoryStore
	subRuns   threadSubRunStore
	forgetter threadForgetter
	barrier   func(context.Context, core.MemoryExclusion, string) error
	// maxUploadBytes is the largest file the owner can send.
	maxUploadBytes int64
}

// threadSubRunStore reads the tasks the runs of a thread delegated.
type threadSubRunStore interface {
	SubRunsOf(ctx context.Context, parentRunIDs []string) (map[string][]core.SubRun, error)
}

// threadViewStore keeps the views runs showed in a thread and the actions
// the owner sends from them.
type threadViewStore interface {
	ThreadViews(ctx context.Context, sessionID string) ([]domain.ThreadView, error)
	ThreadView(ctx context.Context, sessionID, viewID string) (domain.ThreadView, error)
	SendViewAction(ctx context.Context, in domain.ViewActionWrite) (core.SessionMessageRecord, domain.ViewAction, error)
	PinThreadView(ctx context.Context, sessionID, viewID string) (domain.ThreadView, error)
	UnpinThreadView(ctx context.Context, sessionID, viewID string) (domain.ThreadView, error)
}

// threadStoryStore keeps the messages sent from stories on the briefing
// card, the owner's asks and the wake inputs of pieces, each in its story's
// conversation.
type threadStoryStore interface {
	NewsStory(ctx context.Context, id int64) (domain.NewsStory, error)
	BriefingStoryTitle(ctx context.Context, storyID int64) (string, error)
	SendStoryMessage(ctx context.Context, in domain.StoryMessageWrite) (core.SessionMessageRecord, error)
	WriteStoryPiece(ctx context.Context, in domain.StoryPieceWrite) (core.SessionMessageRecord, error)
}

// NewThreadService constructs a ThreadService backed by the given store and
// the files, views, story messages and delegated tasks of its threads.
// Deleting a thread forgets it through forgetter, then waits at barrier for
// the executions that saw it to stop. The owner sends files of at most
// maxUploadBytes.
func NewThreadService(store core.SessionStore, files core.ThreadFiles, views threadViewStore, stories threadStoryStore, subRuns threadSubRunStore, forgetter threadForgetter, barrier func(context.Context, core.MemoryExclusion, string) error, maxUploadBytes int64) (*ThreadService, error) {
	if store == nil || files == nil || views == nil || stories == nil || subRuns == nil || forgetter == nil || barrier == nil {
		return nil, errors.New("thread service: store, files, views, stories, sub-runs, forgetter and barrier are required")
	}
	if maxUploadBytes < 1 {
		return nil, errors.New("thread service: maxUploadBytes must be positive")
	}
	return &ThreadService{
		store:          store,
		files:          files,
		views:          views,
		stories:        stories,
		subRuns:        subRuns,
		forgetter:      forgetter,
		barrier:        barrier,
		maxUploadBytes: maxUploadBytes,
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

func (s *ThreadService) CreateThread(ctx context.Context, title string) (*Thread, error) {
	session, err := s.store.CreateSession(ctx, core.NewSessionID(), strings.TrimSpace(title))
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

// DeleteThread deletes a conversation and makes Acorn forget it: its messages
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
	compact := compactWhitespace(content)
	if compact == "" {
		return ""
	}
	if utf8.RuneCountInString(compact) <= generatedThreadTitleMaxRunes {
		return compact
	}
	runes := []rune(compact)
	return string(runes[:generatedThreadTitleMaxRunes]) + "..."
}

func (s *ThreadService) projectThread(record core.SessionRecord, latestRun *core.RunRecord) (Thread, error) {
	thread := Thread{
		ID:        record.SessionID,
		Title:     record.Title,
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
	runIDs := make([]string, 0, len(records))
	replied := map[string]bool{}
	for _, record := range records {
		if record.Role == "assistant" && record.RunID != "" {
			runIDs = append(runIDs, record.RunID)
			replied[record.RunID] = true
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
	views, err := s.views.ThreadViews(ctx, threadID)
	if err != nil {
		return nil, err
	}
	shown := map[string][]domain.ViewData{}
	for _, view := range views {
		shown[view.RunID] = append(shown[view.RunID], domain.ViewDataOf(view))
	}
	messages := make([]Message, 0, len(records))
	for _, record := range records {
		message, err := projectMessage(record)
		if err != nil {
			return nil, err
		}
		switch record.Role {
		case "assistant":
			if message.Steps, err = toolSteps(stepEvents[record.RunID]); err != nil {
				return nil, err
			}
			if message.Plan, err = latestPlan(stepEvents[record.RunID]); err != nil {
				return nil, err
			}
			message.Files = sent[record.RunID]
			message.Views = shown[record.RunID]
			message.SubRuns = projectSubRuns(delegated[record.RunID])
		case "user":
			message.Files = attached[record.ID]
		}
		messages = append(messages, message)
		if isRunInput(record) && !replied[record.RunID] && (len(sent[record.RunID]) > 0 || len(shown[record.RunID]) > 0) {
			messages = append(messages, unrepliedRunMessage(record, sent[record.RunID], shown[record.RunID]))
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

// unrepliedRunMessage is the assistant message of a run that sent the owner
// files or showed views but stored no reply, because it failed, was stopped
// or is still going. It has no text, takes the run id as its id, follows the
// run's input and is dated by the last thing the run handed over.
func unrepliedRunMessage(input core.SessionMessageRecord, files []ThreadFileInfo, views []domain.ViewData) Message {
	var last time.Time
	if len(files) > 0 {
		last = files[len(files)-1].CreatedAt
	}
	if len(views) > 0 && views[len(views)-1].CreatedAt.After(last) {
		last = views[len(views)-1].CreatedAt
	}
	return Message{
		ID:        input.RunID,
		ThreadID:  input.SessionID,
		Role:      "assistant",
		Content:   MessageContent{Type: "text"},
		CreatedAt: last,
		RunID:     input.RunID,
		Files:     files,
		Views:     views,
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

// maxMessageFiles caps the files one message sends.
const maxMessageFiles = 10

// unsentFiles checks that fileIDs name owner files of the thread no message
// has sent yet.
func (s *ThreadService) unsentFiles(ctx context.Context, threadID string, fileIDs []string) error {
	if len(fileIDs) > maxMessageFiles {
		return fmt.Errorf("%w: a message sends at most %d files", core.ErrInvalidThreadFile, maxMessageFiles)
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
	return clip(compactWhitespace(content), threadPreviewRunes)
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

// toolSteps folds a run's tool.call.* events into the calls it made, in the
// order they started, leaving out the plan and the calls that wrote it. Runs
// recorded before tool.call.started existed only have results, which become
// steps without a summary.
func toolSteps(events []core.EventRecord) ([]ToolStep, error) {
	steps := []ToolStep{}
	index := map[string]int{}
	for _, event := range events {
		if event.Kind == core.EventPlanUpdated || planToolCall(event) {
			continue
		}
		payload, ok := event.Payload.(map[string]any)
		if !ok {
			return nil, projectionError("tool call event payload must be object: run_id=%s sequence=%d", event.RunID, event.Sequence)
		}
		data, err := ProjectRunEventData(event.Kind, payload)
		if err != nil {
			return nil, err
		}
		call, ok := data.(ToolCallData)
		if !ok {
			return nil, projectionError("event %q is not a tool call: run_id=%s sequence=%d", event.Kind, event.RunID, event.Sequence)
		}
		position, seen := index[call.ToolCallID]
		if !seen {
			index[call.ToolCallID] = len(steps)
			position = len(steps)
			steps = append(steps, ToolStep{ToolName: call.ToolName, Outcome: ToolStepRunning})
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
	ID          string
	Title       string
	CreatedAt   time.Time
	UpdatedAt   time.Time
	LatestRunID string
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
	// Views are what the run behind an assistant message showed the owner.
	Views []domain.ViewData
	// SubRuns are the tasks the run behind an assistant message delegated.
	SubRuns []SubRunData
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

// ToolStep is one tool call behind an assistant message.
type ToolStep struct {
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

// PinView pins a view of the thread to the now page as a panel.
func (s *ThreadService) PinView(ctx context.Context, threadID, viewID string) (domain.ViewData, error) {
	view, err := s.views.PinThreadView(ctx, threadID, viewID)
	if err != nil {
		return domain.ViewData{}, err
	}
	return domain.ViewDataOf(view), nil
}

// UnpinView takes a view off the now page; it stays in its conversation.
func (s *ThreadService) UnpinView(ctx context.Context, threadID, viewID string) (domain.ViewData, error) {
	view, err := s.views.UnpinThreadView(ctx, threadID, viewID)
	if err != nil {
		return domain.ViewData{}, err
	}
	return domain.ViewDataOf(view), nil
}
