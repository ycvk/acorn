package api

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"regexp"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/ycvk/acorn/core"
	"github.com/ycvk/acorn/runtime"
)

var ErrClientProjectionFailed = errors.New("client projection failed")

// ErrInvalidRequest is an owner request a service refuses as given, such as a
// message with neither text nor files.
var ErrInvalidRequest = errors.New("invalid request")

// clientIDPattern is the form of the id a client gives a message it sends.
var clientIDPattern = regexp.MustCompile(`^[A-Za-z0-9_-]{1,64}$`)

// ValidClientID checks the id a client gives a message it sends.
func ValidClientID(clientID string) error {
	if !clientIDPattern.MatchString(clientID) {
		return fmt.Errorf("%w: client_id must be 1 to 64 letters, digits, '-' or '_'", ErrInvalidRequest)
	}
	return nil
}

// projectionError wraps a format string into ErrClientProjectionFailed.
func projectionError(format string, args ...any) error {
	return fmt.Errorf("%w: %s", ErrClientProjectionFailed, fmt.Sprintf(format, args...))
}

func projectRunStatus(status core.RunStatus) (string, error) {
	switch status {
	case core.RunStatusRunning:
		return "running", nil
	case core.RunStatusSucceeded:
		return "completed", nil
	case core.RunStatusInterrupted:
		return "interrupted", nil
	case core.RunStatusFailed:
		return "failed", nil
	default:
		return "", projectionError("unknown run status %q", status)
	}
}

// Run is a user-facing run DTO.
type Run struct {
	ID          string
	ThreadID    string
	Status      string
	CreatedAt   time.Time
	CompletedAt time.Time
}

// RunService owns run lifecycle: sending the owner's messages, creating runs
// against a thread, probing run terminality, and interrupting in-flight runs.
// It drives the executor, and executes the run the store starts on owner
// messages that waited for a run to end.
type RunService struct {
	store      core.SessionStore
	threads    *ThreadService
	executeRun func(context.Context, core.ExecuteRequest, core.StreamSink) (*runtime.Result, error)
	controller *runtime.RunController
	resumer    runResumer
}

// NewRunService constructs a RunService backed by the given store, executor
// factory, and run controller.
func NewRunService(store core.SessionStore, threads *ThreadService, executeRun func(context.Context, core.ExecuteRequest, core.StreamSink) (*runtime.Result, error), controller *runtime.RunController) *RunService {
	return &RunService{
		store:      store,
		threads:    threads,
		executeRun: executeRun,
		controller: controller,
	}
}

// WithResumer makes runs that settle as interrupted resume as soon as their
// pending actions are already decided.
func (s *RunService) WithResumer(resumer runResumer) *RunService {
	s.resumer = resumer
	return s
}

func (s *RunService) GetRun(ctx context.Context, runID string) (*Run, error) {
	record, err := s.store.LoadRun(ctx, runID)
	if err != nil {
		return nil, err
	}
	run, err := projectRun(*record)
	if err != nil {
		return nil, err
	}
	return &run, nil
}

func (s *RunService) InterruptRun(ctx context.Context, runID string) error {
	return s.controller.Interrupt(runID)
}

// SentMessage is the run that takes an owner message: the run started on it,
// or the thread's run still going, which the message waits for (Queued).
// Repeat says the message was sent before under its client id; Run is then
// the run it went to.
type SentMessage struct {
	Run    Run
	Queued *QueuedMessage
	Repeat bool
}

// SendMessage sends the owner's message in the thread. While a run of the
// thread runs or waits for the owner, the message waits for it: the run takes
// it before its next model call, or the run that starts when it ends does.
// Otherwise a run starts on it, after the messages still waiting there.
// fileIDs are files uploaded to the thread that the message sends. clientID
// is the client's id for the send: sent again under it, as when the answer
// was lost, the message is not written twice and the answer is the first
// send's (Repeat).
func (s *RunService) SendMessage(ctx context.Context, threadID, input string, fileIDs []string, clientID string) (*SentMessage, error) {
	threadID = strings.TrimSpace(threadID)
	input = strings.TrimSpace(input)
	if input == "" && len(fileIDs) == 0 {
		return nil, fmt.Errorf("%w: input or file_ids is required", ErrInvalidRequest)
	}
	if err := ValidClientID(clientID); err != nil {
		return nil, err
	}
	if len(fileIDs) > 0 {
		sent, err := s.store.OwnerMessageSent(ctx, threadID, clientID)
		if err != nil {
			return nil, err
		}
		// A repeat's files went with its message.
		if !sent {
			if err := s.threads.unsentFiles(ctx, threadID, fileIDs); err != nil {
				return nil, err
			}
		}
	}
	sent, err := s.store.SendOwnerMessage(ctx, core.OwnerMessage{SessionID: threadID, Content: input, FileIDs: fileIDs, RunID: core.NewRunID(), ClientID: clientID, Title: generatedThreadTitle(input)})
	if err != nil {
		return nil, err
	}
	if sent.Started != nil {
		run, err := s.launch(ctx, sent.Started.ExecuteRequest())
		if err != nil {
			return nil, err
		}
		return &SentMessage{Run: *run, Repeat: sent.Repeat}, nil
	}
	run, err := s.GetRun(ctx, sent.RunID)
	if err != nil {
		return nil, err
	}
	if sent.Queued == nil {
		return &SentMessage{Run: *run, Repeat: sent.Repeat}, nil
	}
	files, err := s.threads.files.ThreadFiles(ctx, threadID)
	if err != nil {
		return nil, err
	}
	queued := queuedMessage(*sent.Queued, files)
	return &SentMessage{Run: *run, Queued: &queued, Repeat: sent.Repeat}, nil
}

