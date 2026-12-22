package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/ycvk/acorn/core"
)

// queuedMessagesTable is shared with the migration that adds it. A row is an
// owner message sent while a run of its conversation was going; it becomes a
// conversation message when a run takes it, so the conversation keeps the
// order in which the model saw its messages. file_ids is a JSON array of the
// unsent owner files the message sends.
const queuedMessagesTable = `CREATE TABLE IF NOT EXISTS queued_messages (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    session_id TEXT NOT NULL,
    content TEXT NOT NULL,
    file_ids TEXT NOT NULL DEFAULT '[]',
    created_at TEXT NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_queued_messages_session ON queued_messages(session_id, id);`

// ownerMessageSendsTable is shared with the migration that adds it. A row is
// the client's id for an owner message it sent, with the message while it waits (queued_id) or once it is in the
// conversation (message_id), so the same send made again finds it. A client
// id names one message in all conversations.
const ownerMessageSendsTable = `CREATE TABLE IF NOT EXISTS owner_message_sends (
    client_id TEXT PRIMARY KEY,
    session_id TEXT NOT NULL,
    queued_id INTEGER,
    message_id INTEGER,
    created_at TEXT NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_owner_message_sends_queued ON owner_message_sends(queued_id) WHERE queued_id IS NOT NULL;`

