package store

import (
	"context"
	"database/sql"
	"time"

	"github.com/ycvk/acorn/internal/core"
)

// The tables of the personal agent above the kernel and their migrations. The
// kernel creates and upgrades them with its own until each layer versions its
// schema.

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

// addConcernThreads (15 to 16) records the conversation each concern was
// created in: the conversation of its first revision's source, or of that
// source's run. A concern whose conversation is gone is no longer listed.
func addConcernThreads(ctx context.Context, tx *sql.Tx) error {
	columns := "id, title, state, reason, source_id, revision, review_at, created_at, updated_at"
	for _, statement := range []string{
		`CREATE TEMP TABLE memory_concerns_v15 AS SELECT ` + columns + ` FROM memory_concerns`,
		`DROP TABLE memory_concerns`,
		memoryConcernsTable,
		`INSERT INTO memory_concerns(` + columns + `, thread_id) SELECT ` + columns + `,
		 COALESCE((SELECT COALESCE(NULLIF(s.session_id, ''), (SELECT r.session_id FROM runs r WHERE r.run_id = s.run_id), '')
		  FROM memory_concern_revisions v JOIN memory_sources s ON s.id = v.source_id WHERE v.concern_id = c.id AND v.revision = 1), '')
		 FROM memory_concerns_v15 c`,
		`DROP TABLE memory_concerns_v15`,
	} {
		if _, err := tx.ExecContext(ctx, statement); err != nil {
			return err
		}
	}
	return nil
}

// addConcernOutcomes (16 to 17) adds the outcome, what a concern hands the
// owner when done, to each concern and revision; existing ones have none.
func addConcernOutcomes(ctx context.Context, tx *sql.Tx) error {
	concerns := "id, title, state, reason, source_id, revision, review_at, created_at, updated_at, thread_id"
	revisions := "concern_id, revision, title, state, reason, source_id, review_at, at"
	for _, statement := range []string{
		`CREATE TEMP TABLE memory_concerns_v16 AS SELECT ` + concerns + ` FROM memory_concerns`,
		`CREATE TEMP TABLE memory_concern_revisions_v16 AS SELECT ` + revisions + ` FROM memory_concern_revisions`,
		`DROP TABLE memory_concern_revisions`,
		`DROP TABLE memory_concerns`,
		memoryConcernsTable,
		memoryConcernRevisionsTable,
		`INSERT INTO memory_concerns(` + concerns + `) SELECT ` + concerns + ` FROM memory_concerns_v16`,
		`INSERT INTO memory_concern_revisions(` + revisions + `) SELECT ` + revisions + ` FROM memory_concern_revisions_v16`,
		`DROP TABLE memory_concerns_v16`,
		`DROP TABLE memory_concern_revisions_v16`,
	} {
		if _, err := tx.ExecContext(ctx, statement); err != nil {
			return err
		}
	}
	return nil
}

// addWatchedQuestions (39 to 40) adds the mark of a question watched for the
// owner to each concern; existing concerns watch none.
func addWatchedQuestions(ctx context.Context, tx *sql.Tx) error {
	concerns := "id, title, state, reason, source_id, revision, review_at, created_at, updated_at, thread_id, outcome"
	revisions := "concern_id, revision, title, state, reason, source_id, review_at, at, outcome"
	for _, statement := range []string{
		`CREATE TEMP TABLE memory_concerns_v39 AS SELECT ` + concerns + ` FROM memory_concerns`,
		`CREATE TEMP TABLE memory_concern_revisions_v39 AS SELECT ` + revisions + ` FROM memory_concern_revisions`,
		`DROP TABLE memory_concern_revisions`,
		`DROP TABLE memory_concerns`,
		memoryConcernsTable,
		memoryConcernRevisionsTable,
		`INSERT INTO memory_concerns(` + concerns + `) SELECT ` + concerns + ` FROM memory_concerns_v39`,
		`INSERT INTO memory_concern_revisions(` + revisions + `) SELECT ` + revisions + ` FROM memory_concern_revisions_v39`,
		`DROP TABLE memory_concerns_v39`,
		`DROP TABLE memory_concern_revisions_v39`,
	} {
		if _, err := tx.ExecContext(ctx, statement); err != nil {
			return err
		}
	}
	return nil
}