// ContinueRun executes in the background a run the store started on owner
// messages that waited in its thread.
func (s *RunService) ContinueRun(ctx context.Context, req core.ExecuteRequest) {
	go s.executeRunAsync(context.WithoutCancel(ctx), req, newRunStartSignal())
}

// StartQueuedRuns starts a run in every thread whose owner messages wait
// with none of its runs going, as after a restart or after a run that
// failed before it ran. serve sweeps it with the decided runs.
func (s *RunService) StartQueuedRuns(ctx context.Context) error {
	threads, err := s.store.ListQueuedSessions(ctx)
	if err != nil {
		return err
	}
	var errs []error
	for _, threadID := range threads {
		start, err := s.store.StartQueuedRun(ctx, threadID, core.NewRunID())
		if err != nil {
			errs = append(errs, err)
			continue
		}
		if start != nil {
			s.ContinueRun(ctx, start.ExecuteRequest())
		}
	}
	return errors.Join(errs...)
}

// ResumeWake is what wakes a run that continues one the app cut off as it
// quit. Its input starts with core.ResumeMark: ResumeInput, which leaves the
// request to the conversation, or ResumeUnsentInput followed by the input of
// an agent's turn that never reached the agent.
const (
	ResumeWake  = "resume after the app quit"
	ResumeInput = core.ResumeMark + " The app quit while your previous run in this conversation was still working, and that run stopped halfway. " +
		"The app stopped the calls it was making and declined those still waiting for the owner's approval; the owner refused none of them, even where a call reads as refused by the user. " +
		"First find out what it left half done, such as files it was changing and the commands and jobs that were cut off (job lists them), then carry on with the owner's request from the conversation."
	ResumeUnsentInput = core.ResumeMark + " The app quit before your previous turn in this conversation reached you, so you never got its message. Here it is; carry it out.\n\n"
)

// ResumeCutRuns starts a run in every thread whose newest run Acorn cut off
// as it quit, run once as Acorn starts: when core.ResumesCutRun resumes it and
// no owner message waits for the thread. Runs a schedule started are left to
// the schedule, and sub-runs end with the run that delegated them. The run's
// input is resumeInput's.
func (s *RunService) ResumeCutRuns(ctx context.Context) error {
	return s.resumeRunsEndedBy(ctx, core.AbandonedRunError, core.ErrShuttingDown.Error())
}

// ResumeAbandonedRuns does so for the runs whose process stopped before they
// ended, as another process of the same database that was killed.
func (s *RunService) ResumeAbandonedRuns(ctx context.Context) error {
	return s.resumeRunsEndedBy(ctx, core.AbandonedRunError)
}

func (s *RunService) resumeRunsEndedBy(ctx context.Context, reasons ...string) error {
	threads, err := s.store.ThreadsEndedBy(ctx, reasons)
	if err != nil {
		return err
	}
	var errs []error
	for _, threadID := range threads {
		queued, err := s.store.ListQueuedMessages(ctx, threadID)
		if err != nil {
			errs = append(errs, err)
			continue
		}
		if len(queued) > 0 {
			continue
		}
		runs, err := s.store.LatestStartedRuns(ctx, threadID, core.MaxResumes)
		if err != nil {
			errs = append(errs, err)
			continue
		}
		if !core.ResumesCutRun(runs) {
			continue
		}
		input, fileIDs, err := s.resumeInput(ctx, threadID, runs)
		if err != nil {
			errs = append(errs, fmt.Errorf("resume thread %s: %w", threadID, err))
			continue
		}
		if _, err := s.CreateScheduledRun(ctx, threadID, input, ScheduledRun{Reason: ResumeWake, FileIDs: fileIDs}); err != nil {
			errs = append(errs, fmt.Errorf("resume thread %s: %w", threadID, err))
		}
	}
	return errors.Join(errs...)
}

