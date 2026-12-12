package store

import (
	"context"
	"database/sql"
	"fmt"
)

const memorySchema = `
CREATE TABLE IF NOT EXISTS memory_sources (
 id TEXT PRIMARY KEY, kind TEXT NOT NULL, object_id TEXT NOT NULL, version TEXT NOT NULL,
 speaker TEXT NOT NULL, session_id TEXT NOT NULL DEFAULT '', run_id TEXT NOT NULL DEFAULT '',
 body TEXT NOT NULL DEFAULT '', recorded_at TEXT NOT NULL, occurred_at TEXT NOT NULL DEFAULT '',
 UNIQUE(kind, object_id, version)
);
CREATE TABLE IF NOT EXISTS memory_state (id INTEGER PRIMARY KEY CHECK(id=1), epoch INTEGER NOT NULL, request_run_id TEXT NOT NULL DEFAULT '');
INSERT OR IGNORE INTO memory_state(id,epoch) VALUES(1,0);
CREATE TABLE IF NOT EXISTS memory_exclusions (
 id INTEGER PRIMARY KEY AUTOINCREMENT, epoch INTEGER NOT NULL, source_id TEXT NOT NULL REFERENCES memory_sources(id),
 quote TEXT NOT NULL DEFAULT '', request_source_id TEXT NOT NULL REFERENCES memory_sources(id),
 reason TEXT NOT NULL, created_at TEXT NOT NULL, UNIQUE(source_id,quote)
);
CREATE TABLE IF NOT EXISTS memory_source_links (
 source_id TEXT NOT NULL REFERENCES memory_sources(id), parent_id TEXT NOT NULL REFERENCES memory_sources(id),
 CHECK(source_id <> parent_id), PRIMARY KEY(source_id,parent_id)
);
CREATE TABLE IF NOT EXISTS thread_summaries (
 session_id TEXT PRIMARY KEY, through_message_id INTEGER NOT NULL, epoch INTEGER NOT NULL,
 content TEXT NOT NULL, updated_at TEXT NOT NULL
);
-- The sources a summary covers.
CREATE TABLE IF NOT EXISTS thread_summary_sources (
 session_id TEXT NOT NULL REFERENCES thread_summaries(session_id), source_id TEXT NOT NULL REFERENCES memory_sources(id),
 PRIMARY KEY(session_id, source_id)
);
CREATE TABLE IF NOT EXISTS context_snapshot_refs (
 hash TEXT NOT NULL, run_id TEXT NOT NULL, source_id TEXT NOT NULL DEFAULT '', record_id TEXT NOT NULL DEFAULT '',
 epoch INTEGER NOT NULL, PRIMARY KEY(hash,run_id,source_id,record_id)
);
CREATE INDEX IF NOT EXISTS idx_memory_sources_run ON memory_sources(run_id);
CREATE INDEX IF NOT EXISTS idx_memory_sources_session ON memory_sources(session_id,recorded_at);
CREATE INDEX IF NOT EXISTS idx_memory_source_links_parent ON memory_source_links(parent_id,source_id);
CREATE INDEX IF NOT EXISTS idx_thread_summary_sources_source ON thread_summary_sources(source_id,session_id);
CREATE INDEX IF NOT EXISTS idx_memory_sources_speaker ON memory_sources(speaker,recorded_at);
`

// memoryMessageTrigger records each session message as a memory source and
// links an assistant reply to the sources its run read.
const memoryMessageTrigger = `
CREATE TRIGGER IF NOT EXISTS memory_message_ai AFTER INSERT ON session_messages BEGIN
 INSERT INTO memory_sources(id,kind,object_id,version,speaker,session_id,run_id,recorded_at)
 VALUES('message:'||new.id,'message',CAST(new.id AS TEXT),'1',
 CASE WHEN new.role='user' THEN 'owner' WHEN new.role='assistant' THEN 'assistant' ELSE 'system' END,
 new.session_id,new.run_id,new.created_at);
 INSERT OR IGNORE INTO memory_source_links(source_id,parent_id)
 SELECT 'message:'||new.id,ref.source_id FROM context_snapshot_refs ref
 WHERE new.role='assistant' AND ref.run_id=new.run_id AND ref.source_id<>'';
END;
`