// addMemoryJobFailures (27 to 28) records when each memory job was given up
// on. The table is rebuilt from memoryJobsTable so its stored definition
// matches a new database; a job given up on earlier takes the retry time its
// last failure set, minutes after the failure.
func addMemoryJobFailures(ctx context.Context, tx *sql.Tx) error {
	columns := "id, operation, object_id, version, processor_version, state, token, epoch, attempts, cursor, lease_until, available_at, error, created_at, completed_at"
	for _, statement := range []string{
		`CREATE TEMP TABLE memory_jobs_v27 AS SELECT ` + columns + ` FROM memory_jobs`,
		`DROP TABLE memory_jobs`,
		memoryJobsTable,
		`INSERT INTO memory_jobs(` + columns + `, failed_at) SELECT ` + columns + `, CASE state WHEN 'failed' THEN available_at ELSE '' END FROM memory_jobs_v27`,
		`DROP TABLE memory_jobs_v27`,
		`CREATE INDEX IF NOT EXISTS idx_memory_jobs_ready ON memory_jobs(state,available_at,lease_until,id)`,
		`CREATE INDEX IF NOT EXISTS idx_memory_jobs_completed ON memory_jobs(completed_at)`,
	} {
		if _, err := tx.ExecContext(ctx, statement); err != nil {
			return err
		}
	}
	return nil
}

// portraitSchema is shared with the migration that adds it. Every line cites
// at least one source, so a line left without sources is one whose source was
// forgotten.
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
CREATE INDEX IF NOT EXISTS idx_memory_sources_speaker ON memory_sources(speaker,recorded_at);
`

// addPortrait (34 to 35) adds the portrait and, when the owner has said
// anything, queues its first refresh.
func addPortrait(ctx context.Context, tx *sql.Tx) error {
	if _, err := tx.ExecContext(ctx, portraitSchema); err != nil {
		return err
	}
	now := FormatTimestamp(time.Now())
	_, err := tx.ExecContext(ctx, `INSERT OR IGNORE INTO memory_jobs(operation,object_id,version,available_at,created_at)
 SELECT ?,?,'bootstrap',?,? WHERE EXISTS(SELECT 1 FROM memory_sources WHERE speaker='owner' AND kind<>?)`, "portrait", "owner", now, now, core.MemoryRequestSource)
	return err
}

// followUpsTable is shared with the migration that adds it. path_size is
// NULL while the watched path was missing.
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

// addFollowUpsAndGoals (31 to 32) adds the follow-ups that wake the agent on
// workstation events and the goals it continues toward.
func addFollowUpsAndGoals(ctx context.Context, tx *sql.Tx) error {
	for _, statement := range []string{followUpsTable, goalsTable} {
		if _, err := tx.ExecContext(ctx, statement); err != nil {
			return err
		}
	}
	return nil
}

// goalsTable is shared with the migration that adds it. A conversation has
// at most one active goal.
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

// addGoalEndRuns (32 to 33) records the run in which the agent ended each
// goal, rebuilding the table from goalsTable.
func addGoalEndRuns(ctx context.Context, tx *sql.Tx) error {
	columns := "id, session_id, source_run_id, objective, max_runs, runs, state, result, announced, created_at, updated_at"
	for _, statement := range []string{
		`CREATE TEMP TABLE goals_v32 AS SELECT ` + columns + ` FROM goals`,
		`DROP TABLE goals`,
		goalsTable,
		`INSERT INTO goals(` + columns + `) SELECT ` + columns + ` FROM goals_v32`,
		`DROP TABLE goals_v32`,
	} {
		if _, err := tx.ExecContext(ctx, statement); err != nil {
			return err
		}
	}
	return nil
}

// briefingPicksTables are shared with the migrations that add and rebuild
// them. A briefing's picks are recorded once, after its run succeeded, and
// leave with its thread; pieces_at and pushed_at are when the pieces about
// its focus stories were started and its push was sent, empty until then. A
// reaction outlives its story and the briefing it was made on: it keeps the
// story's section, title and sources. sources are JSON arrays of watch ids.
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
);
CREATE TABLE IF NOT EXISTS news_reactions (
    story_id INTEGER PRIMARY KEY,
    reaction TEXT NOT NULL CHECK (reaction IN ('more', 'less')),
    section TEXT NOT NULL,
    title TEXT NOT NULL,
    sources TEXT NOT NULL,
    device_id TEXT NOT NULL,
    created_at TEXT NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_news_reactions_created ON news_reactions(created_at);`

