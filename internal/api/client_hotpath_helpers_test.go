package api

import (
	"context"
	"errors"
	"fmt"
	"io"
	"strings"
	"time"

	"github.com/ycvk/acorn/internal/core"
	"github.com/ycvk/acorn/internal/oak/domain"
	"github.com/ycvk/acorn/internal/runtime"
)

var errUnexpectedClientStoreCall = errors.New("unexpected client hot-path store call")

// hotPathFixture is what the hot-path store holds and what the services
// asked it.
type hotPathFixture struct {
	thread    Thread
	message   Message
	run       Run
	events    []RunEvent
	artifacts []ArtifactSummary
	err       error

	eventBatches              []*RunEventBatch
	loadEventCalls            int
	lastAfterSeq              int64
	statusChecks              int
	terminalAfterStatusChecks int
	createThreadTitle         string
	updateThreadID            string
	updateThreadTitle         string
	deleteThreadID            string
	createMessageThreadID     string
	createMessageContent      string
	createRunThreadID         string
	createRunRequest          core.ExecuteRequest
}

type hotPathStore struct {
	unimplementedStore
	stub *hotPathFixture
}

type noThreadMemory struct{}

func (noThreadMemory) ForgetThreadForOwner(context.Context, string, string) (core.MemoryForgotten, error) {
	return core.MemoryForgotten{}, nil
}

func noForgetBarrier(context.Context, core.MemoryExclusion, string) error { return nil }

// noThreadFiles is a thread file store holding no files.
type noThreadFiles struct{}

func (noThreadFiles) SaveThreadFile(context.Context, core.ThreadFileWrite) (core.ThreadFile, error) {
	return core.ThreadFile{}, errors.New("no thread files in this test")
}

func (noThreadFiles) ThreadFiles(context.Context, string) ([]core.ThreadFile, error) {
	return nil, nil
}

func (noThreadFiles) OpenThreadFile(_ context.Context, _, fileID string) (core.ThreadFile, io.ReadCloser, error) {
	return core.ThreadFile{}, nil, fmt.Errorf("%w: %s", core.ErrThreadFileNotFound, fileID)
}

func (noThreadFiles) OwnerThreadFileIDs(context.Context) ([]string, error) { return nil, nil }

// noThreadViews is a thread view store holding no views.
type noThreadViews struct{}

func (noThreadViews) ThreadViews(context.Context, string) ([]domain.ThreadView, error) {
	return nil, nil
}

func (noThreadViews) ThreadView(_ context.Context, _, viewID string) (domain.ThreadView, error) {
	return domain.ThreadView{}, fmt.Errorf("%w: %s", domain.ErrThreadViewNotFound, viewID)
}

func (noThreadViews) SendViewAction(context.Context, domain.ViewActionWrite) (core.SessionMessageRecord, domain.ViewAction, error) {
	return core.SessionMessageRecord{}, domain.ViewAction{}, errors.New("no thread views in this test")
}

func (noThreadViews) PinThreadView(_ context.Context, _, viewID string) (domain.ThreadView, error) {
	return domain.ThreadView{}, fmt.Errorf("%w: %s", domain.ErrThreadViewNotFound, viewID)
}

func (noThreadViews) UnpinThreadView(_ context.Context, _, viewID string) (domain.ThreadView, error) {
	return domain.ThreadView{}, fmt.Errorf("%w: %s", domain.ErrThreadViewNotFound, viewID)
}

type noStories struct{}

func (noStories) NewsStory(_ context.Context, id int64) (domain.NewsStory, error) {
	return domain.NewsStory{}, fmt.Errorf("%w: %d", domain.ErrNewsStoryNotFound, id)
}

func (noStories) BriefingStoryTitle(context.Context, int64) (string, error) { return "", nil }

func (noStories) SendStoryMessage(context.Context, domain.StoryMessageWrite) (core.SessionMessageRecord, error) {
	return core.SessionMessageRecord{}, errors.New("no stories in this test")
}

func (noStories) WriteStoryPiece(context.Context, domain.StoryPieceWrite) (core.SessionMessageRecord, error) {
	return core.SessionMessageRecord{}, errors.New("no stories in this test")
}

type noSubRuns struct{}

func (noSubRuns) SubRunsOf(context.Context, []string) (map[string][]core.SubRun, error) {
	return map[string][]core.SubRun{}, nil
}

func newClientHotPathServices(stub *hotPathFixture) (*ThreadService, *RunService, *EventService) {
	store := &hotPathStore{stub: stub}
	threads, err := NewThreadService(store, noThreadFiles{}, noThreadViews{}, noStories{}, noSubRuns{}, noThreadMemory{}, noForgetBarrier, 1<<20)
	if err != nil {
		panic(err)
	}
	controller := runtime.NewRunController()
	if _, err := controller.Register(clientHotPathRunID(stub), func(error) {}); err != nil {
		panic(err)
	}
	runs := NewRunService(store, threads, stub.executeRun, controller)
	events := NewEventService(store, store)
	return threads, runs, events
}

func clientHotPathRunID(stub *hotPathFixture) string {
	if stub != nil && strings.TrimSpace(stub.run.ID) != "" {
		return strings.TrimSpace(stub.run.ID)
	}
	return "run_1"
}

