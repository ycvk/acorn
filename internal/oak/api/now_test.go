package api

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"testing"
	"time"

	kernel "github.com/ycvk/acorn/internal/api"
	"github.com/ycvk/acorn/internal/core"
	"github.com/ycvk/acorn/internal/oak/domain"
)

var nowTestTime = time.Date(2026, 10, 11, 8, 0, 0, 0, time.UTC)

type nowStoreFake struct {
	commitments []domain.Commitment
	occurrences []domain.CommitmentOccurrence
	concerns    []domain.MemoryConcern
	watches     []domain.Watch
	settled     []domain.CommitmentSettlement
	settleErr   error
	briefing    domain.RoutineOutput
	routine     string
	panels      []domain.Panel
	stories     map[string][]domain.BriefingStory
	reactions   map[int64]domain.StoryReaction
	goals       []domain.Goal
	followUps   []domain.FollowUp
	sessions    map[string]string
	ended       []domain.Goal
	endErr      error
	cancelled   []int64
	cancelErr   error
}

func (f *nowStoreFake) ActiveGoals(context.Context) ([]domain.Goal, error) {
	return f.goals, nil
}

func (f *nowStoreFake) EndGoal(_ context.Context, id int64, state, result, endRunID string, now time.Time) (domain.Goal, error) {
	g := domain.Goal{ID: id, State: state, Result: result, EndRunID: endRunID, UpdatedAt: now}
	f.ended = append(f.ended, g)
	return g, f.endErr
}

func (f *nowStoreFake) WaitingFollowUps(_ context.Context, sessionID string) ([]domain.FollowUp, error) {
	if sessionID != "" {
		return nil, fmt.Errorf("the now page lists the follow-ups of every conversation, got %q", sessionID)
	}
	return f.followUps, nil
}

func (f *nowStoreFake) CancelFollowUp(_ context.Context, sessionID string, id int64, _ time.Time) error {
	if sessionID != "" {
		return fmt.Errorf("the owner cancels a follow-up of any conversation, got %q", sessionID)
	}
	f.cancelled = append(f.cancelled, id)
	return f.cancelErr
}

func (f *nowStoreFake) LoadSession(_ context.Context, sessionID string) (*core.SessionRecord, error) {
	title, ok := f.sessions[sessionID]
	if !ok {
		return nil, fmt.Errorf("%w: %s", core.ErrSessionNotFound, sessionID)
	}
	return &core.SessionRecord{SessionID: sessionID, Title: title}, nil
}

func (f *nowStoreFake) BriefingStories(_ context.Context, runID string) ([]domain.BriefingStory, error) {
	return f.stories[runID], nil
}

func (f *nowStoreFake) ReactToNewsStory(_ context.Context, storyID int64, reaction domain.NewsReaction, deviceID string, at time.Time) error {
	if storyID != 41 {
		return fmt.Errorf("%w: %d", domain.ErrNewsStoryNotFound, storyID)
	}
	f.reactions[storyID] = domain.StoryReaction{StoryID: storyID, Reaction: reaction, DeviceID: deviceID, At: at}
	return nil
}

func (f *nowStoreFake) ClearNewsReaction(_ context.Context, storyID int64) error {
	delete(f.reactions, storyID)
	return nil
}

func (f *nowStoreFake) Panels(context.Context) ([]domain.Panel, error) {
	return f.panels, nil
}

func (f *nowStoreFake) ListCommitments(context.Context, bool) ([]domain.Commitment, error) {
	return f.commitments, nil
}

func (f *nowStoreFake) ListDueOccurrences(context.Context) ([]domain.CommitmentOccurrence, error) {
	return f.occurrences, nil
}

func (f *nowStoreFake) SettleCommitment(_ context.Context, change domain.CommitmentSettlement) error {
	f.settled = append(f.settled, change)
	return f.settleErr
}

func (f *nowStoreFake) ListConcerns(context.Context, bool) ([]domain.MemoryConcern, error) {
	return f.concerns, nil
}

func (f *nowStoreFake) ListWatches(context.Context) ([]domain.Watch, error) {
	return f.watches, nil
}

func (f *nowStoreFake) LoadWatch(_ context.Context, id int64) (*domain.Watch, error) {
	for _, w := range f.watches {
		if w.ID == id {
			return &w, nil
		}
	}
	return nil, fmt.Errorf("%w: %d", domain.ErrWatchNotFound, id)
}

