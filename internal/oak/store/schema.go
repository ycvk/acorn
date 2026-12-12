package store

import (
	"context"
	"database/sql"

	kernel "github.com/ycvk/acorn/internal/store"
)

// Schema is the oak module: the personal agent's tables beside the kernel's,
// their indexes and triggers. Version 2 drops the device columns of a removed
// remote client; version 3 adds the coding threads.
var Schema = kernel.Module{
	Name:       "oak",
	Create:     oakTables + oakMemorySchema + portraitSchema + memoryQueryIndexes + memoryWatchTrigger + oakIndexes + codingThreadsTable,
	Migrations: []func(context.Context, *sql.Tx) error{dropDeviceColumns, addCodingThreads},
}

// kernelTableTriggers are the oak triggers on kernel tables. A kernel upgrade
// that rebuilds a table drops its triggers, so opening the store recreates
// any that are missing. The owner's own words, but no request, are queued for
// extraction; a source excluded whole finishes its jobs.
const kernelTableTriggers = `
CREATE TRIGGER IF NOT EXISTS memory_source_extract_ai AFTER INSERT ON memory_sources
 WHEN new.speaker='owner' AND new.kind<>'request' BEGIN
 INSERT OR IGNORE INTO memory_jobs(operation,object_id,version,available_at,created_at)
 VALUES('extract',new.id,new.version,new.recorded_at,new.recorded_at);
END;
CREATE TRIGGER IF NOT EXISTS memory_exclusion_jobs_ai AFTER INSERT ON memory_exclusions
 WHEN new.quote='' BEGIN
 UPDATE memory_jobs SET state='done',error='owner excluded source',lease_until='' WHERE object_id=new.source_id;
END;
`

// oakTables creates the agent's tables outside the memory schema.
const oakTables = `
` + notificationsTable + `

CREATE TABLE IF NOT EXISTS knowledge_notes (
    path TEXT PRIMARY KEY,
    title TEXT NOT NULL,
    tags TEXT NOT NULL DEFAULT '',
    source TEXT NOT NULL DEFAULT '',
    body TEXT NOT NULL,
    revision INTEGER NOT NULL,
    created_at TEXT NOT NULL,
    updated_at TEXT NOT NULL
);

CREATE TABLE IF NOT EXISTS knowledge_revisions (
    path TEXT NOT NULL REFERENCES knowledge_notes(path),
    revision INTEGER NOT NULL,
    title TEXT NOT NULL,
    tags TEXT NOT NULL DEFAULT '',
    source TEXT NOT NULL DEFAULT '',
    body TEXT NOT NULL,
    body_sha256 TEXT NOT NULL,
    run_id TEXT NOT NULL DEFAULT '',
    at TEXT NOT NULL,
    PRIMARY KEY (path, revision)
);

` + personaTable + `

` + ownerTable + `

` + ownerSettingsTable + `

` + threadViewsTable + `

` + threadViewActionsTable + `

` + newsSectionsTable + `

` + watchesTable + `

` + newsStoriesTables + `

` + briefingPicksTables + `

` + newsReactionsTable + `

` + newsStoryMessagesTable + `

` + followUpsTable + `

` + goalsTable + `

CREATE TABLE IF NOT EXISTS watch_items (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    watch_id INTEGER NOT NULL,
    item_key TEXT NOT NULL,
    title TEXT NOT NULL,
    url TEXT NOT NULL DEFAULT '',
    summary TEXT NOT NULL DEFAULT '',
    published_at TEXT NOT NULL DEFAULT '',
    status TEXT NOT NULL,
    run_id TEXT NOT NULL DEFAULT '',
    seen_at TEXT NOT NULL,
    UNIQUE(watch_id, item_key)
);

CREATE TABLE IF NOT EXISTS routine_runs (
    routine TEXT NOT NULL,
    slot TEXT NOT NULL,
    thread_id TEXT NOT NULL DEFAULT '',
    run_id TEXT NOT NULL DEFAULT '',
    created_at TEXT NOT NULL,
    PRIMARY KEY (routine, slot)
);
`