func (s *hotPathFixture) executeRun(_ context.Context, req core.ExecuteRequest, sink core.StreamSink) (*runtime.Result, error) {
	if s != nil && s.err != nil {
		return nil, s.err
	}
	if s != nil {
		s.createRunThreadID = req.SessionID
		s.createRunRequest = req
		if strings.TrimSpace(s.run.ID) == "" {
			s.run = Run{
				ID:        req.RunID,
				ThreadID:  req.SessionID,
				Status:    "running",
				CreatedAt: time.Date(2026, 5, 2, 10, 3, 0, 0, time.UTC),
			}
		}
	}
	if sink != nil {
		if err := sink(core.StreamItem{RunID: req.RunID, Kind: core.StreamKindRunStarted}); err != nil {
			return nil, err
		}
	}
	return &runtime.Result{RunID: req.RunID, Status: core.RunStatusRunning}, nil
}

func (s *hotPathStore) stubOrErr() (*hotPathFixture, error) {
	if s == nil || s.stub == nil {
		return nil, errUnexpectedClientStoreCall
	}
	if s.stub.err != nil {
		return nil, s.stub.err
	}
	return s.stub, nil
}

func (s *hotPathStore) sessionRecord() core.SessionRecord {
	stub := s.stub
	return core.SessionRecord{
		SessionID: strings.TrimSpace(stub.thread.ID),
		Title:     strings.TrimSpace(stub.thread.Title),
		CreatedAt: stub.thread.CreatedAt,
		UpdatedAt: stub.thread.UpdatedAt,
	}
}

func (s *hotPathStore) messageRecord() *core.SessionMessageRecord {
	stub := s.stub
	if stub == nil || strings.TrimSpace(stub.message.ThreadID) == "" && strings.TrimSpace(stub.message.Content.Text) == "" {
		return nil
	}
	id := int64(7)
	if strings.TrimSpace(stub.message.ID) != "" {
		id = 7
	}
	return &core.SessionMessageRecord{
		ID:        id,
		SessionID: strings.TrimSpace(stub.message.ThreadID),
		TurnIndex: 1,
		Role:      strings.TrimSpace(stub.message.Role),
		Content:   strings.TrimSpace(stub.message.Content.Text),
		RunID:     strings.TrimSpace(stub.message.RunID),
		CreatedAt: stub.message.CreatedAt,
	}
}

func (s *hotPathStore) runRecord(runID string) *core.RunRecord {
	stub := s.stub
	if stub == nil {
		return nil
	}
	id := strings.TrimSpace(stub.run.ID)
	if id == "" {
		id = strings.TrimSpace(runID)
	}
	if id == "" {
		id = "run_1"
	}
	sessionID := strings.TrimSpace(stub.run.ThreadID)
	if sessionID == "" {
		sessionID = strings.TrimSpace(stub.thread.ID)
	}
	if sessionID == "" {
		sessionID = "thread_1"
	}
	status := core.RunStatusRunning
	switch strings.TrimSpace(stub.run.Status) {
	case "completed":
		status = core.RunStatusSucceeded
	case "interrupted":
		status = core.RunStatusInterrupted
	case "failed":
		status = core.RunStatusFailed
	case "running", "":
		status = core.RunStatusRunning
	}
	if stub.terminalAfterStatusChecks > 0 {
		stub.statusChecks++
		if stub.statusChecks >= stub.terminalAfterStatusChecks {
			status = core.RunStatusSucceeded
		}
	}
	return &core.RunRecord{
		RunID:      id,
		SessionID:  sessionID,
		TurnIndex:  1,
		Status:     status,
		Input:      strings.TrimSpace(stub.message.Content.Text),
		Output:     "",
		Error:      "",
		CreatedAt:  stub.run.CreatedAt,
		FinishedAt: stub.run.CompletedAt,
	}
}

func eventRecordFromRunEvent(item RunEvent) core.EventRecord {
	payload := map[string]any{}
	switch item.Type {
	case "run.started":
		if data, ok := item.Data.(RunStartedData); ok {
			payload["input"] = data.Input
		}
	case "assistant.delta":
		if data, ok := item.Data.(AssistantDeltaData); ok {
			payload["assistant_delta"] = data.AssistantDelta
		}
	case "run.completed":
		if data, ok := item.Data.(RunCompletedData); ok {
			payload["message"] = data.Message
		}
	case "run.failed":
		if data, ok := item.Data.(RunFailedData); ok {
			payload["error"] = data.Error
		}
	case "run.interrupted":
		if data, ok := item.Data.(RunInterruptedData); ok {
			payload["interrupt"] = data.Interrupt
		}
	case "run.resume_requested":
		if data, ok := item.Data.(RunResumeRequestedData); ok {
			payload["targets"] = data.Targets
		}
	default:
		if raw, ok := item.Data.(map[string]any); ok {
			payload = raw
		}
	}
	return core.EventRecord{
		Sequence:  item.Seq,
		RunID:     item.RunID,
		Kind:      item.Type,
		Payload:   payload,
		CreatedAt: item.TS,
	}
}

func artifactRecordFromSummary(item ArtifactSummary) core.ArtifactRecord {
	return core.ArtifactRecord{
		ArtifactID:          item.ArtifactID,
		RunID:               item.RunID,
		SessionID:           item.SessionID,
		SourceToolResultRef: item.SourceToolResultRef,
		Kind:                item.Kind,
		Title:               item.Title,
		MIMEType:            item.MIMEType,
		SizeBytes:           item.SizeBytes,
		SHA256:              item.SHA256,
		CreatedAt:           item.CreatedAt,
	}
}
