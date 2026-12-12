package store

// The table definitions the legacy migrations use, as they were at version 43.

// legacyMemoryJobsTable holds the background memory work; failed_at is when a job
// was given up on after its last attempt.
const legacyMemoryJobsTable = `CREATE TABLE IF NOT EXISTS memory_jobs (
 id INTEGER PRIMARY KEY AUTOINCREMENT, operation TEXT NOT NULL, object_id TEXT NOT NULL, version TEXT NOT NULL,
 processor_version TEXT NOT NULL DEFAULT '1', state TEXT NOT NULL DEFAULT 'pending',
 token INTEGER NOT NULL DEFAULT 0, epoch INTEGER NOT NULL DEFAULT 0, attempts INTEGER NOT NULL DEFAULT 0, cursor INTEGER NOT NULL DEFAULT 0,
 lease_until TEXT NOT NULL DEFAULT '', available_at TEXT NOT NULL, error TEXT NOT NULL DEFAULT '',
 created_at TEXT NOT NULL, completed_at TEXT NOT NULL DEFAULT '', failed_at TEXT NOT NULL DEFAULT '',
 UNIQUE(operation,object_id,version,processor_version)
)`

// legacyMemoryMessageTrigger records each session message as a memory source; what
// the owner wrote is queued for extraction.
const legacyMemoryMessageTrigger = `
CREATE TRIGGER IF NOT EXISTS memory_message_ai AFTER INSERT ON session_messages BEGIN
 INSERT INTO memory_sources(id,kind,object_id,version,speaker,session_id,run_id,recorded_at)
 VALUES('message:'||new.id,'message',CAST(new.id AS TEXT),'1',
 CASE WHEN new.role='user' THEN 'owner' WHEN new.role='assistant' THEN 'assistant' ELSE 'system' END,
 new.session_id,new.run_id,new.created_at);
 INSERT OR IGNORE INTO memory_jobs(operation,object_id,version,available_at,created_at)
 SELECT 'extract','message:'||new.id,'1',new.created_at,new.created_at WHERE new.role='user';
 INSERT OR IGNORE INTO memory_source_links(source_id,parent_id)
 SELECT 'message:'||new.id,ref.source_id FROM context_snapshot_refs ref
 WHERE new.role='assistant' AND ref.run_id=new.run_id AND ref.source_id<>'';
END;
`

// legacyMemoryConcernsTable holds each concern's current revision; thread_id is the
// conversation the concern was created in, outcome what it delivers when
// done, and question is 1 for a question of the owner's that is watched for a
// new answer.
const legacyMemoryConcernsTable = `
CREATE TABLE IF NOT EXISTS memory_concerns (
 id TEXT PRIMARY KEY, title TEXT NOT NULL, state TEXT NOT NULL, reason TEXT NOT NULL,
 source_id TEXT NOT NULL REFERENCES memory_sources(id), revision INTEGER NOT NULL,
 review_at TEXT NOT NULL DEFAULT '', created_at TEXT NOT NULL, updated_at TEXT NOT NULL,
 thread_id TEXT NOT NULL, outcome TEXT NOT NULL DEFAULT '', question INTEGER NOT NULL DEFAULT 0
);`

const legacyMemoryConcernRevisionsTable = `
CREATE TABLE IF NOT EXISTS memory_concern_revisions (
 concern_id TEXT NOT NULL REFERENCES memory_concerns(id), revision INTEGER NOT NULL,
 title TEXT NOT NULL, state TEXT NOT NULL, reason TEXT NOT NULL, source_id TEXT NOT NULL REFERENCES memory_sources(id),
 review_at TEXT NOT NULL DEFAULT '', at TEXT NOT NULL, outcome TEXT NOT NULL DEFAULT '', PRIMARY KEY(concern_id,revision)
);`