const oakMemorySchema = `
CREATE TABLE IF NOT EXISTS memory_records (
 id TEXT PRIMARY KEY, kind TEXT NOT NULL, content TEXT NOT NULL, scope TEXT NOT NULL,
 state TEXT NOT NULL, basis TEXT NOT NULL, revision INTEGER NOT NULL, recorded_at TEXT NOT NULL, updated_at TEXT NOT NULL,
 valid_from TEXT NOT NULL DEFAULT '', valid_to TEXT NOT NULL DEFAULT '', needs_review INTEGER NOT NULL DEFAULT 0,
 pinned INTEGER NOT NULL DEFAULT 0, excluded INTEGER NOT NULL DEFAULT 0
);
CREATE TABLE IF NOT EXISTS memory_revisions (
 record_id TEXT NOT NULL REFERENCES memory_records(id), revision INTEGER NOT NULL,
 kind TEXT NOT NULL, content TEXT NOT NULL, scope TEXT NOT NULL, state TEXT NOT NULL, basis TEXT NOT NULL,
 valid_from TEXT NOT NULL DEFAULT '', valid_to TEXT NOT NULL DEFAULT '', needs_review INTEGER NOT NULL DEFAULT 0,
 pinned INTEGER NOT NULL DEFAULT 0, at TEXT NOT NULL, reason TEXT NOT NULL, PRIMARY KEY(record_id,revision)
);
-- A revision's evidence, entities, parents and resolved source IDs; rowid keeps
-- their order.
CREATE TABLE IF NOT EXISTS memory_revision_evidence (
 record_id TEXT NOT NULL, revision INTEGER NOT NULL, source_id TEXT NOT NULL REFERENCES memory_sources(id),
 quote TEXT NOT NULL, relation TEXT NOT NULL CHECK(relation IN ('supports','contradicts')),
 UNIQUE(record_id, revision, source_id, quote, relation),
 FOREIGN KEY(record_id, revision) REFERENCES memory_revisions(record_id, revision)
);
CREATE TABLE IF NOT EXISTS memory_revision_entities (
 record_id TEXT NOT NULL, revision INTEGER NOT NULL, entity TEXT NOT NULL,
 UNIQUE(record_id, revision, entity),
 FOREIGN KEY(record_id, revision) REFERENCES memory_revisions(record_id, revision)
);
CREATE TABLE IF NOT EXISTS memory_revision_parents (
 record_id TEXT NOT NULL, revision INTEGER NOT NULL, parent_id TEXT NOT NULL REFERENCES memory_records(id),
 UNIQUE(record_id, revision, parent_id),
 FOREIGN KEY(record_id, revision) REFERENCES memory_revisions(record_id, revision)
);
CREATE TABLE IF NOT EXISTS memory_revision_sources (
 record_id TEXT NOT NULL, revision INTEGER NOT NULL, source_id TEXT NOT NULL,
 UNIQUE(record_id, revision, source_id),
 FOREIGN KEY(record_id, revision) REFERENCES memory_revisions(record_id, revision)
);
CREATE TABLE IF NOT EXISTS memory_links (
 from_id TEXT NOT NULL REFERENCES memory_records(id), to_id TEXT NOT NULL REFERENCES memory_records(id),
 relation TEXT NOT NULL, CHECK(from_id <> to_id), PRIMARY KEY(from_id,to_id,relation)
);
CREATE TABLE IF NOT EXISTS memory_entities (id INTEGER PRIMARY KEY, name TEXT NOT NULL UNIQUE);
CREATE TABLE IF NOT EXISTS memory_mentions (
 record_id TEXT NOT NULL REFERENCES memory_records(id), entity_id INTEGER NOT NULL REFERENCES memory_entities(id),
 PRIMARY KEY(record_id,entity_id)
);
` + memoryConcernsTable + memoryConcernRevisionsTable + `
-- A concern revision's linked records; rowid keeps their order.
CREATE TABLE IF NOT EXISTS memory_concern_records (
 concern_id TEXT NOT NULL, revision INTEGER NOT NULL, record_id TEXT NOT NULL REFERENCES memory_records(id),
 UNIQUE(concern_id, revision, record_id),
 FOREIGN KEY(concern_id, revision) REFERENCES memory_concern_revisions(concern_id, revision)
);
CREATE TABLE IF NOT EXISTS commitments (
 id INTEGER PRIMARY KEY AUTOINCREMENT, content TEXT NOT NULL, state TEXT NOT NULL,
 session_id TEXT NOT NULL DEFAULT '', source_run_id TEXT NOT NULL DEFAULT '', concern_id TEXT NOT NULL DEFAULT '',
 wake_at TEXT NOT NULL, recurrence TEXT NOT NULL DEFAULT '', created_at TEXT NOT NULL, updated_at TEXT NOT NULL
);
CREATE TABLE IF NOT EXISTS commitment_occurrences (
 id INTEGER PRIMARY KEY AUTOINCREMENT, commitment_id INTEGER NOT NULL REFERENCES commitments(id),
 due_at TEXT NOT NULL, state TEXT NOT NULL, run_id TEXT NOT NULL DEFAULT '', evidence_source_id TEXT NOT NULL DEFAULT '',
 updated_at TEXT NOT NULL, UNIQUE(commitment_id,due_at)
);
` + memoryVectorSchema + memoryAliasSchema + `
CREATE TABLE IF NOT EXISTS memory_index_state (
 id INTEGER PRIMARY KEY CHECK(id=1), generation INTEGER NOT NULL, model TEXT NOT NULL,
 dimensions INTEGER NOT NULL, state TEXT NOT NULL
);
` + memoryJobsTable + `;
CREATE TABLE IF NOT EXISTS memory_usage (
 id TEXT PRIMARY KEY, operation TEXT NOT NULL, job_id INTEGER NOT NULL DEFAULT 0,
 run_id TEXT NOT NULL DEFAULT '', budget TEXT NOT NULL, model TEXT NOT NULL,
 input_tokens INTEGER NOT NULL, output_tokens INTEGER NOT NULL, reported INTEGER NOT NULL, created_at TEXT NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_memory_jobs_ready ON memory_jobs(state,available_at,lease_until,id);
CREATE INDEX IF NOT EXISTS idx_memory_revision_evidence_source ON memory_revision_evidence(source_id,record_id,revision);
CREATE INDEX IF NOT EXISTS idx_memory_revision_sources_source ON memory_revision_sources(source_id,record_id,revision);
CREATE INDEX IF NOT EXISTS idx_memory_links_parent ON memory_links(to_id,relation,from_id);
CREATE INDEX IF NOT EXISTS idx_commitments_due ON commitments(state,wake_at);
CREATE INDEX IF NOT EXISTS idx_memory_records_current ON memory_records(excluded,state,recorded_at);
CREATE INDEX IF NOT EXISTS idx_memory_usage_budget ON memory_usage(budget,created_at);
CREATE VIRTUAL TABLE IF NOT EXISTS memory_records_fts USING fts5(content,scope,content='memory_records',content_rowid='rowid',tokenize='trigram');
CREATE TRIGGER IF NOT EXISTS memory_records_fts_ai AFTER INSERT ON memory_records BEGIN
 INSERT INTO memory_records_fts(rowid,content,scope) VALUES(new.rowid,new.content,new.scope);
END;
CREATE TRIGGER IF NOT EXISTS memory_records_fts_au AFTER UPDATE OF content,scope ON memory_records BEGIN
 INSERT INTO memory_records_fts(memory_records_fts,rowid,content,scope) VALUES('delete',old.rowid,old.content,old.scope);
 INSERT INTO memory_records_fts(rowid,content,scope) VALUES(new.rowid,new.content,new.scope);
END;
`