// resumeInput is the input of the run that continues cut, the newest of
// threadID's runs, and the files the owner sent with it. The conversation holds cut's request, so the run is told to find
// it there, except in an agent's thread whose session never held cut's
// input, as a run without core.EventAgentPrompted tells: the agent's session
// holds only what it got and answered, so the run sends that input,
// as it is when cut continued earlier work and after ResumeUnsentInput when
// it was the owner's.
func (s *RunService) resumeInput(ctx context.Context, threadID string, runs []core.StartedRun) (string, []string, error) {
	cut := runs[0]
	thread, err := s.store.LoadSession(ctx, threadID)
	if err != nil {
		return "", nil, err
	}
	if thread.Agent == "" {
		return ResumeInput, nil, nil
	}
	events, err := s.store.LoadEvents(ctx, cut.RunID)
	if err != nil {
		return "", nil, err
	}
	if slices.ContainsFunc(events, func(event core.EventRecord) bool { return event.Kind == core.EventAgentPrompted }) {
		return ResumeInput, nil, nil
	}
	run, err := s.store.LoadRun(ctx, cut.RunID)
	if err != nil {
		return "", nil, err
	}
	input := run.Input
	if cut.Role != core.MessageRoleWake {
		input = ResumeUnsentInput + run.Input
	}
	if !strings.HasPrefix(input, ResumeUnsentInput) {
		return input, nil, nil
	}
	// The input is the owner's of the newest run they started.
	i := slices.IndexFunc(runs, func(r core.StartedRun) bool { return r.Role == core.MessageRoleUser })
	if i < 0 {
		return input, nil, nil
	}
	files, err := s.threads.runFiles(ctx, threadID, runs[i].RunID)
	return input, files, err
}

// ScheduledRun is a run Acorn starts itself: what woke it, the sources its
// input stands on and whose budget it uses.
type ScheduledRun struct {
	Reason     string
	SourceIDs  []string
	Autonomous bool
	// Standalone runs see their input alone, without the thread's history.
	Standalone bool
	// FileIDs are the files the owner sent with the input.
	FileIDs []string
	// Prepare runs once the run exists and before it is assembled, as
	// core.ExecuteRequest.Prepare.
	Prepare func(ctx context.Context, runID string) error
}

// CreateScheduledRun starts a scheduler input with explicit provenance and budget ownership.
func (s *RunService) CreateScheduledRun(ctx context.Context, threadID, input string, wake ScheduledRun) (*Run, error) {
	if strings.TrimSpace(wake.Reason) == "" {
		return nil, errors.New("scheduled run requires wake reason")
	}
	threadID = strings.TrimSpace(threadID)
	if strings.TrimSpace(input) == "" {
		return nil, fmt.Errorf("scheduled run in %s requires input", threadID)
	}
	message, err := s.threads.createWakeMessage(ctx, threadID, input)
	if err != nil {
		return nil, err
	}
	return s.startRun(ctx, threadID, message, wake.Reason, &wake)
}

// StartRun starts a run bound to message, an owner's message when scheduled
// is nil.
func (s *RunService) StartRun(ctx context.Context, message core.SessionMessageRecord, scheduled *ScheduledRun) (*Run, error) {
	var wake string
	if scheduled != nil {
		wake = scheduled.Reason
	}
	return s.startRun(ctx, message.SessionID, &message, wake, scheduled)
}

// startRun starts a run bound to message.
func (s *RunService) startRun(ctx context.Context, threadID string, message *core.SessionMessageRecord, wake string, scheduled *ScheduledRun) (*Run, error) {
	req := core.ExecuteRequest{
		RunID:          core.NewRunID(),
		SessionID:      threadID,
		TurnIndex:      message.TurnIndex,
		Input:          message.Content,
		BoundMessageID: message.ID,
		Wake:           wake,
	}
	if scheduled != nil {
		req.Prepare = scheduled.Prepare
		req.FileIDs = scheduled.FileIDs
		req.SourceIDs = append([]string(nil), scheduled.SourceIDs...)
		req.Autonomous = scheduled.Autonomous
		req.Standalone = scheduled.Standalone
	}
	return s.launch(ctx, req)
}

