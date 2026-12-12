package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/ycvk/acorn/internal/core"
	"github.com/ycvk/acorn/internal/redact"
)

func (s *Store) RegisterMemorySource(ctx context.Context, source core.MemorySource) (core.MemorySource, error) {
	if source.ID == "" || source.Kind == "" || source.ObjectID == "" || source.Version == "" || source.Speaker == "" || source.RecordedAt.IsZero() {
		return source, errors.New("memory source requires id, kind, object_id, version, speaker and recorded_at")
	}
	err := s.Transaction(ctx, func(tx *sql.Tx) error { return RegisterSource(ctx, tx, source) })
	if err != nil {
		return core.MemorySource{}, err
	}
	return s.LoadMemorySource(ctx, source.ID)
}

func RegisterSource(ctx context.Context, q Querier, source core.MemorySource) error {
	result, err := q.ExecContext(ctx, `INSERT OR IGNORE INTO memory_sources(id,kind,object_id,version,speaker,session_id,run_id,body,recorded_at,occurred_at) VALUES(?,?,?,?,?,?,?,?,?,?)`, source.ID, source.Kind, source.ObjectID, source.Version, source.Speaker, source.SessionID, source.RunID, source.Body, FormatTimestamp(source.RecordedAt), FormatZeroableTimestamp(source.OccurredAt))
	if err != nil {
		return fmt.Errorf("register source %s: %w", source.ID, err)
	}
	n, err := result.RowsAffected()
	if err != nil {
		return err
	}
	if n == 0 {
		var body, version, speaker string
		if err := q.QueryRowContext(ctx, `SELECT body,version,speaker FROM memory_sources WHERE id=?`, source.ID).Scan(&body, &version, &speaker); err != nil {
			return err
		}
		if body != source.Body || version != source.Version || speaker != source.Speaker {
			return fmt.Errorf("%w: source %s already has a different version", core.ErrMemoryConflict, source.ID)
		}
		return nil
	}
	if source.Speaker == "assistant" && source.RunID != "" {
		if _, err := q.ExecContext(ctx, `INSERT OR IGNORE INTO memory_source_links(source_id,parent_id) SELECT ?,source_id FROM context_snapshot_refs WHERE run_id=? AND source_id<>'' AND source_id<>?`, source.ID, source.RunID, source.ID); err != nil {
			return err
		}
	}
	// Only the owner's own words are extracted automatically. Tool results,
	// external documents and watch items stay registered as sources that
	// evidence can cite, but nothing is extracted from them.
	if source.Speaker == "owner" && source.Kind != core.MemoryRequestSource {
		_, err := q.ExecContext(ctx, `INSERT OR IGNORE INTO memory_jobs(operation,object_id,version,available_at,created_at) VALUES('extract',?,?,?,?)`, source.ID, source.Version, FormatTimestamp(source.RecordedAt), FormatTimestamp(source.RecordedAt))
		return err
	}
	return nil
}

// SourceView selects how a resolved source's content is rendered.
type SourceView int

const (
	// SourceStored is the unfiltered content, for the store's own checks.
	SourceStored SourceView = iota
	// SourceThread is the conversation the agent continues: owner exclusions
	// apply and credentials stay, so a key or code the owner hands over remains
	// usable in its thread.
	SourceThread
	// SourceMemory is what memory processing, evidence checks, recall and
	// memory_read see: owner exclusions apply and credentials are redacted.
	SourceMemory
)

// LoadMemorySource reads a source as memory sees it.
func (s *Store) LoadMemorySource(ctx context.Context, id string) (core.MemorySource, error) {
	return LoadSource(ctx, s.db, id, SourceMemory, s.ext.ReadSource)
}

// LoadThreadSource reads a source as thread history.
func (s *Store) LoadThreadSource(ctx context.Context, id string) (core.MemorySource, error) {
	return LoadSource(ctx, s.db, id, SourceThread, s.ext.ReadSource)
}