// oakIndexes creates the indexes and full-text table of the agent's tables.
const oakIndexes = `
` + notificationsDueIndex + `
CREATE INDEX IF NOT EXISTS idx_knowledge_notes_updated ON knowledge_notes(updated_at);
CREATE INDEX IF NOT EXISTS idx_watches_due ON watches(status, next_check_at);
CREATE INDEX IF NOT EXISTS idx_watch_items_status ON watch_items(status, seen_at);

CREATE VIRTUAL TABLE IF NOT EXISTS knowledge_notes_fts USING fts5(path UNINDEXED, title, tags, body, tokenize='trigram');
`

// dropDeviceColumns (1 to 2) drops the device columns of reactions, settings
// and persona revisions, which a removed remote client wrote. Each table is
// rebuilt from its definition so an upgraded database and a new one store the
// same.
func dropDeviceColumns(ctx context.Context, tx *sql.Tx) error {
	// The renamed table keeps its index until it is dropped; the definition
	// creates it again on the new table.
	if _, err := tx.ExecContext(ctx, `DROP INDEX idx_news_reactions_created`); err != nil {
		return err
	}
	for _, table := range []struct{ name, columns, definition string }{
		{"news_reactions", "story_id, reaction, section, title, sources, created_at", newsReactionsTable},
		{"owner_settings", "key, value, updated_at", ownerSettingsTable},
		{"persona_revisions", "revision, content, content_sha256, author, at", personaTable},
	} {
		for _, statement := range []string{
			`ALTER TABLE ` + table.name + ` RENAME TO ` + table.name + `_v1`,
			table.definition,
			`INSERT INTO ` + table.name + `(` + table.columns + `) SELECT ` + table.columns + ` FROM ` + table.name + `_v1`,
			`DROP TABLE ` + table.name + `_v1`,
		} {
			if _, err := tx.ExecContext(ctx, statement); err != nil {
				return err
			}
		}
	}
	return nil
}