// legacyMemorySourceLinkTrigger excludes a source derived from an excluded parent:
// always for a whole exclusion, and for a fragment only when the source's run
// read the parent before the fragment was excluded. A run that read it later
// saw it without the fragment. ExcludeSources excludes the sources derived
// before it ran. The v11 migration recreates it from this definition.
const legacyMemorySourceLinkTrigger = `
CREATE TRIGGER IF NOT EXISTS memory_source_link_ai AFTER INSERT ON memory_source_links BEGIN
 INSERT OR IGNORE INTO memory_exclusions(epoch,source_id,quote,request_source_id,reason,created_at)
 SELECT x.epoch,new.source_id,'',x.request_source_id,'derived from an excluded source',x.created_at
 FROM memory_exclusions x WHERE x.source_id=new.parent_id AND (x.quote='' OR EXISTS(SELECT 1 FROM memory_sources s
 JOIN context_snapshot_refs r ON r.run_id=s.run_id AND r.source_id=new.parent_id WHERE s.id=new.source_id AND s.run_id<>'' AND r.epoch<x.epoch))
 ORDER BY x.epoch DESC LIMIT 1;
 UPDATE memory_jobs SET state='done',error='owner excluded source',lease_until=''
 WHERE object_id=new.source_id AND EXISTS(SELECT 1 FROM memory_exclusions WHERE source_id=new.source_id AND quote='');
END;
`

// legacyMemoryWatchTrigger and legacyMemoryEventTrigger register watch items and tool
// results as sources without queueing extraction; only owner messages are
// extracted. Items of news watches are not sources. The v8 and v22
// migrations recreate them from these definitions.
const legacyMemoryWatchTrigger = `
CREATE TRIGGER IF NOT EXISTS memory_watch_ai AFTER INSERT ON watch_items
 WHEN COALESCE((SELECT mode FROM watches WHERE id=new.watch_id),'') <> 'news' BEGIN
 INSERT INTO memory_sources(id,kind,object_id,version,speaker,session_id,recorded_at,occurred_at)
 VALUES('watch:'||new.id,'watch',CAST(new.id AS TEXT),'1','external',COALESCE((SELECT session_id FROM watches WHERE id=new.watch_id),''),new.seen_at,new.published_at);
END;
`

// legacyMemoryTriggerEventTrigger registers the events of package triggers as
// external sources, which evidence can cite and nothing extracts.
const legacyMemoryTriggerEventTrigger = `
CREATE TRIGGER IF NOT EXISTS memory_trigger_event_ai AFTER INSERT ON skill_trigger_events BEGIN
 INSERT INTO memory_sources(id,kind,object_id,version,speaker,recorded_at)
 VALUES('trigger:'||new.id,'trigger',CAST(new.id AS TEXT),'1','external',new.seen_at);
END;
`

const legacyMemoryEventTrigger = `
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

// legacyPortraitSchema is shared with the migration that adds it. Every line cites
// at least one source, so a line left without sources is one whose source was
// forgotten.
const legacyPortraitSchema = `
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