// addBriefingPicks (28 to 29) adds the stories briefings picked and the
// owner's reactions to them.
func addBriefingPicks(ctx context.Context, tx *sql.Tx) error {
	_, err := tx.ExecContext(ctx, briefingPicksTables)
	return err
}

// addBriefingPieces (37 to 38) lets a story message be the wake input of a
// piece and records when a briefing's pieces were started and its push was
// sent. The briefings recorded before it were pushed as they were recorded
// and get no pieces. Both tables are rebuilt so their stored definitions
// match a new database.
func addBriefingPieces(ctx context.Context, tx *sql.Tx) error {
	messages := "message_id, session_id, story_id, intent, story, created_at"
	for _, statement := range []string{
		`CREATE TEMP TABLE briefing_picks_v37 AS SELECT run_id, briefed_at, unmatched FROM briefing_picks`,
		`DROP TABLE briefing_picks`,
		briefingPicksTables,
		`INSERT INTO briefing_picks(run_id, briefed_at, unmatched, pieces_at, pushed_at) SELECT run_id, briefed_at, unmatched, briefed_at, briefed_at FROM briefing_picks_v37`,
		`DROP TABLE briefing_picks_v37`,
		`CREATE TEMP TABLE news_story_messages_v37 AS SELECT ` + messages + ` FROM news_story_messages`,
		`DROP TABLE news_story_messages`,
		newsStoryMessagesTable,
		`INSERT INTO news_story_messages(` + messages + `) SELECT ` + messages + ` FROM news_story_messages_v37`,
		`DROP TABLE news_story_messages_v37`,
	} {
		if _, err := tx.ExecContext(ctx, statement); err != nil {
			return err
		}
	}
	return nil
}

// newsStoriesTables are shared with the migration that adds them. A news
// item is sorted once into news_scores; news_claims holds the items a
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

// addNewsStories (22 to 23) adds the sorting of news items into stories.
func addNewsStories(ctx context.Context, tx *sql.Tx) error {
	_, err := tx.ExecContext(ctx, newsStoriesTables)
	return err
}

// newsStoryMessagesTable is shared with the migrations that add and rebuild
// it. A row is an owner message sent from a story or the wake input of a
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

// addNewsStoryMessages (29 to 30) adds the owner messages sent from stories
// on the briefing card.
func addNewsStoryMessages(ctx context.Context, tx *sql.Tx) error {
	_, err := tx.ExecContext(ctx, newsStoryMessagesTable)
	return err
}

// addOwner (14 to 15) adds the table that holds what Acorn calls the owner.
func addOwner(ctx context.Context, tx *sql.Tx) error {
	_, err := tx.ExecContext(ctx, ownerTable)
	return err
}

// pushInstallationsTable is the table registerPushByInstallation adds; each
// row held the Firebase installation ID FCM delivered a device's pushes to.
const pushInstallationsTable = `CREATE TABLE IF NOT EXISTS push_installations (
    device_id TEXT PRIMARY KEY,
    fid TEXT NOT NULL,
    updated_at TEXT NOT NULL
);`

// registerPushByInstallation (17 to 18) replaces push_tokens with
// push_installations. FCM addresses an app by its Firebase installation ID,
// which a registration token is not, so the tokens are dropped; each app
// registers its installation ID again when it next starts.
func registerPushByInstallation(ctx context.Context, tx *sql.Tx) error {
	for _, statement := range []string{`DROP TABLE push_tokens`, pushInstallationsTable} {
		if _, err := tx.ExecContext(ctx, statement); err != nil {
			return err
		}
	}
	return nil
}