// memoryJobsTable holds the background memory work; failed_at is when a job
// was given up on after its last attempt.
const memoryJobsTable = `CREATE TABLE IF NOT EXISTS memory_jobs (
 id INTEGER PRIMARY KEY AUTOINCREMENT, operation TEXT NOT NULL, object_id TEXT NOT NULL, version TEXT NOT NULL,
 processor_version TEXT NOT NULL DEFAULT '1', state TEXT NOT NULL DEFAULT 'pending',
 token INTEGER NOT NULL DEFAULT 0, epoch INTEGER NOT NULL DEFAULT 0, attempts INTEGER NOT NULL DEFAULT 0, cursor INTEGER NOT NULL DEFAULT 0,
 lease_until TEXT NOT NULL DEFAULT '', available_at TEXT NOT NULL, error TEXT NOT NULL DEFAULT '',
 created_at TEXT NOT NULL, completed_at TEXT NOT NULL DEFAULT '', failed_at TEXT NOT NULL DEFAULT '',
 UNIQUE(operation,object_id,version,processor_version)
)`

const memoryQueryIndexes = `
CREATE INDEX IF NOT EXISTS idx_memory_records_vector_current ON memory_records(id,revision,excluded);
CREATE INDEX IF NOT EXISTS idx_memory_mentions_entity ON memory_mentions(entity_id,record_id);
CREATE INDEX IF NOT EXISTS idx_memory_jobs_completed ON memory_jobs(completed_at);
`

const memoryVectorSchema = `
CREATE TABLE IF NOT EXISTS memory_embeddings (
 record_id TEXT NOT NULL REFERENCES memory_records(id), revision INTEGER NOT NULL, generation INTEGER NOT NULL,
 dimensions INTEGER NOT NULL, vector BLOB NOT NULL, PRIMARY KEY(record_id,revision,generation)
);
CREATE TABLE IF NOT EXISTS memory_vector_sketches (
 generation INTEGER NOT NULL, record_id TEXT NOT NULL, revision INTEGER NOT NULL,
 dimensions INTEGER NOT NULL, scale REAL NOT NULL, codes BLOB NOT NULL,
 PRIMARY KEY(generation,record_id,revision),
 FOREIGN KEY(record_id,revision,generation) REFERENCES memory_embeddings(record_id,revision,generation) ON DELETE CASCADE
);
`

// memoryConcernsTable holds each concern's current revision; thread_id is the
// conversation the concern was created in, outcome what it delivers when
// done, and question is 1 for a question of the owner's that is watched for a
// new answer.
const memoryConcernsTable = `
CREATE TABLE IF NOT EXISTS memory_concerns (
 id TEXT PRIMARY KEY, title TEXT NOT NULL, state TEXT NOT NULL, reason TEXT NOT NULL,
 source_id TEXT NOT NULL REFERENCES memory_sources(id), revision INTEGER NOT NULL,
 review_at TEXT NOT NULL DEFAULT '', created_at TEXT NOT NULL, updated_at TEXT NOT NULL,
 thread_id TEXT NOT NULL, outcome TEXT NOT NULL DEFAULT '', question INTEGER NOT NULL DEFAULT 0
);`

const memoryConcernRevisionsTable = `
CREATE TABLE IF NOT EXISTS memory_concern_revisions (
 concern_id TEXT NOT NULL REFERENCES memory_concerns(id), revision INTEGER NOT NULL,
 title TEXT NOT NULL, state TEXT NOT NULL, reason TEXT NOT NULL, source_id TEXT NOT NULL REFERENCES memory_sources(id),
 review_at TEXT NOT NULL DEFAULT '', at TEXT NOT NULL, outcome TEXT NOT NULL DEFAULT '', PRIMARY KEY(concern_id,revision)
);`

