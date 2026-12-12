package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/ycvk/acorn/internal/core"
	"github.com/ycvk/acorn/internal/oak/domain"
	kernel "github.com/ycvk/acorn/internal/store"
)

// SaveConcern writes a concern's next revision. A new concern belongs to
// concern.ThreadID, which must exist; a revision keeps the stored thread and
// fails with core.ErrMemoryExcluded once that conversation was deleted. A
// revision without a title, outcome or record links keeps the stored ones,
// and whether it watches a question stays as it was created.
// Resolving needs the owner's confirmation or a tool result as source, and
// only the owner's confirmation for a concern with an outcome. A watched
// question is opened under checkNewQuestion, and resolving one schedules
// telling the owner in the same transaction.
func (s *Store) SaveConcern(ctx context.Context, concern domain.MemoryConcern, expected int64) (domain.MemoryConcern, error) {
	if strings.TrimSpace(concern.Reason) == "" || concern.SourceID == "" || concern.UpdatedAt.IsZero() {
		return domain.MemoryConcern{}, errors.New("concern requires reason, source_id and updated_at")
	}
	if concern.ID == "" && strings.TrimSpace(concern.Title) == "" {
		return domain.MemoryConcern{}, errors.New("new concern requires title")
	}
	if !slices.Contains([]string{"active", "waiting", "resolved", "released"}, concern.State) {
		return domain.MemoryConcern{}, errors.New("concern state must be active, waiting, resolved or released")
	}
	concern.RecordIDs = kernel.UniqueStrings(concern.RecordIDs)
	err := s.Transaction(ctx, func(tx *sql.Tx) error {
		source, err := kernel.LoadSource(ctx, tx, concern.SourceID, kernel.SourceMemory, readSource)
		if err != nil {
			return err
		}
		if concern.ID == "" {
			concern.ID = memoryID("concern", concern.Title, concern.SourceID)
		}
		prior, err := nextConcernRevision(ctx, tx, &concern, expected, source)
		if err != nil {
			return err
		}
		if err := requireConcernThread(ctx, tx, concern); err != nil {
			return err
		}
		if err := checkConcernResolution(concern, source); err != nil {
			return err
		}
		if err := writeConcernRevision(ctx, tx, concern); err != nil {
			return err
		}
		if concern.Question && concern.State == "resolved" && prior != "resolved" {
			return scheduleQuestionAnswer(ctx, tx, concern, source)
		}
		return nil
	})
	if err != nil {
		return domain.MemoryConcern{}, fmt.Errorf("save concern: %w", err)
	}
	return concern, nil
}

// nextConcernRevision makes concern the next revision of the stored one,
// carrying over what it leaves out, or checks it as a new concern; it
// returns the stored state, "" for a new concern.
func nextConcernRevision(ctx context.Context, tx *sql.Tx, concern *domain.MemoryConcern, expected int64, source core.MemorySource) (string, error) {
	var revision int64
	var title, created, thread, outcome, state string
	var question bool
	err := tx.QueryRowContext(ctx, `SELECT title,revision,created_at,thread_id,outcome,question,state FROM memory_concerns WHERE id=?`, concern.ID).Scan(&title, &revision, &created, &thread, &outcome, &question, &state)
	switch {
	case err == nil:
		if expected != revision {
			return "", core.ErrMemoryConflict
		}
		concern.Question = question
		if concern.CreatedAt, err = kernel.ParseTimestamp(created, "concern created_at"); err != nil {
			return "", err
		}
		concern.Revision = revision + 1
		concern.ThreadID = thread
		if strings.TrimSpace(concern.Title) == "" {
			concern.Title = title
		}
		if concern.Outcome == "" {
			concern.Outcome = outcome
		}
		if len(concern.RecordIDs) == 0 {
			rows, err := tx.QueryContext(ctx, `SELECT record_id FROM memory_concern_records WHERE concern_id=? AND revision=? ORDER BY rowid`, concern.ID, revision)
			if err != nil {
				return "", err
			}
			if concern.RecordIDs, err = stringRows(rows); err != nil {
				return "", err
			}
		}
		return state, nil
	case errors.Is(err, sql.ErrNoRows):
		if expected != 0 {
			return "", core.ErrMemoryConflict
		}
		if strings.TrimSpace(concern.Title) == "" {
			return "", errors.New("new concern requires title")
		}
		if concern.ThreadID == "" {
			return "", errors.New("new concern requires thread_id")
		}
		if concern.Question {
			if err := checkNewQuestion(ctx, tx, *concern, source); err != nil {
				return "", err
			}
		}
		concern.CreatedAt = concern.UpdatedAt
		concern.Revision = 1
		return "", nil
	default:
		return "", err
	}
}