// legacyFollowUpsTable is shared with the migration that adds it. path_size is
// NULL while the watched path was missing.
const legacyFollowUpsTable = `CREATE TABLE IF NOT EXISTS follow_ups (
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

// legacyGoalsTable is shared with the migration that adds it. A conversation has
// at most one active goal.
const legacyGoalsTable = `CREATE TABLE IF NOT EXISTS goals (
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

// legacyBriefingPicksTables are shared with the migrations that add and rebuild
// them. A briefing's picks are recorded once, after its run succeeded, and
// leave with its thread; pieces_at and pushed_at are when the pieces about
// its focus stories were started and its push was sent, empty until then. A
// reaction outlives its story and the briefing it was made on: it keeps the
// story's section, title and sources. sources are JSON arrays of watch ids.
const legacyBriefingPicksTables = `CREATE TABLE IF NOT EXISTS briefing_picks (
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

// legacyNewsStoriesTables are shared with the migration that adds them. A news
// item is sorted once into news_scores; news_claims holds the items a
// worker is sorting. Both go with their item.
const legacyNewsStoriesTables = `CREATE TABLE IF NOT EXISTS news_stories (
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

// legacyNewsStoryMessagesTable is shared with the migrations that add and rebuild
// it. A row is an owner message sent from a story or the wake input of a
// piece about it. It keeps the story as it stood then, as JSON, so it
// outlives the story, which is pruned with its items; it leaves with its
// conversation. The newest row of a story names the story's conversation.
const legacyNewsStoryMessagesTable = `CREATE TABLE IF NOT EXISTS news_story_messages (
    message_id INTEGER PRIMARY KEY,
    session_id TEXT NOT NULL,
    story_id INTEGER NOT NULL,
    intent TEXT NOT NULL CHECK (intent IN ('discuss', 'follow', 'piece')),
    story TEXT NOT NULL,
    created_at TEXT NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_news_story_messages_story ON news_story_messages(story_id, message_id);
CREATE INDEX IF NOT EXISTS idx_news_story_messages_session ON news_story_messages(session_id, message_id);`

// legacyWatchesTable is shared with the migrations that rebuild the watches table.
// A news watch names its section; other watches have none.
const legacyWatchesTable = `CREATE TABLE IF NOT EXISTS watches (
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

const legacyNewsSectionsTable = `CREATE TABLE IF NOT EXISTS news_sections (
    name TEXT PRIMARY KEY,
    position INTEGER NOT NULL,
    preference TEXT NOT NULL DEFAULT '',
    created_at TEXT NOT NULL,
    updated_at TEXT NOT NULL
);`

// legacyThreadViewsTable is shared with the migrations that add and rebuild it.
// pinned_at is empty for a view not pinned to the now page.
const legacyThreadViewsTable = `CREATE TABLE IF NOT EXISTS thread_views (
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

// legacyThreadViewActionsTable is shared with the migration that adds it. The
// primary key lets each action of a view be sent once.
const legacyThreadViewActionsTable = `CREATE TABLE IF NOT EXISTS thread_view_actions (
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

// legacyQueuedMessagesTable is shared with the migration that adds it. A row is an
// owner message sent while a run of its conversation was going; it becomes a
// conversation message when a run takes it, so the conversation keeps the
// order in which the model saw its messages. file_ids is a JSON array of the
// unsent owner files the message sends.
const legacyQueuedMessagesTable = `CREATE TABLE IF NOT EXISTS queued_messages (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    session_id TEXT NOT NULL,
    content TEXT NOT NULL,
    file_ids TEXT NOT NULL DEFAULT '[]',
    created_at TEXT NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_queued_messages_session ON queued_messages(session_id, id);`

// legacyOwnerMessageSendsTable is shared with the migration that adds it. A row is
// the client's id for an owner message it sent, typed or asked from a
// story, with the message while it waits (queued_id) or once it is in the
// conversation (message_id), so the same send made again finds it. A client
// id names one message in all conversations.
const legacyOwnerMessageSendsTable = `CREATE TABLE IF NOT EXISTS owner_message_sends (
    client_id TEXT PRIMARY KEY,
    session_id TEXT NOT NULL,
    queued_id INTEGER,
    message_id INTEGER,
    created_at TEXT NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_owner_message_sends_queued ON owner_message_sends(queued_id) WHERE queued_id IS NOT NULL;`

// legacyRunProcessesTable is shared with the migration that adds it. It names the
// Acorn process executing each running run; a run's row goes when the run
// stops running.
const legacyRunProcessesTable = `CREATE TABLE IF NOT EXISTS run_processes (
    run_id TEXT PRIMARY KEY,
    process TEXT NOT NULL
);`

// legacyRunsFTSDeleteTrigger is shared with the migration that adds it.
const legacyRunsFTSDeleteTrigger = `CREATE TRIGGER IF NOT EXISTS runs_fts_ad AFTER DELETE ON runs BEGIN
  DELETE FROM runs_fts WHERE run_id = old.run_id;
END;`

// legacySkillsTables is shared with the migration that adds them.
const legacySkillsTables = `CREATE TABLE IF NOT EXISTS skills (
    id TEXT PRIMARY KEY,
    markdown TEXT NOT NULL,
    revision INTEGER NOT NULL,
    retired INTEGER NOT NULL DEFAULT 0,
    seed_sha256 TEXT NOT NULL DEFAULT '',
    created_at TEXT NOT NULL,
    updated_at TEXT NOT NULL
);

CREATE TABLE IF NOT EXISTS skill_revisions (
    id TEXT NOT NULL REFERENCES skills(id),
    revision INTEGER NOT NULL,
    markdown TEXT NOT NULL,
    markdown_sha256 TEXT NOT NULL,
    retired INTEGER NOT NULL DEFAULT 0,
    author TEXT NOT NULL,
    run_id TEXT NOT NULL DEFAULT '',
    at TEXT NOT NULL,
    PRIMARY KEY (id, revision)
);`

// legacySkillPackageTables are shared with the migration that adds them: the files
// of each skill revision, and packages read for import waiting for approval.
const legacySkillPackageTables = `CREATE TABLE IF NOT EXISTS skill_files (
    id TEXT NOT NULL,
    revision INTEGER NOT NULL,
    path TEXT NOT NULL,
    content BLOB NOT NULL,
    size INTEGER NOT NULL,
    sha256 TEXT NOT NULL,
    PRIMARY KEY (id, revision, path),
    FOREIGN KEY (id, revision) REFERENCES skill_revisions(id, revision)
);

CREATE TABLE IF NOT EXISTS skill_package_stages (
    sha256 TEXT PRIMARY KEY,
    name TEXT NOT NULL,
    markdown TEXT NOT NULL,
    staged_at TEXT NOT NULL
);

CREATE TABLE IF NOT EXISTS skill_package_stage_files (
    sha256 TEXT NOT NULL REFERENCES skill_package_stages(sha256),
    path TEXT NOT NULL,
    content BLOB NOT NULL,
    PRIMARY KEY (sha256, path)
);`

// legacySkillSecretsTable is shared with the migration that adds it: the values of
// the secrets a skill package's MCP server declares, by skill and name.
const legacySkillSecretsTable = `CREATE TABLE IF NOT EXISTS skill_secrets (
    skill TEXT NOT NULL REFERENCES skills(id),
    name TEXT NOT NULL,
    value TEXT NOT NULL,
    updated_at TEXT NOT NULL,
    PRIMARY KEY (skill, name)
);`

// legacySkillTriggerTables are shared with the migration that adds them: the
// schedule of each trigger of a skill in use, the events trigger commands
// printed, unique per skill, trigger and key, and the thread each skill's
// trigger runs happen in.
const legacySkillTriggerTables = `CREATE TABLE IF NOT EXISTS skill_triggers (
    skill TEXT NOT NULL,
    name TEXT NOT NULL,
    schedule TEXT NOT NULL,
    status TEXT NOT NULL,
    next_at TEXT NOT NULL,
    failures INTEGER NOT NULL DEFAULT 0,
    last_error TEXT NOT NULL DEFAULT '',
    last_run_at TEXT NOT NULL DEFAULT '',
    PRIMARY KEY (skill, name)
);

CREATE TABLE IF NOT EXISTS skill_trigger_events (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    skill TEXT NOT NULL,
    trigger_name TEXT NOT NULL,
    event_key TEXT NOT NULL,
    text TEXT NOT NULL,
    status TEXT NOT NULL,
    run_id TEXT NOT NULL DEFAULT '',
    seen_at TEXT NOT NULL,
    UNIQUE (skill, trigger_name, event_key)
);

CREATE INDEX IF NOT EXISTS skill_trigger_events_status ON skill_trigger_events(status, id);

CREATE TABLE IF NOT EXISTS skill_threads (
    skill TEXT PRIMARY KEY,
    thread_id TEXT NOT NULL
);`

// legacyPersonaTable is shared with the migration that adds it. The newest
// revision is the current persona.
const legacyPersonaTable = `CREATE TABLE IF NOT EXISTS persona_revisions (
    revision INTEGER PRIMARY KEY,
    content TEXT NOT NULL,
    content_sha256 TEXT NOT NULL,
    author TEXT NOT NULL,
    device_id TEXT NOT NULL DEFAULT '',
    at TEXT NOT NULL
);`

// legacyOwnerTable is shared with the migration that adds it. Its one row holds
// what Acorn calls the owner; no row means the owner is unnamed.
const legacyOwnerTable = `CREATE TABLE IF NOT EXISTS owner (
    id INTEGER PRIMARY KEY CHECK (id = 1),
    name TEXT NOT NULL,
    updated_at TEXT NOT NULL
);`

// legacyOwnerSettingsTable is shared with the migration that adds it. Each row is
// a setting the owner saved, as JSON; settings without a row are at their
// defaults.
const legacyOwnerSettingsTable = `CREATE TABLE IF NOT EXISTS owner_settings (
    key TEXT PRIMARY KEY,
    value TEXT NOT NULL,
    device_id TEXT NOT NULL DEFAULT '',
    updated_at TEXT NOT NULL
);`

// legacyNotificationsTable is shared with the migrations that rebuild the table, so
// an upgraded database and a new one store the same definition.
const legacyNotificationsTable = `CREATE TABLE IF NOT EXISTS notifications (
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

const legacyNotificationsDueIndex = `CREATE INDEX IF NOT EXISTS idx_notifications_due ON notifications(status, send_after);`

// legacySubRunsTable is shared with the migration that adds it. A sub-run is a run
// of its parent's conversation; its status, output and error are its run's.
const legacySubRunsTable = `CREATE TABLE IF NOT EXISTS sub_runs (
    run_id TEXT PRIMARY KEY,
    parent_run_id TEXT NOT NULL,
    task INTEGER NOT NULL,
    attempt INTEGER NOT NULL,
    brief TEXT NOT NULL,
    submission TEXT NOT NULL DEFAULT '',
    verdict TEXT NOT NULL DEFAULT '',
    feedback TEXT NOT NULL DEFAULT '',
    delivered INTEGER NOT NULL DEFAULT 0,
    created_at TEXT NOT NULL,
    UNIQUE(parent_run_id, task, attempt)
);`

// legacyThreadFilesTable is shared with the migration that adds it. A file's
// content is kept as files/<file_id> in the storage directory.
const legacyThreadFilesTable = `CREATE TABLE IF NOT EXISTS thread_files (
    file_id TEXT PRIMARY KEY,
    session_id TEXT NOT NULL,
    message_id INTEGER NOT NULL DEFAULT 0,
    run_id TEXT NOT NULL DEFAULT '',
    origin TEXT NOT NULL CHECK (origin IN ('owner','agent')),
    name TEXT NOT NULL,
    mime_type TEXT NOT NULL,
    size_bytes INTEGER NOT NULL,
    sha256 TEXT NOT NULL,
    created_at TEXT NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_thread_files_session ON thread_files(session_id, created_at);`

// legacyKernelMessageTrigger and legacyKernelSourceLinkTrigger are the kernel
// triggers version 43 recreates without the extraction jobs.
const legacyKernelMessageTrigger = `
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

const legacyKernelSourceLinkTrigger = `
CREATE TRIGGER IF NOT EXISTS memory_source_link_ai AFTER INSERT ON memory_source_links BEGIN
 INSERT OR IGNORE INTO memory_exclusions(epoch,source_id,quote,request_source_id,reason,created_at)
 SELECT x.epoch,new.source_id,'',x.request_source_id,'derived from an excluded source',x.created_at
 FROM memory_exclusions x WHERE x.source_id=new.parent_id AND (x.quote='' OR EXISTS(SELECT 1 FROM memory_sources s
 JOIN context_snapshot_refs r ON r.run_id=s.run_id AND r.source_id=new.parent_id WHERE s.id=new.source_id AND s.run_id<>'' AND r.epoch<x.epoch))
 ORDER BY x.epoch DESC LIMIT 1;
END;
`

// legacyOakTriggers are the oak triggers on kernel tables version 43 adds:
// they queue the extraction of the owner's own words and finish the jobs of a
// source excluded whole.
const legacyOakTriggers = `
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