// memoryWatchTrigger registers the items of watches as external sources,
// which evidence can cite and nothing extracts. Items of news watches are not
// sources.
const memoryWatchTrigger = `
CREATE TRIGGER IF NOT EXISTS memory_watch_ai AFTER INSERT ON watch_items
 WHEN COALESCE((SELECT mode FROM watches WHERE id=new.watch_id),'') <> 'news' BEGIN
 INSERT INTO memory_sources(id,kind,object_id,version,speaker,session_id,recorded_at,occurred_at)
 VALUES('watch:'||new.id,'watch',CAST(new.id AS TEXT),'1','external',COALESCE((SELECT session_id FROM watches WHERE id=new.watch_id),''),new.seen_at,new.published_at);
END;
`

const memoryAliasSchema = `
CREATE TABLE IF NOT EXISTS memory_entity_aliases (
 record_id TEXT NOT NULL, revision INTEGER NOT NULL, canonical TEXT NOT NULL,
 alias TEXT NOT NULL, scope TEXT NOT NULL, source_id TEXT NOT NULL, quote TEXT NOT NULL,
 PRIMARY KEY(record_id,revision,canonical,alias,scope),
 FOREIGN KEY(record_id,revision) REFERENCES memory_revisions(record_id,revision),
 FOREIGN KEY(source_id) REFERENCES memory_sources(id)
);
CREATE INDEX IF NOT EXISTS idx_memory_entity_aliases_name ON memory_entity_aliases(alias,scope,canonical);
`

// portraitSchema holds the portrait. Every line cites at least one source, so
// a line left without sources is one whose source was forgotten.
const portraitSchema = `
CREATE TABLE IF NOT EXISTS portrait_lines (
 id INTEGER PRIMARY KEY AUTOINCREMENT, position INTEGER NOT NULL, content TEXT NOT NULL,
 state TEXT NOT NULL CHECK(state IN ('shown','removed')), epoch INTEGER NOT NULL,
 created_at TEXT NOT NULL, removed_at TEXT NOT NULL DEFAULT ''
);
CREATE TABLE IF NOT EXISTS portrait_line_sources (
 line_id INTEGER NOT NULL REFERENCES portrait_lines(id), source_id TEXT NOT NULL REFERENCES memory_sources(id),
 PRIMARY KEY(line_id,source_id)
);
CREATE INDEX IF NOT EXISTS idx_portrait_line_sources_source ON portrait_line_sources(source_id,line_id);
`

// followUpsTable holds the follow-ups; path_size is NULL while the watched
// path was missing.
const followUpsTable = `CREATE TABLE IF NOT EXISTS follow_ups (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    session_id TEXT NOT NULL,
    source_run_id TEXT NOT NULL DEFAULT '',
    task TEXT NOT NULL,
    job_id TEXT NOT NULL DEFAULT '',
    output_contains TEXT NOT NULL DEFAULT '',
    path TEXT NOT NULL DEFAULT '',
    deadline_at TEXT NOT NULL,
    state TEXT NOT NULL,
    scanned_offset INTEGER NOT NULL DEFAULT 0,
    path_size INTEGER,
    reason TEXT NOT NULL DEFAULT '',
    run_id TEXT NOT NULL DEFAULT '',
    created_at TEXT NOT NULL,
    updated_at TEXT NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_follow_ups_state ON follow_ups(state, deadline_at);`

// goalsTable holds the goals; a conversation has at most one active goal.
const goalsTable = `CREATE TABLE IF NOT EXISTS goals (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    session_id TEXT NOT NULL,
    source_run_id TEXT NOT NULL DEFAULT '',
    objective TEXT NOT NULL,
    max_runs INTEGER NOT NULL,
    runs INTEGER NOT NULL DEFAULT 0,
    state TEXT NOT NULL,
    result TEXT NOT NULL DEFAULT '',
    end_run_id TEXT NOT NULL DEFAULT '',
    announced INTEGER NOT NULL DEFAULT 0,
    created_at TEXT NOT NULL,
    updated_at TEXT NOT NULL
);
CREATE UNIQUE INDEX IF NOT EXISTS idx_goals_active ON goals(session_id) WHERE state = 'active';`

