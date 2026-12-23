package store

// storeBootstrapTables creates the kernel's tables outside the memory
// schema.
const storeBootstrapTables = `
CREATE TABLE IF NOT EXISTS sessions (
    session_id TEXT PRIMARY KEY,
    title TEXT NOT NULL DEFAULT '',
    created_at TEXT NOT NULL,
    updated_at TEXT NOT NULL
, work_dir TEXT NOT NULL DEFAULT '', agent TEXT NOT NULL DEFAULT '', agent_session TEXT NOT NULL DEFAULT '', agent_handover INTEGER NOT NULL DEFAULT 0);

CREATE TABLE IF NOT EXISTS session_messages (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    session_id TEXT NOT NULL,
    turn_index INTEGER NOT NULL,
    role TEXT NOT NULL,
    content TEXT NOT NULL,
    run_id TEXT NOT NULL DEFAULT '',
    created_at TEXT NOT NULL
);

CREATE TABLE IF NOT EXISTS runs (
    run_id TEXT PRIMARY KEY,
    session_id TEXT NOT NULL DEFAULT '',
    turn_index INTEGER NOT NULL DEFAULT 0,
    status TEXT NOT NULL,
    input_text TEXT NOT NULL,
    output_text TEXT NOT NULL DEFAULT '',
    error_text TEXT NOT NULL DEFAULT '',
    created_at TEXT NOT NULL,
    finished_at TEXT NOT NULL DEFAULT ''
);

CREATE TABLE IF NOT EXISTS events (
    sequence INTEGER PRIMARY KEY AUTOINCREMENT,
    run_id TEXT NOT NULL,
    kind TEXT NOT NULL,
    payload_json TEXT NOT NULL,
    created_at TEXT NOT NULL
);

CREATE TABLE IF NOT EXISTS pending_actions (
    action_id TEXT PRIMARY KEY,
    run_id TEXT NOT NULL,
    interrupt_id TEXT NOT NULL DEFAULT '',
    kind TEXT NOT NULL,
    subject TEXT NOT NULL DEFAULT '',
    payload_json TEXT NOT NULL,
    status TEXT NOT NULL,
    reason TEXT NOT NULL DEFAULT '',
    decision_json TEXT NOT NULL DEFAULT '',
    created_at TEXT NOT NULL,
    resolved_at TEXT NOT NULL DEFAULT ''
);

CREATE TABLE IF NOT EXISTS artifacts (
    artifact_id TEXT PRIMARY KEY,
    run_id TEXT NOT NULL,
    session_id TEXT NOT NULL DEFAULT '',
    source_tool_result_ref TEXT NOT NULL DEFAULT '',
    kind TEXT NOT NULL,
    title TEXT NOT NULL DEFAULT '',
    mime_type TEXT NOT NULL DEFAULT '',
    relative_path TEXT NOT NULL,
    size_bytes INTEGER NOT NULL,
    sha256 TEXT NOT NULL,
    created_at TEXT NOT NULL
);

CREATE TABLE IF NOT EXISTS agent_checkpoints (
    checkpoint_id TEXT PRIMARY KEY,
    data BLOB NOT NULL,
    updated_at TEXT NOT NULL
);

CREATE TABLE IF NOT EXISTS mcp_oauth_tokens (
    provider_name TEXT PRIMARY KEY,
    access_token TEXT,
    refresh_token TEXT,
    expiry TEXT,
    updated_at TEXT
);


CREATE TABLE IF NOT EXISTS context_snapshots (
    hash TEXT PRIMARY KEY,
    content TEXT NOT NULL,
    created_at TEXT NOT NULL
);

` + skillsTables + `

` + skillPackageTables + `

` + skillSecretsTable + `

` + skillTriggerTables + `

` + threadFilesTable + `

` + runProcessesTable + `

` + queuedMessagesTable + `

` + ownerMessageSendsTable + `

` + subRunsTable + `

`

// storeBootstrapIndexes creates the kernel's indexes, full-text table and its
// sync triggers once every table exists.
const storeBootstrapIndexes = `
CREATE INDEX IF NOT EXISTS idx_session_messages_run_id ON session_messages(run_id);
CREATE INDEX IF NOT EXISTS idx_session_messages_session_turn ON session_messages(session_id, turn_index);
CREATE INDEX IF NOT EXISTS idx_runs_session_created ON runs(session_id, created_at DESC);
CREATE INDEX IF NOT EXISTS idx_events_kind_created ON events(kind, created_at);
CREATE INDEX IF NOT EXISTS idx_events_run_sequence ON events(run_id, sequence ASC);
CREATE INDEX IF NOT EXISTS idx_pending_actions_run_id_status ON pending_actions(run_id, status, created_at DESC);
CREATE UNIQUE INDEX IF NOT EXISTS idx_pending_actions_interrupt_id ON pending_actions(interrupt_id) WHERE interrupt_id <> '';
CREATE INDEX IF NOT EXISTS idx_artifacts_run ON artifacts(run_id, created_at ASC, artifact_id ASC);
CREATE INDEX IF NOT EXISTS idx_artifacts_session ON artifacts(session_id, created_at ASC, artifact_id ASC);

CREATE VIRTUAL TABLE IF NOT EXISTS runs_fts USING fts5(run_id UNINDEXED, input_text, output_text, tokenize='trigram');
CREATE TRIGGER IF NOT EXISTS runs_fts_ai AFTER INSERT ON runs BEGIN
  INSERT INTO runs_fts(run_id, input_text, output_text) VALUES (new.run_id, new.input_text, new.output_text);
END;
CREATE TRIGGER IF NOT EXISTS runs_fts_au AFTER UPDATE OF input_text, output_text ON runs BEGIN
  DELETE FROM runs_fts WHERE run_id = new.run_id;
  INSERT INTO runs_fts(run_id, input_text, output_text) VALUES (new.run_id, new.input_text, new.output_text);
END;
` + runsFTSDeleteTrigger + `
`

// runsFTSDeleteTrigger is shared with the migration that adds it.
const runsFTSDeleteTrigger = `CREATE TRIGGER IF NOT EXISTS runs_fts_ad AFTER DELETE ON runs BEGIN
  DELETE FROM runs_fts WHERE run_id = old.run_id;
END;`

// skillsTables is shared with the migration that adds them.
const skillsTables = `CREATE TABLE IF NOT EXISTS skills (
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

// skillPackageTables are shared with the migration that adds them: the files
// of each skill revision, and packages read for import waiting for approval.
const skillPackageTables = `CREATE TABLE IF NOT EXISTS skill_files (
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

// skillSecretsTable is shared with the migration that adds it: the values of
// the secrets a skill package's MCP server declares, by skill and name.
const skillSecretsTable = `CREATE TABLE IF NOT EXISTS skill_secrets (
    skill TEXT NOT NULL REFERENCES skills(id),
    name TEXT NOT NULL,
    value TEXT NOT NULL,
    updated_at TEXT NOT NULL,
    PRIMARY KEY (skill, name)
);`

// skillTriggerTables are shared with the migration that adds them: the
// schedule of each trigger of a skill in use, the events trigger commands
// printed, unique per skill, trigger and key, and the thread each skill's
// trigger runs happen in.
const skillTriggerTables = `CREATE TABLE IF NOT EXISTS skill_triggers (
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