// LoadSource reads a source in view. The kernel resolves the content of its
// messages, tool events and trigger events; read resolves the kinds its owner
// registers, and every other kind is its body.
func LoadSource(ctx context.Context, q Querier, id string, view SourceView, read SourceReader) (core.MemorySource, error) {
	var source core.MemorySource
	var recorded, occurred string
	err := q.QueryRowContext(ctx, `SELECT id,kind,object_id,version,speaker,session_id,run_id,body,recorded_at,occurred_at FROM memory_sources WHERE id=?`, id).Scan(&source.ID, &source.Kind, &source.ObjectID, &source.Version, &source.Speaker, &source.SessionID, &source.RunID, &source.Body, &recorded, &occurred)
	if errors.Is(err, sql.ErrNoRows) {
		return source, fmt.Errorf("%w: source %s", core.ErrMemoryNotFound, id)
	}
	if err != nil {
		return source, err
	}
	if source.RecordedAt, err = ParseTimestamp(recorded, "memory_sources.recorded_at"); err != nil {
		return source, err
	}
	if source.OccurredAt, err = ParseOptionalTime(occurred, "memory_sources.occurred_at"); err != nil {
		return source, err
	}
	source.Content = source.Body
	var quotes []string
	if view != SourceStored {
		if quotes, err = sourceExclusionQuotes(ctx, q, id); err != nil {
			return source, err
		}
		// A wholly excluded source is read without its content, which a
		// deleted thread no longer has.
		if slices.Contains(quotes, "") {
			source.Excluded, source.Content = true, ""
			return source, fmt.Errorf("%w: source %s", core.ErrMemoryExcluded, id)
		}
	}
	switch source.Kind {
	case "trigger":
		err = q.QueryRowContext(ctx, `SELECT skill||'/'||trigger_name||' '||event_key||char(10)||text FROM skill_trigger_events WHERE id=?`, source.ObjectID).Scan(&source.Content)
	case "message":
		err = q.QueryRowContext(ctx, `SELECT content FROM session_messages WHERE id=?`, source.ObjectID).Scan(&source.Content)
	case "event":
		var payload, kind string
		err = q.QueryRowContext(ctx, `SELECT payload_json,kind FROM events WHERE sequence=?`, source.ObjectID).Scan(&payload, &kind)
		if err == nil {
			var event struct {
				ToolName string `json:"tool_name"`
				Output   string `json:"output"`
				Error    string `json:"error"`
			}
			if err = json.Unmarshal([]byte(payload), &event); err == nil {
				source.ToolName = event.ToolName
				source.Outcome = strings.TrimPrefix(kind, "tool.call.")
				source.Content = event.Output
				if source.Outcome == "failed" {
					source.Content = event.Error
				}
			}
		}
	default:
		if read != nil {
			var content string
			var owned bool
			if content, owned, err = read(ctx, q, source); owned && err == nil {
				source.Content = content
			}
		}
	}
	if err != nil {
		return source, fmt.Errorf("resolve memory source %s: %w", id, err)
	}
	if view == SourceStored {
		return source, nil
	}
	source.Excluded = len(quotes) > 0
	source.Content = redact.Render(source.Content, quotes, view == SourceMemory)
	if source.Content == "" && source.Excluded {
		return source, fmt.Errorf("%w: source %s", core.ErrMemoryExcluded, id)
	}
	return source, nil
}

// sourceExclusionQuotes lists the exclusions of a source; "" excludes it whole.
func sourceExclusionQuotes(ctx context.Context, q Querier, id string) ([]string, error) {
	rows, err := q.QueryContext(ctx, `SELECT quote FROM memory_exclusions WHERE source_id=?`, id)
	if err != nil {
		return nil, err
	}
	var quotes []string
	err = scanRows(rows, func(scan func(...any) error) error {
		var quote string
		if err := scan(&quote); err != nil {
			return err
		}
		quotes = append(quotes, quote)
		return nil
	})
	return quotes, err
}

func (s *Store) RunMemorySources(ctx context.Context, runID string) ([]core.MemorySource, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT id FROM memory_sources WHERE run_id=? ORDER BY recorded_at,id`, runID)
	if err != nil {
		return nil, err
	}
	ids, err := stringRows(rows)
	if err != nil {
		return nil, err
	}
	return ResolveSources(ctx, s.db, ids, SourceThread, s.ext.ReadSource)
}

// ResolveSources loads the sources ids in view, leaving out the excluded ones.
func ResolveSources(ctx context.Context, q Querier, ids []string, view SourceView, read SourceReader) ([]core.MemorySource, error) {
	result := make([]core.MemorySource, 0, len(ids))
	for _, id := range ids {
		source, err := LoadSource(ctx, q, id, view, read)
		if errors.Is(err, core.ErrMemoryExcluded) {
			continue
		}
		if err != nil {
			return nil, err
		}
		result = append(result, source)
	}
	return result, nil
}

func stringRows(rows *sql.Rows) ([]string, error) {
	var out []string
	err := scanRows(rows, func(scan func(...any) error) error {
		var id string
		if err := scan(&id); err != nil {
			return err
		}
		out = append(out, id)
		return nil
	})
	return out, err
}

// MemoryEpoch reads the exclusion epoch on the read pool, beside the writer;
// runs check it before every model and tool call.
func (s *Store) MemoryEpoch(ctx context.Context) (int64, error) { return Epoch(ctx, s.read) }

func Epoch(ctx context.Context, q Querier) (int64, error) {
	var epoch int64
	err := q.QueryRowContext(ctx, `SELECT epoch FROM memory_state WHERE id=1`).Scan(&epoch)
	return epoch, err
}