// briefingPicksTables hold what each briefing picked. A briefing's picks are
// recorded once, after its run succeeded, and leave with its thread;
// pieces_at and pushed_at are when the pieces about its focus stories were
// started and its push was sent, empty until then. sources are JSON arrays of
// watch ids.
const briefingPicksTables = `CREATE TABLE IF NOT EXISTS briefing_picks (
    run_id TEXT PRIMARY KEY,
    briefed_at TEXT NOT NULL,
    unmatched INTEGER NOT NULL DEFAULT 0,
    pieces_at TEXT NOT NULL DEFAULT '',
    pushed_at TEXT NOT NULL DEFAULT ''
);
CREATE INDEX IF NOT EXISTS idx_briefing_picks_briefed ON briefing_picks(briefed_at);
CREATE TABLE IF NOT EXISTS briefing_stories (
    run_id TEXT NOT NULL REFERENCES briefing_picks(run_id) ON DELETE CASCADE,
    position INTEGER NOT NULL,
    story_id INTEGER NOT NULL,
    section TEXT NOT NULL,
    title TEXT NOT NULL,
    summary TEXT NOT NULL,
    url TEXT NOT NULL,
    focus INTEGER NOT NULL DEFAULT 0,
    sources TEXT NOT NULL,
    PRIMARY KEY (run_id, position),
    UNIQUE (run_id, story_id)
);`

// newsReactionsTable is shared with the version 2 migration that rebuilds it.
// A reaction outlives its story and the briefing it was made on: it keeps the
// story's section, title and sources, a JSON array of watch ids.
const newsReactionsTable = `CREATE TABLE IF NOT EXISTS news_reactions (
    story_id INTEGER PRIMARY KEY,
    reaction TEXT NOT NULL CHECK (reaction IN ('more', 'less')),
    section TEXT NOT NULL,
    title TEXT NOT NULL,
    sources TEXT NOT NULL,
    created_at TEXT NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_news_reactions_created ON news_reactions(created_at);`

// newsStoriesTables hold the news stories. A news item is sorted once into news_scores; news_claims holds the items a
// worker is sorting. Both go with their item.
const newsStoriesTables = `CREATE TABLE IF NOT EXISTS news_stories (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    section TEXT NOT NULL,
    title TEXT NOT NULL,
    summary TEXT NOT NULL,
    development TEXT NOT NULL DEFAULT '',
    score INTEGER NOT NULL DEFAULT 0,
    first_seen TEXT NOT NULL,
    updated_at TEXT NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_news_stories_updated ON news_stories(updated_at);
CREATE TABLE IF NOT EXISTS news_scores (
    item_id INTEGER PRIMARY KEY REFERENCES watch_items(id) ON DELETE CASCADE,
    story_id INTEGER REFERENCES news_stories(id),
    score INTEGER NOT NULL,
    error TEXT NOT NULL DEFAULT '',
    sorted_at TEXT NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_news_scores_story ON news_scores(story_id);
CREATE TABLE IF NOT EXISTS news_claims (
    item_id INTEGER PRIMARY KEY REFERENCES watch_items(id) ON DELETE CASCADE,
    token TEXT NOT NULL,
    lease_until TEXT NOT NULL,
    attempts INTEGER NOT NULL DEFAULT 0,
    error TEXT NOT NULL DEFAULT ''
);
CREATE INDEX IF NOT EXISTS idx_news_claims_token ON news_claims(token);`

// newsStoryMessagesTable holds the messages sent from stories. A row is an owner message sent from a story or the wake input of a
// piece about it. It keeps the story as it stood then, as JSON, so it
// outlives the story, which is pruned with its items; it leaves with its
// conversation. The newest row of a story names the story's conversation.
const newsStoryMessagesTable = `CREATE TABLE IF NOT EXISTS news_story_messages (
    message_id INTEGER PRIMARY KEY,
    session_id TEXT NOT NULL,
    story_id INTEGER NOT NULL,
    intent TEXT NOT NULL CHECK (intent IN ('discuss', 'follow', 'piece')),
    story TEXT NOT NULL,
    created_at TEXT NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_news_story_messages_story ON news_story_messages(story_id, message_id);
CREATE INDEX IF NOT EXISTS idx_news_story_messages_session ON news_story_messages(session_id, message_id);`