// SendOwnerMessage implements core.SessionStore.
func (s *Store) SendOwnerMessage(ctx context.Context, message core.OwnerMessage) (core.SentOwnerMessage, error) {
	content := strings.TrimSpace(message.Content)
	switch {
	case strings.TrimSpace(message.SessionID) == "" || strings.TrimSpace(message.RunID) == "" || strings.TrimSpace(message.ClientID) == "":
		return core.SentOwnerMessage{}, errors.New("send owner message: SessionID, RunID and ClientID are required")
	case content == "" && len(message.FileIDs) == 0:
		return core.SentOwnerMessage{}, errors.New("send owner message: content or files are required")
	}
	queued := core.QueuedMessage{SessionID: message.SessionID, Content: content, FileIDs: append([]string{}, message.FileIDs...), CreatedAt: time.Now().UTC()}
	var sent core.SentOwnerMessage
	err := s.Transaction(ctx, func(tx *sql.Tx) error {
		if err := RequireSession(ctx, tx, message.SessionID); err != nil {
			return err
		}
		repeat, found, err := s.repeatedSend(ctx, tx, message)
		if err != nil || found {
			sent = repeat
			return err
		}
		active, err := ActiveRunOf(ctx, tx, message.SessionID)
		if err != nil {
			return err
		}
		var queuedID, messageID sql.NullInt64
		if active == "" {
			start, err := startQueuedRun(ctx, tx, s.process, message.SessionID, message.RunID, &queued)
			if err != nil {
				return err
			}
			sent = core.SentOwnerMessage{RunID: message.RunID, Started: start}
			messageID = sql.NullInt64{Int64: start.Messages[len(start.Messages)-1].ID, Valid: true}
		} else {
			if err := queueMessage(ctx, tx, &queued); err != nil {
				return err
			}
			sent = core.SentOwnerMessage{RunID: active, Queued: &queued}
			queuedID = sql.NullInt64{Int64: queued.ID, Valid: true}
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO owner_message_sends(client_id, session_id, queued_id, message_id, created_at) VALUES(?, ?, ?, ?, ?)`,
			message.ClientID, message.SessionID, queuedID, messageID, FormatTimestamp(queued.CreatedAt)); err != nil {
			return err
		}
		if title := strings.TrimSpace(message.Title); title != "" {
			if _, err := tx.ExecContext(ctx, `UPDATE sessions SET title = ? WHERE session_id = ? AND trim(title) = ''`, title, message.SessionID); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return core.SentOwnerMessage{}, fmt.Errorf("send owner message to %s: %w", message.SessionID, err)
	}
	return sent, nil
}

// repeatedSend answers a message whose client id the conversation already
// has, as the first send did: the run its message went to, or, while it
// still waits, the run it waits for, or a run started on it when none is
// going, as after a run that failed before it ran.
func (s *Store) repeatedSend(ctx context.Context, tx *sql.Tx, message core.OwnerMessage) (core.SentOwnerMessage, bool, error) {
	var queuedID, messageID sql.NullInt64
	err := tx.QueryRowContext(ctx, `SELECT queued_id, message_id FROM owner_message_sends WHERE session_id = ? AND client_id = ?`, message.SessionID, message.ClientID).Scan(&queuedID, &messageID)
	if errors.Is(err, sql.ErrNoRows) {
		return core.SentOwnerMessage{}, false, nil
	}
	if err != nil {
		return core.SentOwnerMessage{}, false, err
	}
	if messageID.Valid {
		var runID string
		if err := tx.QueryRowContext(ctx, `SELECT run_id FROM session_messages WHERE id = ?`, messageID.Int64).Scan(&runID); err != nil {
			return core.SentOwnerMessage{}, false, fmt.Errorf("message %d of client id %s: %w", messageID.Int64, message.ClientID, err)
		}
		return core.SentOwnerMessage{RunID: runID, Repeat: true}, true, nil
	}
	active, err := ActiveRunOf(ctx, tx, message.SessionID)
	if err != nil {
		return core.SentOwnerMessage{}, false, err
	}
	if active == "" {
		start, err := startQueuedRun(ctx, tx, s.process, message.SessionID, message.RunID, nil)
		if err != nil {
			return core.SentOwnerMessage{}, false, err
		}
		if start == nil {
			return core.SentOwnerMessage{}, false, fmt.Errorf("queued message %d of client id %s is gone", queuedID.Int64, message.ClientID)
		}
		return core.SentOwnerMessage{RunID: message.RunID, Started: start, Repeat: true}, true, nil
	}
	waiting, err := queuedMessagesIn(ctx, tx, message.SessionID)
	if err != nil {
		return core.SentOwnerMessage{}, false, err
	}
	for _, q := range waiting {
		if q.ID == queuedID.Int64 {
			return core.SentOwnerMessage{RunID: active, Queued: &q, Repeat: true}, true, nil
		}
	}
	return core.SentOwnerMessage{}, false, fmt.Errorf("queued message %d of client id %s is gone", queuedID.Int64, message.ClientID)
}

// OwnerMessageSent reports whether the conversation has a message the client
// sent under clientID.
func (s *Store) OwnerMessageSent(ctx context.Context, sessionID, clientID string) (bool, error) {
	var n int
	if err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM owner_message_sends WHERE session_id = ? AND client_id = ?`, sessionID, clientID).Scan(&n); err != nil {
		return false, fmt.Errorf("owner message %s of %s: %w", clientID, sessionID, err)
	}
	return n > 0, nil
}

// LatestOwnerMessageAt returns when the owner last wrote in the conversation:
// the time of its newest message of theirs, or the zero time when they never
// wrote there. A message that still waits for a run does not count.
func (s *Store) LatestOwnerMessageAt(ctx context.Context, sessionID string) (time.Time, error) {
	var at sql.NullString
	if err := s.db.QueryRowContext(ctx, `SELECT MAX(created_at) FROM session_messages WHERE session_id = ? AND role = 'user'`, sessionID).Scan(&at); err != nil {
		return time.Time{}, fmt.Errorf("latest owner message of %s: %w", sessionID, err)
	}
	if !at.Valid {
		return time.Time{}, nil
	}
	return ParseTimestamp(at.String, "session_messages.created_at")
}

// TakeQueuedMessages implements core.SessionStore.
func (s *Store) TakeQueuedMessages(ctx context.Context, runID string) ([]core.SessionMessageRecord, error) {
	var taken []core.SessionMessageRecord
	err := s.Transaction(ctx, func(tx *sql.Tx) error {
		queued, turn, err := queuedForRun(ctx, tx, runID)
		if err != nil {
			return err
		}
		for _, message := range queued {
			// Files reach the host before a run starts, so a message
			// that sends them waits for the next run, and so do the ones after it.
			if len(message.FileIDs) > 0 {
				break
			}
			record, err := takeIntoRun(ctx, tx, message, runID, turn)
			if err != nil {
				return err
			}
			taken = append(taken, record)
		}
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("take queued messages for run %s: %w", runID, err)
	}
	return taken, nil
}

// TakeQueuedMessage implements core.SessionStore.
func (s *Store) TakeQueuedMessage(ctx context.Context, runID string, queuedID int64) error {
	err := s.Transaction(ctx, func(tx *sql.Tx) error {
		queued, turn, err := queuedForRun(ctx, tx, runID)
		if err != nil {
			return err
		}
		i := slices.IndexFunc(queued, func(m core.QueuedMessage) bool { return m.ID == queuedID })
		if i < 0 {
			return errors.New("it does not wait for the run")
		}
		_, err = takeIntoRun(ctx, tx, queued[i], runID, turn)
		return err
	})
	if err != nil {
		return fmt.Errorf("take queued message %d for run %s: %w", queuedID, runID, err)
	}
	return nil
}

// queuedForRun lists the messages that wait for runID, with the run's turn;
// none wait for a run that does not run.
func queuedForRun(ctx context.Context, tx *sql.Tx, runID string) ([]core.QueuedMessage, int, error) {
	var sessionID, status string
	var turn int
	err := tx.QueryRowContext(ctx, `SELECT session_id, turn_index, status FROM runs WHERE run_id = ?`, runID).Scan(&sessionID, &turn, &status)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, 0, fmt.Errorf("%w: %s", core.ErrRunNotFound, runID)
	}
	if err != nil || status != string(core.RunStatusRunning) || sessionID == "" {
		return nil, 0, err
	}
	queued, err := queuedMessagesIn(ctx, tx, sessionID)
	return queued, turn, err
}

// takeIntoRun moves message into its conversation as a further input of
// runID and records it on the run.
func takeIntoRun(ctx context.Context, tx *sql.Tx, message core.QueuedMessage, runID string, turn int) (core.SessionMessageRecord, error) {
	record, err := takeQueuedMessage(ctx, tx, message, runID, turn)
	if err != nil {
		return record, err
	}
	payload := map[string]any{
		"queued_id":  strconv.FormatInt(message.ID, 10),
		"message_id": strconv.FormatInt(record.ID, 10),
		"text":       record.Content,
	}
	if len(message.FileIDs) > 0 {
		all, err := threadFilesIn(ctx, tx, message.SessionID)
		if err != nil {
			return record, err
		}
		files := []map[string]any{}
		for _, file := range all {
			if file.MessageID == record.ID {
				files = append(files, map[string]any{"id": file.ID, "name": file.Name, "mime_type": file.MIME, "size_bytes": file.Size})
			}
		}
		payload["files"] = files
	}
	_, err = appendEvent(ctx, tx, runID, "run.input", payload)
	return record, err
}

// StartQueuedRun implements core.SessionStore.
func (s *Store) StartQueuedRun(ctx context.Context, sessionID, runID string) (*core.RunStart, error) {
	var start *core.RunStart
	err := s.Transaction(ctx, func(tx *sql.Tx) error {
		active, err := ActiveRunOf(ctx, tx, sessionID)
		if err != nil || active != "" {
			return err
		}
		start, err = startQueuedRun(ctx, tx, s.process, sessionID, runID, nil)
		return err
	})
	if err != nil {
		return nil, fmt.Errorf("start queued run in %s: %w", sessionID, err)
	}
	return start, nil
}

// ListQueuedMessages implements core.SessionStore.
func (s *Store) ListQueuedMessages(ctx context.Context, sessionID string) ([]core.QueuedMessage, error) {
	messages, err := queuedMessagesIn(ctx, s.db, sessionID)
	if err != nil {
		return nil, fmt.Errorf("list queued messages of %s: %w", sessionID, err)
	}
	return messages, nil
}

// ListQueuedSessions implements core.SessionStore.
func (s *Store) ListQueuedSessions(ctx context.Context) ([]string, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT DISTINCT session_id FROM queued_messages ORDER BY session_id`)
	if err != nil {
		return nil, fmt.Errorf("list queued sessions: %w", err)
	}
	return stringRows(rows)
}

// ActiveRunOf names the newest run of the conversation that runs or waits
// for the owner, else "". Sub-runs belong to the run that delegated them.
// ActiveRunInSession is the conversation's run that runs or waits for the
// owner, the newest when there are several, or "" when none does: the one
// rule for a busy conversation.
func (s *Store) ActiveRunInSession(ctx context.Context, sessionID string) (string, error) {
	runID, err := ActiveRunOf(ctx, s.db, sessionID)
	if err != nil {
		return "", fmt.Errorf("active run of %s: %w", sessionID, err)
	}
	return runID, nil
}

func ActiveRunOf(ctx context.Context, q Querier, sessionID string) (string, error) {
	var runID string
	err := q.QueryRowContext(ctx, `SELECT run_id FROM runs r WHERE session_id = ? AND status IN (?, ?) AND `+notSubRun("r")+` ORDER BY created_at DESC, run_id DESC LIMIT 1`,
		sessionID, string(core.RunStatusRunning), string(core.RunStatusInterrupted)).Scan(&runID)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	return runID, err
}

// queueMessage stores message as waiting in its conversation and sets its id.
// Its files must be unsent owner files of the conversation that no other
// queued message sends.
func queueMessage(ctx context.Context, tx *sql.Tx, message *core.QueuedMessage) error {
	files, err := json.Marshal(message.FileIDs)
	if err != nil {
		return err
	}
	if len(message.FileIDs) > 0 {
		var unsent, taken int
		if err := tx.QueryRowContext(ctx, `SELECT
			(SELECT COUNT(*) FROM thread_files WHERE session_id = ?1 AND origin = 'owner' AND message_id = 0 AND file_id IN (SELECT value FROM json_each(?2))),
			(SELECT COUNT(*) FROM queued_messages q, json_each(q.file_ids) f WHERE q.session_id = ?1 AND f.value IN (SELECT value FROM json_each(?2)))`,
			message.SessionID, string(files)).Scan(&unsent, &taken); err != nil {
			return err
		}
		if unsent != len(message.FileIDs) || taken > 0 {
			return fmt.Errorf("%w: a queued message sends unsent owner files of thread %s that no other queued message sends", core.ErrInvalidThreadFile, message.SessionID)
		}
	}
	result, err := tx.ExecContext(ctx, `INSERT INTO queued_messages(session_id, content, file_ids, created_at) VALUES(?, ?, ?, ?)`,
		message.SessionID, message.Content, string(files), FormatTimestamp(message.CreatedAt))
	if err != nil {
		return err
	}
	if message.ID, err = result.LastInsertId(); err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, `UPDATE sessions SET updated_at = ? WHERE session_id = ?`, FormatTimestamp(message.CreatedAt), message.SessionID)
	return err
}

// startQueuedRun creates runID in the conversation as its next turn, on the
// messages queued there followed by extra, and returns nil when there are
// none. The messages become the turn's input in the order they were sent.
func startQueuedRun(ctx context.Context, tx *sql.Tx, process, sessionID, runID string, extra *core.QueuedMessage) (*core.RunStart, error) {
	queued, err := queuedMessagesIn(ctx, tx, sessionID)
	if err != nil {
		return nil, err
	}
	if extra != nil {
		queued = append(queued, *extra)
	}
	if len(queued) == 0 {
		return nil, nil
	}
	start := &core.RunStart{RunID: runID, SessionID: sessionID}
	if err := tx.QueryRowContext(ctx, `SELECT COALESCE(MAX(turn_index), 0) + 1 FROM session_messages WHERE session_id = ?`, sessionID).Scan(&start.TurnIndex); err != nil {
		return nil, err
	}
	var texts []string
	for _, message := range queued {
		record, err := takeQueuedMessage(ctx, tx, message, runID, start.TurnIndex)
		if err != nil {
			return nil, err
		}
		start.Messages = append(start.Messages, record)
		start.FileIDs = append(start.FileIDs, message.FileIDs...)
		if record.Content != "" {
			texts = append(texts, record.Content)
		}
	}
	start.Input = strings.Join(texts, "\n\n")
	if err := insertRun(ctx, tx, process, runID, sessionID, start.TurnIndex, start.Input, time.Now()); err != nil {
		return nil, err
	}
	return start, nil
}

// takeQueuedMessage writes message into its conversation as an input of runID
// in turn, sends its files with it and drops it from the queue. A message
// that never waited has no id.
func takeQueuedMessage(ctx context.Context, tx *sql.Tx, message core.QueuedMessage, runID string, turn int) (core.SessionMessageRecord, error) {
	record := core.SessionMessageRecord{SessionID: message.SessionID, TurnIndex: turn, Role: "user", Content: message.Content, RunID: runID, CreatedAt: message.CreatedAt}
	if err := insertSessionMessage(ctx, tx, &record, time.Now()); err != nil {
		return record, err
	}
	if len(message.FileIDs) > 0 {
		if err := attachThreadFiles(ctx, tx, message.SessionID, record.ID, message.FileIDs); err != nil {
			return record, err
		}
	}
	if message.ID > 0 {
		if _, err := tx.ExecContext(ctx, `DELETE FROM queued_messages WHERE id = ?`, message.ID); err != nil {
			return record, err
		}
		if _, err := tx.ExecContext(ctx, `UPDATE owner_message_sends SET queued_id = NULL, message_id = ? WHERE queued_id = ?`, record.ID, message.ID); err != nil {
			return record, err
		}
	}
	return record, nil
}

func queuedMessagesIn(ctx context.Context, q Querier, sessionID string) ([]core.QueuedMessage, error) {
	rows, err := q.QueryContext(ctx, `SELECT id, session_id, content, file_ids, created_at FROM queued_messages WHERE session_id = ? ORDER BY id`, sessionID)
	if err != nil {
		return nil, err
	}
	messages := []core.QueuedMessage{}
	err = scanRows(rows, func(scan func(...any) error) error {
		var message core.QueuedMessage
		var files, created string
		if err := scan(&message.ID, &message.SessionID, &message.Content, &files, &created); err != nil {
			return err
		}
		if err := json.Unmarshal([]byte(files), &message.FileIDs); err != nil {
			return fmt.Errorf("queued message %d files: %w", message.ID, err)
		}
		var err error
		if message.CreatedAt, err = ParseTimestamp(created, "queued_message.created_at"); err != nil {
			return err
		}
		messages = append(messages, message)
		return nil
	})
	return messages, err
}

// OpenAgentTurn creates runID in the conversation for a turn its agent
// started on its own, on a wake message holding input, unless a run of the
// conversation runs or waits for the owner; it returns nil then. The check
// and the run are one transaction, so a conversation never has two runs
// going.
func (s *Store) OpenAgentTurn(ctx context.Context, sessionID, runID, input string) (*core.RunStart, error) {
	input = strings.TrimSpace(input)
	if sessionID == "" || runID == "" || input == "" {
		return nil, errors.New("open agent turn: sessionID, runID and input are required")
	}
	var start *core.RunStart
	err := s.Transaction(ctx, func(tx *sql.Tx) error {
		if err := RequireSession(ctx, tx, sessionID); err != nil {
			return err
		}
		active, err := ActiveRunOf(ctx, tx, sessionID)
		if err != nil || active != "" {
			return err
		}
		start = &core.RunStart{RunID: runID, SessionID: sessionID, Input: input}
		if err := tx.QueryRowContext(ctx, `SELECT COALESCE(MAX(turn_index), 0) + 1 FROM session_messages WHERE session_id = ?`, sessionID).Scan(&start.TurnIndex); err != nil {
			return err
		}
		now := time.Now()
		record := core.SessionMessageRecord{SessionID: sessionID, TurnIndex: start.TurnIndex, Role: core.MessageRoleWake, Content: input, RunID: runID, CreatedAt: now.UTC()}
		if err := insertSessionMessage(ctx, tx, &record, now); err != nil {
			return err
		}
		start.Messages = []core.SessionMessageRecord{record}
		return insertRun(ctx, tx, s.process, runID, sessionID, start.TurnIndex, input, now)
	})
	if err != nil {
		return nil, fmt.Errorf("open agent turn in %s: %w", sessionID, err)
	}
	return start, nil
}