// launch executes req in the background and returns its run once it has
// started.
func (s *RunService) launch(ctx context.Context, req core.ExecuteRequest) (*Run, error) {
	started := newRunStartSignal()
	go s.executeRunAsync(context.WithoutCancel(ctx), req, started)

	select {
	case <-started.Started():
		return s.GetRun(ctx, req.RunID)
	case err := <-started.Failed():
		return nil, err
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

func projectRun(record core.RunRecord) (Run, error) {
	status, err := projectRunStatus(record.Status)
	if err != nil {
		return Run{}, err
	}
	run := Run{
		ID:        record.RunID,
		ThreadID:  record.SessionID,
		Status:    status,
		CreatedAt: record.CreatedAt,
	}
	if record.Status != core.RunStatusRunning {
		run.CompletedAt = record.FinishedAt
	}
	return run, nil
}

type clientRunStartSignal struct {
	started     chan struct{}
	failed      chan error
	closeOnce   sync.Once
	failureOnce sync.Once
	hasStarted  atomic.Bool
}

func newRunStartSignal() *clientRunStartSignal {
	return &clientRunStartSignal{
		started: make(chan struct{}),
		failed:  make(chan error, 1),
	}
}

func (s *clientRunStartSignal) Started() <-chan struct{} {
	return s.started
}

func (s *clientRunStartSignal) Failed() <-chan error {
	return s.failed
}

func (s *clientRunStartSignal) RunStarted() {
	s.hasStarted.Store(true)
	s.closeOnce.Do(func() { close(s.started) })
}

func (s *clientRunStartSignal) MarkFailed(err error) bool {
	if s.hasStarted.Load() {
		return false
	}
	s.failureOnce.Do(func() { s.failed <- err })
	return true
}

func reportClientBackgroundError(ctx context.Context, runID string, err error) {
	slog.Default().ErrorContext(ctx, "client background run failure was not persisted", "run_id", runID, "error", err)
}

func (s *RunService) executeRunAsync(ctx context.Context, req core.ExecuteRequest, started *clientRunStartSignal) {
	result, err := s.executeRun(ctx, req, runStartSignalSink(started))
	if err != nil {
		// A run the store created has its record whether or not it started.
		if started.MarkFailed(err) && !req.Created {
			return
		}
		if persistErr := s.recordStartedRunFailure(ctx, req.RunID, err); persistErr != nil {
			s.reportBackgroundRunFailure(ctx, req.RunID, err, persistErr)
		}
		return
	}
	if result.Status == core.RunStatusInterrupted && s.resumer != nil {
		if err := s.resumer.ResumeIfReady(ctx, req.RunID); err != nil {
			reportClientBackgroundError(ctx, req.RunID, err)
		}
	}
	if result.Next != nil {
		s.ContinueRun(ctx, *result.Next)
	}
}

// runStartSignalSink adapts a clientRunStartSignal into a core.StreamSink
// that fires RunStarted() when the RunStarted stream event is emitted.
func runStartSignalSink(started *clientRunStartSignal) core.StreamSink {
	return func(item core.StreamItem) error {
		if item.Kind == core.StreamKindRunStarted {
			started.RunStarted()
		}
		return nil
	}
}

func (s *RunService) reportBackgroundRunFailure(ctx context.Context, runID string, cause, persistErr error) {
	err := errors.Join(
		fmt.Errorf("client executor failed after run start: %w", cause),
		fmt.Errorf("record started client run failure: %w", persistErr),
	)
	reportClientBackgroundError(ctx, runID, err)
}

func (s *RunService) recordStartedRunFailure(ctx context.Context, runID string, cause error) error {
	record, err := s.store.LoadRun(ctx, runID)
	if err != nil {
		return err
	}
	if record.Status != core.RunStatusRunning {
		return nil
	}
	_, next, err := s.store.FinishRun(ctx, failedRunEnd(runID, cause))
	if err != nil {
		return fmt.Errorf("mark client run failed after background error: %w", err)
	}
	if next != nil {
		s.ContinueRun(ctx, next.ExecuteRequest())
	}
	return nil
}

// failedRunEnd fails runID with cause and starts the next run on owner
// messages that wait in its thread. A run refused because Acorn stops ends
// as one Acorn cut off, so the next start goes on with it.
func failedRunEnd(runID string, cause error) core.RunEnd {
	if errors.Is(cause, core.ErrShuttingDown) {
		cause = core.ErrShuttingDown
	}
	return core.RunEnd{RunID: runID, Status: core.RunStatusFailed, Error: cause.Error(), Event: "run.failed", Payload: map[string]any{"error": cause.Error()}, Next: core.NewRunID()}
}