// requireConcernThread refuses a concern whose conversation is gone: a new
// one names a conversation that does not exist, an old one's was deleted.
func requireConcernThread(ctx context.Context, tx *sql.Tx, concern domain.MemoryConcern) error {
	var open int
	if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM sessions WHERE session_id=?`, concern.ThreadID).Scan(&open); err != nil {
		return err
	}
	switch {
	case open == 0 && concern.Revision == 1:
		return fmt.Errorf("%w: concern thread_id %s", core.ErrSessionNotFound, concern.ThreadID)
	case open == 0:
		return fmt.Errorf("%w: concern %s belongs to a deleted conversation", core.ErrMemoryExcluded, concern.ID)
	}
	return nil
}

// checkConcernResolution checks who may resolve a concern: the owner when it
// has an outcome, else the owner or what a tool did.
func checkConcernResolution(concern domain.MemoryConcern, source core.MemorySource) error {
	if concern.State != "resolved" {
		return nil
	}
	switch {
	case concern.Outcome != "" && source.Speaker != "owner":
		return errors.New("a concern with an outcome is resolved only by the owner's confirmation; cite the owner's message")
	case source.Speaker != "owner" && source.Speaker != "tool":
		return errors.New("resolving a concern requires owner confirmation or execution evidence")
	}
	return nil
}

// writeConcernRevision stores concern as its current row, its revision and
// the records the revision links, each of which must exist.
func writeConcernRevision(ctx context.Context, tx *sql.Tx, concern domain.MemoryConcern) error {
	for _, id := range concern.RecordIDs {
		if _, err := loadMemoryRecord(ctx, tx, id); err != nil {
			return err
		}
	}
	reviewAt, updatedAt := kernel.FormatZeroableTimestamp(concern.ReviewAt), kernel.FormatTimestamp(concern.UpdatedAt)
	if _, err := tx.ExecContext(ctx, `INSERT INTO memory_concerns(id,title,state,reason,source_id,revision,review_at,created_at,updated_at,thread_id,outcome,question) VALUES(?,?,?,?,?,?,?,?,?,?,?,?) ON CONFLICT(id) DO UPDATE SET title=excluded.title,state=excluded.state,reason=excluded.reason,source_id=excluded.source_id,revision=excluded.revision,review_at=excluded.review_at,updated_at=excluded.updated_at,outcome=excluded.outcome`, concern.ID, concern.Title, concern.State, concern.Reason, concern.SourceID, concern.Revision, reviewAt, kernel.FormatTimestamp(concern.CreatedAt), updatedAt, concern.ThreadID, concern.Outcome, concern.Question); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO memory_concern_revisions(concern_id,revision,title,state,reason,source_id,review_at,at,outcome) VALUES(?,?,?,?,?,?,?,?,?)`, concern.ID, concern.Revision, concern.Title, concern.State, concern.Reason, concern.SourceID, reviewAt, updatedAt, concern.Outcome); err != nil {
		return err
	}
	for _, id := range concern.RecordIDs {
		if _, err := tx.ExecContext(ctx, `INSERT INTO memory_concern_records(concern_id,revision,record_id) VALUES(?,?,?)`, concern.ID, concern.Revision, id); err != nil {
			return err
		}
	}
	return nil
}

