package api

import (
	"context"
	"errors"
	"fmt"
	"strings"

	kernel "github.com/ycvk/acorn/internal/api"
	"github.com/ycvk/acorn/internal/core"
	"github.com/ycvk/acorn/internal/oak/domain"
)

// storyStore keeps the messages sent from stories on the briefing card, the
// owner's asks and the wake inputs of pieces, each in its story's
// conversation.
type storyStore interface {
	NewsStory(ctx context.Context, id int64) (domain.NewsStory, error)
	BriefingStoryTitle(ctx context.Context, storyID int64) (string, error)
	SendStoryMessage(ctx context.Context, in domain.StoryMessageWrite) (core.SessionMessageRecord, error)
	WriteStoryPiece(ctx context.Context, in domain.StoryPieceWrite) (core.SessionMessageRecord, error)
}

// StoryService starts the runs about stories on the briefing card: the
// owner's asks and the pieces of the day's focus.
type StoryService struct {
	runs    *kernel.RunService
	stories storyStore
}

func NewStoryService(runs *kernel.RunService, stories storyStore) (*StoryService, error) {
	if runs == nil || stories == nil {
		return nil, errors.New("story service: runs and stories are required")
	}
	return &StoryService{runs: runs, stories: stories}, nil
}

// SendStoryMessage sends the owner's ask about a story on the briefing card
// as their message in the story's conversation, created the first time, and
// starts a run on it. The message and the conversation use the title the
// newest briefing gave the story, as the owner saw it on the card, else the
// story's own. The model sees the story as it stands now beside the message.
// Asked again under clientID, the ask writes nothing: it answers the run its
// message went to (Repeat), or starts the run that never started on it.
func (s *StoryService) SendStoryMessage(ctx context.Context, storyID int64, intent domain.StoryIntent, clientID string) (*StoryMessageResult, error) {
	if err := kernel.ValidClientID(clientID); err != nil {
		return nil, err
	}
	story, title, err := s.storyOnCard(ctx, storyID)
	if err != nil {
		return nil, err
	}
	message, err := s.stories.SendStoryMessage(ctx, domain.StoryMessageWrite{
		Intent: intent, Text: storyMessageText(intent, title), Title: title, Story: domain.SnapshotOf(story), NewThreadID: core.NewSessionID(), ClientID: clientID,
	})
	if err != nil {
		return nil, err
	}
	if message.RunID != "" {
		run, err := s.runs.GetRun(ctx, message.RunID)
		if err != nil {
			return nil, err
		}
		return &StoryMessageResult{ThreadID: message.SessionID, Run: *run, Text: message.Content, Repeat: true}, nil
	}
	run, err := s.runs.StartRun(ctx, message, nil)
	if err != nil {
		return nil, err
	}
	return &StoryMessageResult{ThreadID: message.SessionID, Run: *run, Text: message.Content}, nil
}

// StartStoryPiece has Acorn write the piece about a story of the focus of
// the briefing of day: it records the piece's wake input in the story's
// conversation, created the first time, and starts a run on it that is not
// the owner's and not autonomous. The model sees how to write the piece and
// the story as it stands now beside the input.
func (s *StoryService) StartStoryPiece(ctx context.Context, storyID int64, day string) (*kernel.Run, error) {
	if strings.TrimSpace(day) == "" {
		return nil, errors.New("story piece: day is required")
	}
	story, title, err := s.storyOnCard(ctx, storyID)
	if err != nil {
		return nil, err
	}
	message, err := s.stories.WriteStoryPiece(ctx, domain.StoryPieceWrite{
		Text: fmt.Sprintf("[piece %s] %s", day, title), Title: title, Story: domain.SnapshotOf(story), NewThreadID: core.NewSessionID(),
	})
	if err != nil {
		return nil, err
	}
	reason := "briefing piece " + day
	return s.runs.StartRun(ctx, message, &kernel.ScheduledRun{Reason: reason})
}

// storyOnCard loads a story and the title the newest briefing gave it, as
// the owner saw it on the card, else the story's own.
func (s *StoryService) storyOnCard(ctx context.Context, storyID int64) (domain.NewsStory, string, error) {
	story, err := s.stories.NewsStory(ctx, storyID)
	if err != nil {
		return domain.NewsStory{}, "", err
	}
	title, err := s.stories.BriefingStoryTitle(ctx, storyID)
	if err != nil {
		return domain.NewsStory{}, "", err
	}
	if title == "" {
		title = story.Title
	}
	return story, title, nil
}

// StoryMessageResult is the story's conversation, the run the owner's
// message started and the message's text.
type StoryMessageResult struct {
	ThreadID string
	Run      kernel.Run
	Text     string
	// Repeat says the ask was made before under its client id and Run is
	// the run its message went to.
	Repeat bool
}

// storyMessageText is the owner's message for an ask about a story, as the
// owner sees it in the conversation.
func storyMessageText(intent domain.StoryIntent, title string) string {
	if intent == domain.StoryFollow {
		return "持续跟进：" + title
	}
	return "展开讲讲：" + title
}