// addOwnerSettings (24 to 25) adds the table of the settings the owner saved.
func addOwnerSettings(ctx context.Context, tx *sql.Tx) error {
	_, err := tx.ExecContext(ctx, ownerSettingsTable)
	return err
}

// watchesTable is shared with the migrations that rebuild the watches table.
// A news watch names its section; other watches have none.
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

// addNewsSections (21 to 22) adds news sections, the section and issue flag
// of each watch, and stops registering items of news watches as memory
// sources. The watches table is rebuilt from watchesTable so its stored
// definition matches a new database.
func addNewsSections(ctx context.Context, tx *sql.Tx) error {
	columns := "id, name, kind, target, selector, mode, interval_seconds, status, session_id, next_check_at, last_checked_at, last_error, failures, snapshot, created_at, updated_at"
	for _, statement := range []string{
		newsSectionsTable,
		`CREATE TEMP TABLE watches_v21 AS SELECT ` + columns + ` FROM watches`,
		`DROP TABLE watches`,
		watchesTable,
		`INSERT INTO watches(` + columns + `) SELECT ` + columns + ` FROM watches_v21`,
		`DROP TABLE watches_v21`,
		`CREATE INDEX IF NOT EXISTS idx_watches_due ON watches(status, next_check_at)`,
		`DROP TRIGGER memory_watch_ai`,
		memoryWatchTrigger,
	} {
		if _, err := tx.ExecContext(ctx, statement); err != nil {
			return err
		}
	}
	return nil
}

// addNewsTrials (23 to 24) adds the trial flag of news watches. The watches
// table is rebuilt from watchesTable so its stored definition matches a new
// database.
func addNewsTrials(ctx context.Context, tx *sql.Tx) error {
	columns := "id, name, kind, target, selector, mode, section, issue, interval_seconds, status, session_id, next_check_at, last_checked_at, last_error, failures, snapshot, created_at, updated_at"
	for _, statement := range []string{
		`CREATE TEMP TABLE watches_v23 AS SELECT ` + columns + ` FROM watches`,
		`DROP TABLE watches`,
		watchesTable,
		`INSERT INTO watches(` + columns + `) SELECT ` + columns + ` FROM watches_v23`,
		`DROP TABLE watches_v23`,
		`CREATE INDEX IF NOT EXISTS idx_watches_due ON watches(status, next_check_at)`,
	} {
		if _, err := tx.ExecContext(ctx, statement); err != nil {
			return err
		}
	}
	return nil
}

// threadViewsTable is shared with the migrations that add and rebuild it.
// pinned_at is empty for a view not pinned to the now page.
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

// threadViewActionsTable is shared with the migration that adds it. The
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

// addThreadViews (18 to 19) adds the views runs show in conversations.
func addThreadViews(ctx context.Context, tx *sql.Tx) error {
	_, err := tx.ExecContext(ctx, threadViewsTable)
	return err
}

// addViewActions (19 to 20) adds the buttons and choices the owner sends
// from views.
func addViewActions(ctx context.Context, tx *sql.Tx) error {
	_, err := tx.ExecContext(ctx, threadViewActionsTable)
	return err
}

// addViewPanels (20 to 21) records the trigger that feeds a view, when its
// content last changed and when the owner pinned it to the now page. The
// table is rebuilt from threadViewsTable so its stored definition matches a
// new database.
func addViewPanels(ctx context.Context, tx *sql.Tx) error {
	for _, statement := range []string{
		`DROP INDEX IF EXISTS idx_thread_views_session`,
		`ALTER TABLE thread_views RENAME TO thread_views_v20`,
		threadViewsTable,
		`INSERT INTO thread_views(view_id, session_id, run_id, title, catalog, components_json, data_json, created_at, updated_at)
			SELECT view_id, session_id, run_id, title, catalog, components_json, data_json, created_at, created_at FROM thread_views_v20`,
		`DROP TABLE thread_views_v20`,
	} {
		if _, err := tx.ExecContext(ctx, statement); err != nil {
			return err
		}
	}
	return nil
}