const memorySourceTriggers = memorySourceLinkTrigger + memoryTriggerEventTrigger + memoryMessageTrigger + `
CREATE TRIGGER IF NOT EXISTS memory_message_run_au AFTER UPDATE OF run_id ON session_messages BEGIN
 UPDATE memory_sources SET run_id=new.run_id WHERE id='message:'||new.id;
END;
` + memoryEventTrigger + `
`

// Querier keeps transaction-scoped operations on the same connection.
type Querier interface {
	ExecContext(context.Context, string, ...any) (sql.Result, error)
	QueryContext(context.Context, string, ...any) (*sql.Rows, error)
	QueryRowContext(context.Context, string, ...any) *sql.Row
}

func (s *Store) Transaction(ctx context.Context, fn func(*sql.Tx) error) (resultErr error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin memory transaction: %w", err)
	}
	defer RollbackOnErr(tx, &resultErr, "memory transaction")
	if err := fn(tx); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit memory transaction: %w", err)
	}
	return nil
}

// memorySourceLinkTrigger excludes a source derived from an excluded parent:
// always for a whole exclusion, and for a fragment only when the source's run
// read the parent before the fragment was excluded. A run that read it later
// saw it without the fragment. ExcludeSources excludes the sources derived
// before it ran.
const memorySourceLinkTrigger = `
CREATE TRIGGER IF NOT EXISTS memory_source_link_ai AFTER INSERT ON memory_source_links BEGIN
 INSERT OR IGNORE INTO memory_exclusions(epoch,source_id,quote,request_source_id,reason,created_at)
 SELECT x.epoch,new.source_id,'',x.request_source_id,'derived from an excluded source',x.created_at
 FROM memory_exclusions x WHERE x.source_id=new.parent_id AND (x.quote='' OR EXISTS(SELECT 1 FROM memory_sources s
 JOIN context_snapshot_refs r ON r.run_id=s.run_id AND r.source_id=new.parent_id WHERE s.id=new.source_id AND s.run_id<>'' AND r.epoch<x.epoch))
 ORDER BY x.epoch DESC LIMIT 1;
END;
`

// memoryTriggerEventTrigger registers the events of package triggers as
// external sources, which evidence can cite and nothing extracts.
const memoryTriggerEventTrigger = `
CREATE TRIGGER IF NOT EXISTS memory_trigger_event_ai AFTER INSERT ON skill_trigger_events BEGIN
 INSERT INTO memory_sources(id,kind,object_id,version,speaker,recorded_at)
 VALUES('trigger:'||new.id,'trigger',CAST(new.id AS TEXT),'1','external',new.seen_at);
END;
`

// memoryEventTrigger registers the results of tool calls as sources and links
// each to the sources its run read.
const memoryEventTrigger = `
CREATE TRIGGER IF NOT EXISTS memory_event_ai AFTER INSERT ON events
 WHEN new.kind IN ('tool.call.succeeded','tool.call.failed') BEGIN
 INSERT INTO memory_sources(id,kind,object_id,version,speaker,session_id,run_id,recorded_at)
 VALUES('event:'||new.sequence,'event',CAST(new.sequence AS TEXT),'1','tool',
 COALESCE((SELECT session_id FROM runs WHERE run_id=new.run_id),''),new.run_id,new.created_at);
 INSERT OR IGNORE INTO memory_source_links(source_id,parent_id)
 SELECT 'event:'||new.sequence,ref.source_id FROM context_snapshot_refs ref
 WHERE ref.run_id=new.run_id AND ref.source_id<>'' AND ref.source_id<>'event:'||new.sequence;
END;
`
