package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/ycvk/acorn/internal/core"
	"github.com/ycvk/acorn/internal/oak/domain"
	kernel "github.com/ycvk/acorn/internal/store"
)

// storySnapshotItems bounds the items a story keeps for the model when the
// owner sends a message from it.
const storySnapshotItems = 10

// NewsStory loads a story with its newest items, else ErrNewsStoryNotFound.
func (s *Store) NewsStory(ctx context.Context, id int64) (domain.NewsStory, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT `+newsStoryColumns+` FROM news_stories st WHERE st.id = ?`, id)
	if err != nil {
		return domain.NewsStory{}, fmt.Errorf("news story %d: %w", id, err)
	}
	stories, err := scanNewsStories(rows)
	if err != nil {
		return domain.NewsStory{}, fmt.Errorf("news story %d: %w", id, err)
	}
	if len(stories) == 0 {
		return domain.NewsStory{}, fmt.Errorf("%w: %d", domain.ErrNewsStoryNotFound, id)
	}
	if err := s.attachStoryItems(ctx, stories, false, storySnapshotItems); err != nil {
		return domain.NewsStory{}, fmt.Errorf("news story %d: %w", id, err)
	}
	return stories[0], nil
}

// BriefingStoryTitle is the title the newest recorded briefing that picked
// the story gave it, empty when no briefing picked it.
func (s *Store) BriefingStoryTitle(ctx context.Context, storyID int64) (string, error) {
	var title string
	err := s.db.QueryRowContext(ctx,
		`SELECT b.title FROM briefing_stories b JOIN briefing_picks p ON p.run_id = b.run_id
		 WHERE b.story_id = ? ORDER BY p.briefed_at DESC, b.run_id DESC LIMIT 1`, storyID).Scan(&title)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	if err != nil {
		return "", fmt.Errorf("briefing title of story %d: %w", storyID, err)
	}
	return title, nil
}

// storyThread selects the newest conversation a message from the story
// went to; story is the SQL expression of the story's id.
func storyThread(story string) string {
	return `SELECT session_id FROM news_story_messages WHERE story_id = ` + story + ` ORDER BY message_id DESC LIMIT 1`
}

// SendStoryMessage records an owner message sent from a story in the
// story's conversation, creating it under in.Title when the story has none.
// A conversation where a run is running or waits for the owner is refused
// with ErrThreadBusy.
func (s *Store) SendStoryMessage(ctx context.Context, in domain.StoryMessageWrite) (core.SessionMessageRecord, error) {
	if !in.Intent.Valid() {
		return core.SessionMessageRecord{}, fmt.Errorf("send story message: intent %q must be discuss or follow", in.Intent)
	}
	if strings.TrimSpace(in.ClientID) == "" {
		return core.SessionMessageRecord{}, errors.New("send story message: ClientID is required")
	}
	return s.writeStoryMessage(ctx, "user", in.Intent, in.Text, in.Title, in.Story, in.NewThreadID, in.ClientID)
}

// WriteStoryPiece records the wake input of a piece in the story's
// conversation, creating it under in.Title when the story has none. A
// conversation where a run is running or waits for the owner is refused with
// ErrThreadBusy.
func (s *Store) WriteStoryPiece(ctx context.Context, in domain.StoryPieceWrite) (core.SessionMessageRecord, error) {
	return s.writeStoryMessage(ctx, core.MessageRoleWake, domain.StoryPiece, in.Text, in.Title, in.Story, in.NewThreadID, "")
}

// writeStoryMessage records the message in the story's conversation. A
// message whose clientID (the owner's sends have one) was recorded before is
// not written again: the earlier message comes back as it is, with the run
// that took it or with none when that run never started.
func (s *Store) writeStoryMessage(ctx context.Context, role string, intent domain.StoryIntent, text, title string, snapshot domain.StorySnapshot, newThreadID, clientID string) (core.SessionMessageRecord, error) {
	switch {
	case strings.TrimSpace(text) == "" || strings.TrimSpace(title) == "":
		return core.SessionMessageRecord{}, errors.New("story message: text and title are required")
	case snapshot.ID <= 0 || strings.TrimSpace(snapshot.Title) == "":
		return core.SessionMessageRecord{}, errors.New("story message: the story's id and title are required")
	case strings.TrimSpace(newThreadID) == "":
		return core.SessionMessageRecord{}, errors.New("story message: NewThreadID is required")
	}
	story, err := json.Marshal(snapshot)
	if err != nil {
		return core.SessionMessageRecord{}, fmt.Errorf("story message: %w", err)
	}
	now := time.Now().UTC()
	message := core.SessionMessageRecord{Role: role, Content: strings.TrimSpace(text), CreatedAt: now}
	err = s.Transaction(ctx, func(tx *sql.Tx) error {
		if clientID != "" {
			earlier, found, err := sentMessage(ctx, tx, clientID)
			if err != nil || found {
				message = earlier
				return err
			}
		}
		err := tx.QueryRowContext(ctx, storyThread("?"), snapshot.ID).Scan(&message.SessionID)
		switch {
		case errors.Is(err, sql.ErrNoRows):
			message.SessionID = newThreadID
			if _, err := tx.ExecContext(ctx, `INSERT INTO sessions(session_id, title, created_at, updated_at) VALUES(?, ?, ?, ?)`,
				message.SessionID, strings.TrimSpace(title), kernel.FormatTimestamp(now), kernel.FormatTimestamp(now)); err != nil {
				return err
			}
		case err != nil:
			return err
		default:
			// Busy as for an owner message: a run of the conversation runs or
			// waits for the owner, whichever run it is.
			active, err := kernel.ActiveRunOf(ctx, tx, message.SessionID)
			if err != nil {
				return err
			}
			if active != "" {
				return fmt.Errorf("%w: %s", core.ErrThreadBusy, message.SessionID)
			}
		}
		if err := kernel.AppendUnboundMessage(ctx, tx, &message); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO news_story_messages (message_id, session_id, story_id, intent, story, created_at) VALUES (?, ?, ?, ?, ?, ?)`,
			message.ID, message.SessionID, snapshot.ID, string(intent), string(story), kernel.FormatTimestamp(now)); err != nil {
			return err
		}
		if clientID == "" {
			return nil
		}
		_, err = tx.ExecContext(ctx, `INSERT INTO owner_message_sends(client_id, session_id, message_id, created_at) VALUES(?, ?, ?, ?)`,
			clientID, message.SessionID, message.ID, kernel.FormatTimestamp(now))
		return err
	})
	if err != nil {
		return core.SessionMessageRecord{}, fmt.Errorf("%s message from story %d: %w", intent, snapshot.ID, err)
	}
	return message, nil
}