func (f *nowStoreFake) UpdateWatch(_ context.Context, w domain.Watch) error {
	for i := range f.watches {
		if f.watches[i].ID == w.ID {
			f.watches[i] = w
			return nil
		}
	}
	return fmt.Errorf("%w: %d", domain.ErrWatchNotFound, w.ID)
}

func (f *nowStoreFake) LatestRoutineOutput(_ context.Context, routine string) (domain.RoutineOutput, error) {
	f.routine = routine
	return f.briefing, nil
}

func newNowTestService(t *testing.T, store *nowStoreFake) *NowService {
	t.Helper()
	service, err := NewNowService(store, func() time.Time { return nowTestTime })
	if err != nil {
		t.Fatal(err)
	}
	return service
}

func TestNowListsBriefingCommitmentsConcernsAndFailingWatchesFirst(t *testing.T) {
	store := &nowStoreFake{
		commitments: []domain.Commitment{
			{ID: 1, Content: "看 X", State: "due", SessionID: "thread_a", WakeAt: nowTestTime.Add(-time.Hour)},
			{ID: 2, Content: "周报", State: "scheduled", SessionID: "thread_b", WakeAt: nowTestTime.Add(time.Hour), Recurrence: "0 9 * * 1"},
		},
		occurrences: []domain.CommitmentOccurrence{{ID: 9, CommitmentID: 1, DueAt: nowTestTime.Add(-time.Hour), State: "due", RunID: "run_x"}},
		concerns: []domain.MemoryConcern{
			{ID: "concern_1", Title: "准备 Go 面试", State: "waiting", Reason: "等面试时间", ThreadID: "thread_goals", UpdatedAt: nowTestTime},
			{ID: "concern_2", Title: "整理 tokio 变更", Outcome: "一份 Markdown，列出 v1.4 到 v1.7 的不兼容变更", State: "active", Reason: "读完了 v1.5", ThreadID: "thread_tokio", ReviewAt: nowTestTime.Add(time.Hour), UpdatedAt: nowTestTime},
		},
		watches: []domain.Watch{
			{ID: 1, Name: "tokio", Kind: domain.WatchGitHub, Mode: domain.WatchModeDigest, Status: domain.WatchActive, Interval: time.Hour, NextCheckAt: nowTestTime},
			{ID: 2, Name: "price", Kind: domain.WatchWeb, Mode: domain.WatchModeImmediate, Status: domain.WatchFailing, Interval: 30 * time.Minute, NextCheckAt: nowTestTime, LastCheckedAt: nowTestTime, LastError: "selector matched nothing", Failures: 3},
			{ID: 3, Name: "AI225", Kind: domain.WatchRSS, Mode: domain.WatchModeNews, Section: "AI 与科技前沿", Issue: true, Trial: true, Status: domain.WatchActive, Interval: time.Hour, NextCheckAt: nowTestTime},
		},
		briefing: domain.RoutineOutput{Slot: "2026-10-11", ThreadID: "thread_briefings", RunID: "run_briefing", Text: "## 今天\n交房租", FinishedAt: nowTestTime},
		stories: map[string][]domain.BriefingStory{"run_briefing": {
			{StoryID: 41, Section: "国际与财经", Title: "菲律宾央行加息", Summary: "加息 25 个基点。", URL: "https://news.test/ph", Sources: []int64{3}, Reaction: domain.NewsReactionLess},
			{StoryID: 42, Section: "国际与财经", Title: "普京提议中美俄三方会谈", URL: "https://news.test/talks", Focus: true, Sources: []int64{3, 4}, SourceNames: []string{"BBC 中文", "FT 中文网"},
				ThreadID: "thread_talks", Piece: &domain.BriefingPiece{RunID: "run_piece", Status: domain.BriefingPieceReady, Body: "## 发生了什么\n克宫证实。", FinishedAt: nowTestTime}},
			{StoryID: 43, Section: "国际与财经", Title: "港口罢工", URL: "https://news.test/strike", Focus: true, Sources: []int64{3}, SourceNames: []string{"BBC 中文"},
				ThreadID: "thread_strike", Piece: &domain.BriefingPiece{RunID: "run_strike", Status: domain.BriefingPieceWriting}},
		}},
		panels: []domain.Panel{{ThreadTitle: "仓库版本", View: domain.ThreadView{ID: "view_1", SessionID: "thread_repos", Title: "eino 最新版本", Catalog: "acorn.views.v1",
			Components: []byte(`[{"id":"root","component":"Text","text":{"path":"/latest"}}]`), Data: []byte(`{"latest":"v0.9.22"}`), Source: "repo-releases/check",
			CreatedAt: nowTestTime.Add(-2 * time.Hour), UpdatedAt: nowTestTime.Add(-time.Minute), PinnedAt: nowTestTime.Add(-time.Hour)}}},
	}
	got, err := newNowTestService(t, store).Load(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	want := NowBriefingDTO{ThreadID: "thread_briefings", RunID: "run_briefing", Date: "2026-10-11", Body: "## 今天\n交房租", FinishedAt: nowTestTime, Stories: []NowBriefingStoryDTO{
		{StoryID: 41, Section: "国际与财经", Title: "菲律宾央行加息", Summary: "加息 25 个基点。", URL: "https://news.test/ph", Sources: []string{}, Reaction: "less"},
		{StoryID: 42, Section: "国际与财经", Title: "普京提议中美俄三方会谈", URL: "https://news.test/talks", Sources: []string{"BBC 中文", "FT 中文网"}, Focus: true,
			ThreadID: "thread_talks", Piece: &NowStoryPieceDTO{Status: "ready", RunID: "run_piece", Body: "## 发生了什么\n克宫证实。", FinishedAt: &nowTestTime}},
		{StoryID: 43, Section: "国际与财经", Title: "港口罢工", URL: "https://news.test/strike", Sources: []string{"BBC 中文"}, Focus: true,
			ThreadID: "thread_strike", Piece: &NowStoryPieceDTO{Status: "writing", RunID: "run_strike"}},
	}, Parts: []NowBriefingPartDTO{{Heading: "今天", Body: "交房租"}}}
	if store.routine != "briefing" || got.Briefing == nil || !reflect.DeepEqual(*got.Briefing, want) {
		t.Fatalf("briefing = %+v from routine %q", got.Briefing, store.routine)
	}
	if len(got.Panels) != 1 || got.Panels[0].ThreadID != "thread_repos" || got.Panels[0].ThreadTitle != "仓库版本" || !got.Panels[0].UpdatedAt.Equal(nowTestTime.Add(-time.Minute)) ||
		got.Panels[0].View.Source != "repo-releases/check" || got.Panels[0].View.PinnedAt == nil || string(got.Panels[0].View.Data) != `{"latest":"v0.9.22"}` {
		t.Fatalf("panels = %+v", got.Panels)
	}
	if len(got.Commitments) != 2 || len(got.Commitments[0].Occurrences) != 1 || got.Commitments[0].Occurrences[0].RunID != "run_x" {
		t.Fatalf("commitments = %+v", got.Commitments)
	}
	if got.Commitments[1].Recurrence != "0 9 * * 1" {
		t.Fatalf("recurring commitment = %+v", got.Commitments[1])
	}
	wantConcerns := []NowConcernDTO{
		{ID: "concern_1", ThreadID: "thread_goals", Title: "准备 Go 面试", State: "waiting", Reason: "等面试时间", UpdatedAt: nowTestTime},
		{ID: "concern_2", ThreadID: "thread_tokio", Title: "整理 tokio 变更", Outcome: "一份 Markdown，列出 v1.4 到 v1.7 的不兼容变更", State: "active", Reason: "读完了 v1.5", ReviewAt: optionalUTC(nowTestTime.Add(time.Hour)), UpdatedAt: nowTestTime},
	}
	if !reflect.DeepEqual(got.Concerns, wantConcerns) {
		t.Fatalf("concerns = %+v, want %+v", got.Concerns, wantConcerns)
	}
	if len(got.Watches) != 3 || got.Watches[0].ID != 2 || got.Watches[0].IntervalSeconds != 1800 || got.Watches[1].LastCheckedAt != nil {
		t.Fatalf("watches = %+v", got.Watches)
	}
	if news := got.Watches[2]; news.Mode != "news" || news.Section != "AI 与科技前沿" || !news.Issue || !news.Trial || got.Watches[1].Section != "" || got.Watches[1].Trial {
		t.Fatalf("news watch = %+v", news)
	}
}

func TestNowWithoutBriefingOmitsIt(t *testing.T) {
	got, err := newNowTestService(t, &nowStoreFake{}).Load(t.Context())
	if err != nil || got.Briefing != nil || len(got.Panels)+len(got.Commitments)+len(got.Concerns)+len(got.Goals)+len(got.FollowUps)+len(got.Watches) != 0 {
		t.Fatalf("now = %+v, %v", got, err)
	}
}

func TestNowFailsOnAnOccurrenceWithoutActiveCommitment(t *testing.T) {
	store := &nowStoreFake{occurrences: []domain.CommitmentOccurrence{{ID: 9, CommitmentID: 4, State: "due"}}}
	if _, err := newNowTestService(t, store).Load(t.Context()); err == nil {
		t.Fatal("an occurrence without its commitment loaded")
	}
}

func TestCancelCommitmentSettlesAsCancel(t *testing.T) {
	store := &nowStoreFake{}
	now := newNowTestService(t, store)
	if err := now.CancelCommitment(t.Context(), 7); err != nil {
		t.Fatal(err)
	}
	want := domain.CommitmentSettlement{CommitmentID: 7, Action: "cancel", Now: nowTestTime}
	if len(store.settled) != 1 || store.settled[0] != want {
		t.Fatalf("settled = %+v", store.settled)
	}

	for name, want := range map[string]error{
		"missing": domain.ErrCommitmentNotFound,
		"ended":   fmt.Errorf("%w: commitment 7 is cancelled", domain.ErrCommitmentEnded),
	} {
		store.settleErr = want
		if err := now.CancelCommitment(t.Context(), 7); !errors.Is(err, want) {
			t.Errorf("%s: err = %v", name, err)
		}
	}
}

// The now page lists active goals and waiting follow-ups with their
// conversations' titles, and says what each follow-up waits for.
func TestNowListsGoalsAndFollowUps(t *testing.T) {
	store := &nowStoreFake{
		goals: []domain.Goal{{ID: 3, SessionID: "thread_books", Objective: "下完整本书并整理进知识库", MaxRuns: 10, Runs: 4, State: domain.GoalActive, CreatedAt: nowTestTime}},
		followUps: []domain.FollowUp{
			{ID: 7, SessionID: "thread_books", Task: "文件到了就读", Path: "books/go.epub", DeadlineAt: nowTestTime.Add(time.Hour), CreatedAt: nowTestTime},
			{ID: 8, SessionID: "thread_build", Task: "编译完看结果", JobID: "job-00000001", DeadlineAt: nowTestTime.Add(2 * time.Hour), CreatedAt: nowTestTime},
			{ID: 9, SessionID: "thread_build", Task: "下载到一半就检查", JobID: "job-00000002", OutputContains: "50%", DeadlineAt: nowTestTime.Add(3 * time.Hour), CreatedAt: nowTestTime},
		},
		sessions: map[string]string{"thread_books": "整理 Go 书", "thread_build": "编译 acorn"},
	}
	got, err := newNowTestService(t, store).Load(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	wantGoals := []NowGoalDTO{{ID: 3, ThreadID: "thread_books", ThreadTitle: "整理 Go 书", Objective: "下完整本书并整理进知识库", Runs: 4, MaxRuns: 10, CreatedAt: nowTestTime}}
	if !reflect.DeepEqual(got.Goals, wantGoals) {
		t.Fatalf("goals = %+v, want %+v", got.Goals, wantGoals)
	}
	wantFollowUps := []NowFollowUpDTO{
		{ID: 7, ThreadID: "thread_books", ThreadTitle: "整理 Go 书", Task: "文件到了就读", WaitsFor: "path", Path: "books/go.epub", DeadlineAt: nowTestTime.Add(time.Hour), CreatedAt: nowTestTime},
		{ID: 8, ThreadID: "thread_build", ThreadTitle: "编译 acorn", Task: "编译完看结果", WaitsFor: "job_end", JobID: "job-00000001", DeadlineAt: nowTestTime.Add(2 * time.Hour), CreatedAt: nowTestTime},
		{ID: 9, ThreadID: "thread_build", ThreadTitle: "编译 acorn", Task: "下载到一半就检查", WaitsFor: "job_output", JobID: "job-00000002", OutputContains: "50%", DeadlineAt: nowTestTime.Add(3 * time.Hour), CreatedAt: nowTestTime},
	}
	if !reflect.DeepEqual(got.FollowUps, wantFollowUps) {
		t.Fatalf("follow-ups = %+v, want %+v", got.FollowUps, wantFollowUps)
	}

	store.sessions = map[string]string{"thread_books": "整理 Go 书"}
	if _, err := newNowTestService(t, store).Load(t.Context()); err == nil {
		t.Fatal("a follow-up whose conversation cannot be read must fail the page")
	}
}

// The owner stops a goal as stopped, with no run of its own, and cancels a
// waiting follow-up of any conversation.
func TestStopGoalAndCancelFollowUp(t *testing.T) {
	store := &nowStoreFake{}
	now := newNowTestService(t, store)
	if err := now.StopGoal(t.Context(), 3); err != nil {
		t.Fatalf("stop: %v", err)
	}
	want := domain.Goal{ID: 3, State: domain.GoalStopped, Result: "the owner stopped it", UpdatedAt: nowTestTime}
	if len(store.ended) != 1 || !reflect.DeepEqual(store.ended[0], want) {
		t.Fatalf("ended = %+v", store.ended)
	}
	if err := now.CancelFollowUp(t.Context(), 7); err != nil {
		t.Fatalf("cancel: %v", err)
	}
	if !reflect.DeepEqual(store.cancelled, []int64{7}) {
		t.Fatalf("cancelled = %v", store.cancelled)
	}

	for _, pair := range [][2]error{
		{fmt.Errorf("%w: #3", domain.ErrGoalNotFound), fmt.Errorf("%w: #7", domain.ErrFollowUpNotFound)},
		{fmt.Errorf("%w: #3 is done", domain.ErrGoalEnded), fmt.Errorf("%w: #7 is fired", domain.ErrFollowUpNotWaiting)},
	} {
		store.endErr, store.cancelErr = pair[0], pair[1]
		if err := now.StopGoal(t.Context(), 3); !errors.Is(err, pair[0]) {
			t.Errorf("stop goal err = %v, want %v", err, pair[0])
		}
		if err := now.CancelFollowUp(t.Context(), 7); !errors.Is(err, pair[1]) {
			t.Errorf("cancel follow-up err = %v, want %v", err, pair[1])
		}
	}
}

func TestPauseAndResumeWatch(t *testing.T) {
	store := &nowStoreFake{watches: []domain.Watch{{ID: 3, Name: "price", Status: domain.WatchFailing, Failures: 4, LastError: "timeout", NextCheckAt: nowTestTime.Add(time.Hour)}}}
	now := newNowTestService(t, store)

	if err := now.PauseWatch(t.Context(), 3); err != nil {
		t.Fatalf("pause: %v", err)
	}
	if w := store.watches[0]; w.Status != domain.WatchPaused || w.UpdatedAt != nowTestTime || w.Failures != 4 {
		t.Fatalf("paused watch = %+v", w)
	}
	if err := now.ResumeWatch(t.Context(), 3); err != nil {
		t.Fatalf("resume: %v", err)
	}
	if w := store.watches[0]; w.Status != domain.WatchActive || w.Failures != 0 || w.LastError != "" || w.NextCheckAt != nowTestTime {
		t.Fatalf("resumed watch = %+v", w)
	}
	if err := now.PauseWatch(t.Context(), 8); !errors.Is(err, domain.ErrWatchNotFound) {
		t.Fatalf("missing watch err = %v", err)
	}
}

func TestReactToBriefingStory(t *testing.T) {
	store := &nowStoreFake{reactions: map[int64]domain.StoryReaction{}}
	now := newNowTestService(t, store)
	ctx := t.Context()

	if err := now.ReactToStory(ctx, 41, domain.NewsReactionLess); err != nil {
		t.Fatalf("react: %v", err)
	}
	want := domain.StoryReaction{StoryID: 41, Reaction: domain.NewsReactionLess, At: nowTestTime}
	if got := store.reactions[41]; !reflect.DeepEqual(got, want) {
		t.Fatalf("reaction = %+v", got)
	}
	if err := now.ReactToStory(ctx, 41, domain.NewsReactionMore); err != nil || store.reactions[41].Reaction != domain.NewsReactionMore {
		t.Fatalf("changed reaction = %+v, %v", store.reactions[41], err)
	}
	if err := now.ClearStoryReaction(ctx, 41); err != nil || len(store.reactions) != 0 {
		t.Fatalf("cleared reactions = %+v, %v", store.reactions, err)
	}
	for _, tc := range []struct {
		story    int64
		reaction domain.NewsReaction
		want     error
	}{
		{41, "like", kernel.ErrInvalidRequest},
		{41, "", kernel.ErrInvalidRequest},
		{7, domain.NewsReactionMore, domain.ErrNewsStoryNotFound},
	} {
		if err := now.ReactToStory(ctx, tc.story, tc.reaction); !errors.Is(err, tc.want) {
			t.Errorf("react %q to %d: err = %v, want %v", tc.reaction, tc.story, err, tc.want)
		}
	}
}