// watchesTable holds the watches. A news watch names its section; other watches have none.
const watchesTable = `CREATE TABLE IF NOT EXISTS watches (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    name TEXT NOT NULL,
    kind TEXT NOT NULL,
    target TEXT NOT NULL,
    selector TEXT NOT NULL DEFAULT '',
    mode TEXT NOT NULL,
    section TEXT REFERENCES news_sections(name) ON UPDATE CASCADE,
    issue INTEGER NOT NULL DEFAULT 0,
    trial INTEGER NOT NULL DEFAULT 0,
    interval_seconds INTEGER NOT NULL,
    status TEXT NOT NULL,
    session_id TEXT NOT NULL DEFAULT '',
    next_check_at TEXT NOT NULL,
    last_checked_at TEXT NOT NULL DEFAULT '',
    last_error TEXT NOT NULL DEFAULT '',
    failures INTEGER NOT NULL DEFAULT 0,
    snapshot TEXT NOT NULL DEFAULT '',
    created_at TEXT NOT NULL,
    updated_at TEXT NOT NULL
);`

const newsSectionsTable = `CREATE TABLE IF NOT EXISTS news_sections (
    name TEXT PRIMARY KEY,
    position INTEGER NOT NULL,
    preference TEXT NOT NULL DEFAULT '',
    created_at TEXT NOT NULL,
    updated_at TEXT NOT NULL
);`

// threadViewsTable holds the views runs show in conversations; pinned_at is empty for a view not pinned to the now page.
const threadViewsTable = `CREATE TABLE IF NOT EXISTS thread_views (
    view_id TEXT PRIMARY KEY,
    session_id TEXT NOT NULL,
    run_id TEXT NOT NULL,
    title TEXT NOT NULL,
    catalog TEXT NOT NULL,
    components_json TEXT NOT NULL,
    data_json TEXT NOT NULL,
    source TEXT NOT NULL DEFAULT '',
    created_at TEXT NOT NULL,
    updated_at TEXT NOT NULL,
    pinned_at TEXT NOT NULL DEFAULT ''
);
CREATE INDEX IF NOT EXISTS idx_thread_views_session ON thread_views(session_id, created_at);`

// threadViewActionsTable holds the actions the owner sent from views; the
// primary key lets each action of a view be sent once.
const threadViewActionsTable = `CREATE TABLE IF NOT EXISTS thread_view_actions (
    view_id TEXT NOT NULL,
    action_key TEXT NOT NULL,
    session_id TEXT NOT NULL,
    component_id TEXT NOT NULL,
    scope_json TEXT NOT NULL,
    name TEXT NOT NULL,
    selected_json TEXT NOT NULL,
    context_json TEXT NOT NULL,
    message_id INTEGER NOT NULL,
    created_at TEXT NOT NULL,
    PRIMARY KEY (view_id, action_key)
);
CREATE INDEX IF NOT EXISTS idx_thread_view_actions_session ON thread_view_actions(session_id, created_at);`

// personaTable is shared with the version 2 migration that rebuilds it. The
// newest revision is the current persona.
const personaTable = `CREATE TABLE IF NOT EXISTS persona_revisions (
    revision INTEGER PRIMARY KEY,
    content TEXT NOT NULL,
    content_sha256 TEXT NOT NULL,
    author TEXT NOT NULL,
    at TEXT NOT NULL
);`

// ownerTable has one row holding
// what Acorn calls the owner; no row means the owner is unnamed.
const ownerTable = `CREATE TABLE IF NOT EXISTS owner (
    id INTEGER PRIMARY KEY CHECK (id = 1),
    name TEXT NOT NULL,
    updated_at TEXT NOT NULL
);`

// ownerSettingsTable is shared with the version 2 migration that rebuilds
// it. Each row is a setting the owner saved, as JSON; settings without a row are at their
// defaults.
const ownerSettingsTable = `CREATE TABLE IF NOT EXISTS owner_settings (
    key TEXT PRIMARY KEY,
    value TEXT NOT NULL,
    updated_at TEXT NOT NULL
);`

// notificationsTable holds the notifications for the owner.
const notificationsTable = `CREATE TABLE IF NOT EXISTS notifications (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    title TEXT NOT NULL,
    body TEXT NOT NULL,
    thread_id TEXT NOT NULL DEFAULT '',
    run_id TEXT NOT NULL DEFAULT '',
    status TEXT NOT NULL,
    send_after TEXT NOT NULL,
    error_text TEXT NOT NULL DEFAULT '',
    created_at TEXT NOT NULL,
    sent_at TEXT NOT NULL DEFAULT '',
    action_id TEXT NOT NULL DEFAULT '',
    browser_url TEXT NOT NULL DEFAULT ''
);`

const notificationsDueIndex = `CREATE INDEX IF NOT EXISTS idx_notifications_due ON notifications(status, send_after);`