// sentMessage is the conversation message recorded under clientID.
func sentMessage(ctx context.Context, tx *sql.Tx, clientID string) (core.SessionMessageRecord, bool, error) {
	var message core.SessionMessageRecord
	var created string
	err := tx.QueryRowContext(ctx, `SELECT m.id, m.session_id, m.turn_index, m.role, m.content, m.run_id, m.created_at
		FROM owner_message_sends o JOIN session_messages m ON m.id = o.message_id WHERE o.client_id = ?`, clientID).
		Scan(&message.ID, &message.SessionID, &message.TurnIndex, &message.Role, &message.Content, &message.RunID, &created)
	if errors.Is(err, sql.ErrNoRows) {
		return core.SessionMessageRecord{}, false, nil
	}
	if err != nil {
		return core.SessionMessageRecord{}, false, fmt.Errorf("message of client id %s: %w", clientID, err)
	}
	if message.CreatedAt, err = kernel.ParseTimestamp(created, "session_messages.created_at"); err != nil {
		return core.SessionMessageRecord{}, false, err
	}
	return message, true, nil
}

// StoryMessages lists the messages sent from stories in a conversation,
// oldest first.
func (s *Store) StoryMessages(ctx context.Context, sessionID string) ([]domain.StoryMessage, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT message_id, session_id, intent, story, created_at FROM news_story_messages WHERE session_id = ? ORDER BY message_id`, sessionID)
	if err != nil {
		return nil, fmt.Errorf("story messages: %w", err)
	}
	var messages []domain.StoryMessage
	if err := scanRows(rows, func(scan func(...any) error) error {
		var (
			m                      domain.StoryMessage
			intent, story, created string
		)
		if err := scan(&m.MessageID, &m.SessionID, &intent, &story, &created); err != nil {
			return err
		}
		m.Intent = domain.StoryIntent(intent)
		if err := json.Unmarshal([]byte(story), &m.Story); err != nil {
			return fmt.Errorf("news_story_messages.story of message %d: %w", m.MessageID, err)
		}
		var err error
		m.CreatedAt, err = kernel.ParseTimestamp(created, "news_story_messages.created_at")
		messages = append(messages, m)
		return err
	}); err != nil {
		return nil, fmt.Errorf("story messages: %w", err)
	}
	return messages, nil
}

// ListSessions lists the newest conversations. A conversation that holds
// only a piece about a briefing story is left out until the owner writes in
// it.
func (s *Store) ListSessions(ctx context.Context, limit int) ([]core.SessionRecord, error) {
	if limit <= 0 {
		limit = 100
	}
	rows, err := s.db.QueryContext(
		ctx,
		`SELECT session_id, title, work_dir, created_at, updated_at
         FROM sessions s
         WHERE NOT (EXISTS (SELECT 1 FROM news_story_messages m WHERE m.session_id = s.session_id AND m.intent = 'piece')
           AND NOT EXISTS (SELECT 1 FROM session_messages o WHERE o.session_id = s.session_id AND o.role = 'user'))
         ORDER BY updated_at DESC, created_at DESC
         LIMIT ?`,
		limit,
	)
	if err != nil {
		return nil, fmt.Errorf("list sessions: %w", err)
	}
	items := make([]core.SessionRecord, 0)
	err = scanRows(rows, func(scan func(...any) error) error {
		var (
			rec     core.SessionRecord
			created string
			updated string
		)
		if err := scan(&rec.SessionID, &rec.Title, &rec.WorkDir, &created, &updated); err != nil {
			return fmt.Errorf("scan session: %w", err)
		}
		createdAt, err := kernel.ParseTimestamp(created, "session.created_at")
		if err != nil {
			return err
		}
		updatedAt, err := kernel.ParseTimestamp(updated, "session.updated_at")
		if err != nil {
			return err
		}
		rec.CreatedAt, rec.UpdatedAt = createdAt, updatedAt
		items = append(items, rec)
		return nil
	})
	if err != nil {
		return nil, err
	}
	return items, nil
}