// checkNewQuestion refuses a watched question that is not opened from the
// owner's own message, that also has an outcome, or that would be one more
// than domain.MaxWatchedQuestions.
func checkNewQuestion(ctx context.Context, tx *sql.Tx, concern domain.MemoryConcern, source core.MemorySource) error {
	switch {
	case source.Kind != "message" || source.Speaker != "owner":
		return errors.New("a watched question is opened from the owner's own message; cite that message as source_id")
	case concern.Outcome != "":
		return errors.New("a concern watches a question or has an outcome, not both")
	}
	var watched int
	if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM memory_concerns c WHERE c.question=1 AND c.state='active' AND `+visibleConcern).Scan(&watched); err != nil {
		return err
	}
	if watched >= domain.MaxWatchedQuestions {
		return fmt.Errorf("%d questions are already watched, the most at once; this one is not watched, so do not tell the owner it is", watched)
	}
	return nil
}

// scheduleQuestionAnswer makes the commitment that tells the owner a watched
// question has a new answer, in the conversation they asked in. A run in
// that conversation is telling them already and needs none.
func scheduleQuestionAnswer(ctx context.Context, tx *sql.Tx, concern domain.MemoryConcern, source core.MemorySource) error {
	session := source.SessionID
	if session == "" {
		if err := tx.QueryRowContext(ctx, `SELECT session_id FROM runs WHERE run_id=?`, source.RunID).Scan(&session); err != nil {
			return fmt.Errorf("conversation of run %s: %w", source.RunID, err)
		}
	}
	if session == concern.ThreadID {
		return nil
	}
	at := kernel.FormatTimestamp(concern.UpdatedAt)
	_, err := tx.ExecContext(ctx, `INSERT INTO commitments(content,state,session_id,source_run_id,concern_id,wake_at,recurrence,created_at,updated_at) VALUES(?,'scheduled',?,?,?,?,'',?,?)`, concern.Title, concern.ThreadID, source.RunID, concern.ID, at, at, at)
	return err
}

// ReleaseStaleQuestions releases the watched questions asked before
// askedBefore that still have no new answer, each with a revision that keeps
// its source and a reason dated on the owner's calendar in loc, and returns
// those it released. A question that fails to release does not hold back the
// others; the failures come back joined with the ones released.
func (s *Store) ReleaseStaleQuestions(ctx context.Context, askedBefore, now time.Time, loc *time.Location) ([]domain.MemoryConcern, error) {
	concerns, err := s.ListConcerns(ctx, true)
	if err != nil {
		return nil, err
	}
	released := []domain.MemoryConcern{}
	var errs []error
	for _, c := range concerns {
		if !c.Question || c.State != "active" || !c.CreatedAt.Before(askedBefore) {
			continue
		}
		next := domain.MemoryConcern{ID: c.ID, State: "released", Reason: fmt.Sprintf("watched since %s without a new answer", c.CreatedAt.In(loc).Format("2006-01-02")), SourceID: c.SourceID, UpdatedAt: now}
		saved, err := s.SaveConcern(ctx, next, c.Revision)
		if err != nil {
			errs = append(errs, fmt.Errorf("release watched question %s: %w", c.ID, err))
			continue
		}
		released = append(released, saved)
	}
	return released, errors.Join(errs...)
}

// visibleConcern holds for a concern c whose conversation still exists, whose
// source is not excluded and whose current records are not excluded.
const visibleConcern = `EXISTS(SELECT 1 FROM sessions t WHERE t.session_id=c.thread_id)
 AND NOT EXISTS(SELECT 1 FROM memory_exclusions x WHERE x.source_id=c.source_id)
 AND NOT EXISTS(SELECT 1 FROM memory_concern_records l JOIN memory_records r ON r.id=l.record_id WHERE l.concern_id=c.id AND l.revision=c.revision AND r.excluded=1)`

// ListConcerns leaves out concerns whose source or linked records were
// forgotten and those created in a conversation the owner deleted.
func (s *Store) ListConcerns(ctx context.Context, activeOnly bool) ([]domain.MemoryConcern, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT c.id,c.title,c.state,c.reason,c.source_id,c.revision,c.review_at,c.created_at,c.updated_at,c.thread_id,c.outcome,c.question,
 (SELECT json_group_array(l.record_id) FROM (SELECT record_id FROM memory_concern_records WHERE concern_id=c.id AND revision=c.revision ORDER BY rowid) l)
 FROM memory_concerns c WHERE (?=0 OR c.state IN ('active','waiting')) AND `+visibleConcern+`
 ORDER BY c.id`, activeOnly)
	if err != nil {
		return nil, err
	}
	out := []domain.MemoryConcern{}
	err = scanRows(rows, func(scan func(...any) error) error {
		var c domain.MemoryConcern
		var reviewAt, created, updated, records string
		if err := scan(&c.ID, &c.Title, &c.State, &c.Reason, &c.SourceID, &c.Revision, &reviewAt, &created, &updated, &c.ThreadID, &c.Outcome, &c.Question, &records); err != nil {
			return err
		}
		var err error
		if c.ReviewAt, err = kernel.ParseOptionalTime(reviewAt, "concern review_at"); err != nil {
			return err
		}
		if c.CreatedAt, err = kernel.ParseTimestamp(created, "concern created_at"); err != nil {
			return err
		}
		if c.UpdatedAt, err = kernel.ParseTimestamp(updated, "concern updated_at"); err != nil {
			return err
		}
		if err := json.Unmarshal([]byte(records), &c.RecordIDs); err != nil {
			return err
		}
		out = append(out, c)
		return nil
	})
	return out, err
}

// DeletedThreadConcernIDs lists the concerns created in conversations the
// owner deleted.
func (s *Store) DeletedThreadConcernIDs(ctx context.Context) ([]string, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT id FROM memory_concerns c WHERE NOT EXISTS(SELECT 1 FROM sessions t WHERE t.session_id=c.thread_id) ORDER BY id`)
	if err != nil {
		return nil, fmt.Errorf("list concerns of deleted conversations: %w", err)
	}
	return stringRows(rows)
}
