CREATE TABLE agent_checkpoints (
    checkpoint_id TEXT PRIMARY KEY,
    data BLOB NOT NULL,
    updated_at TEXT NOT NULL
);
CREATE TABLE artifacts (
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
CREATE TABLE context_snapshot_refs (
 hash TEXT NOT NULL, run_id TEXT NOT NULL, source_id TEXT NOT NULL DEFAULT '', record_id TEXT NOT NULL DEFAULT '',
 epoch INTEGER NOT NULL, PRIMARY KEY(hash,run_id,source_id,record_id)
);
CREATE TABLE context_snapshots (
    hash TEXT PRIMARY KEY,
    content TEXT NOT NULL,
    created_at TEXT NOT NULL
);
CREATE TABLE events (
    sequence INTEGER PRIMARY KEY AUTOINCREMENT,
    run_id TEXT NOT NULL,
    kind TEXT NOT NULL,
    payload_json TEXT NOT NULL,
    created_at TEXT NOT NULL
);
CREATE TABLE mcp_oauth_tokens (
    provider_name TEXT PRIMARY KEY,
    access_token TEXT,
    refresh_token TEXT,
    expiry TEXT,
    updated_at TEXT
);
CREATE TABLE memory_exclusions (
 id INTEGER PRIMARY KEY AUTOINCREMENT, epoch INTEGER NOT NULL, source_id TEXT NOT NULL REFERENCES memory_sources(id),
 quote TEXT NOT NULL DEFAULT '', request_source_id TEXT NOT NULL REFERENCES memory_sources(id),
 reason TEXT NOT NULL, created_at TEXT NOT NULL, UNIQUE(source_id,quote)
);
CREATE TABLE memory_source_links (
 source_id TEXT NOT NULL REFERENCES memory_sources(id), parent_id TEXT NOT NULL REFERENCES memory_sources(id),
 CHECK(source_id <> parent_id), PRIMARY KEY(source_id,parent_id)
);
CREATE TABLE memory_sources (
 id TEXT PRIMARY KEY, kind TEXT NOT NULL, object_id TEXT NOT NULL, version TEXT NOT NULL,
 speaker TEXT NOT NULL, session_id TEXT NOT NULL DEFAULT '', run_id TEXT NOT NULL DEFAULT '',
 body TEXT NOT NULL DEFAULT '', recorded_at TEXT NOT NULL, occurred_at TEXT NOT NULL DEFAULT '',
 UNIQUE(kind, object_id, version)
);
CREATE TABLE memory_state (id INTEGER PRIMARY KEY CHECK(id=1), epoch INTEGER NOT NULL, request_run_id TEXT NOT NULL DEFAULT '');
CREATE TABLE owner_message_sends (
    client_id TEXT PRIMARY KEY,
    session_id TEXT NOT NULL,
    queued_id INTEGER,
    message_id INTEGER,
    created_at TEXT NOT NULL
);
CREATE TABLE pending_actions (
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
CREATE TABLE queued_messages (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    session_id TEXT NOT NULL,
    content TEXT NOT NULL,
    file_ids TEXT NOT NULL DEFAULT '[]',
    created_at TEXT NOT NULL
);
CREATE TABLE run_processes (
    run_id TEXT PRIMARY KEY,
    process TEXT NOT NULL
);
CREATE TABLE runs (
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
CREATE VIRTUAL TABLE runs_fts USING fts5(run_id UNINDEXED, input_text, output_text, tokenize='trigram');
CREATE TABLE schema_modules (module TEXT PRIMARY KEY, version INTEGER NOT NULL);
CREATE TABLE session_messages (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    session_id TEXT NOT NULL,
    turn_index INTEGER NOT NULL,
    role TEXT NOT NULL,
    content TEXT NOT NULL,
    run_id TEXT NOT NULL DEFAULT '',
    created_at TEXT NOT NULL
);
CREATE TABLE sessions (
    session_id TEXT PRIMARY KEY,
    title TEXT NOT NULL DEFAULT '',
    created_at TEXT NOT NULL,
    updated_at TEXT NOT NULL
, work_dir TEXT NOT NULL DEFAULT '', agent TEXT NOT NULL DEFAULT '', agent_session TEXT NOT NULL DEFAULT '', agent_handover INTEGER NOT NULL DEFAULT 0);
CREATE TABLE skill_files (
    id TEXT NOT NULL,
    revision INTEGER NOT NULL,
    path TEXT NOT NULL,
    content BLOB NOT NULL,
    size INTEGER NOT NULL,
    sha256 TEXT NOT NULL,
    PRIMARY KEY (id, revision, path),
    FOREIGN KEY (id, revision) REFERENCES skill_revisions(id, revision)
);
CREATE TABLE skill_package_stage_files (
    sha256 TEXT NOT NULL REFERENCES skill_package_stages(sha256),
    path TEXT NOT NULL,
    content BLOB NOT NULL,
    PRIMARY KEY (sha256, path)
);
CREATE TABLE skill_package_stages (
    sha256 TEXT PRIMARY KEY,
    name TEXT NOT NULL,
    markdown TEXT NOT NULL,
    staged_at TEXT NOT NULL
);
CREATE TABLE skill_revisions (
    id TEXT NOT NULL REFERENCES skills(id),
    revision INTEGER NOT NULL,
    markdown TEXT NOT NULL,
    markdown_sha256 TEXT NOT NULL,
    retired INTEGER NOT NULL DEFAULT 0,
    author TEXT NOT NULL,
    run_id TEXT NOT NULL DEFAULT '',
    at TEXT NOT NULL,
    PRIMARY KEY (id, revision)
);
CREATE TABLE skill_secrets (
    skill TEXT NOT NULL REFERENCES skills(id),
    name TEXT NOT NULL,
    value TEXT NOT NULL,
    updated_at TEXT NOT NULL,
    PRIMARY KEY (skill, name)
);
CREATE TABLE skill_threads (
    skill TEXT PRIMARY KEY,
    thread_id TEXT NOT NULL
);
CREATE TABLE skill_trigger_events (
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
CREATE TABLE skill_triggers (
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
CREATE TABLE skills (
    id TEXT PRIMARY KEY,
    markdown TEXT NOT NULL,
    revision INTEGER NOT NULL,
    retired INTEGER NOT NULL DEFAULT 0,
    seed_sha256 TEXT NOT NULL DEFAULT '',
    created_at TEXT NOT NULL,
    updated_at TEXT NOT NULL
);
CREATE TABLE sub_runs (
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
);
CREATE TABLE thread_files (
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
CREATE TABLE thread_summaries (
 session_id TEXT PRIMARY KEY, through_message_id INTEGER NOT NULL, epoch INTEGER NOT NULL,
 content TEXT NOT NULL, updated_at TEXT NOT NULL
);
CREATE TABLE thread_summary_sources (
 session_id TEXT NOT NULL REFERENCES thread_summaries(session_id), source_id TEXT NOT NULL REFERENCES memory_sources(id),
 PRIMARY KEY(session_id, source_id)
);
CREATE INDEX idx_artifacts_run ON artifacts(run_id, created_at ASC, artifact_id ASC);
CREATE INDEX idx_artifacts_session ON artifacts(session_id, created_at ASC, artifact_id ASC);
CREATE INDEX idx_events_kind_created ON events(kind, created_at);
CREATE INDEX idx_events_run_sequence ON events(run_id, sequence ASC);
CREATE INDEX idx_memory_source_links_parent ON memory_source_links(parent_id,source_id);
CREATE INDEX idx_memory_sources_run ON memory_sources(run_id);
CREATE INDEX idx_memory_sources_session ON memory_sources(session_id,recorded_at);
CREATE INDEX idx_memory_sources_speaker ON memory_sources(speaker,recorded_at);
CREATE INDEX idx_owner_message_sends_queued ON owner_message_sends(queued_id) WHERE queued_id IS NOT NULL;
CREATE UNIQUE INDEX idx_pending_actions_interrupt_id ON pending_actions(interrupt_id) WHERE interrupt_id <> '';
CREATE INDEX idx_pending_actions_run_id_status ON pending_actions(run_id, status, created_at DESC);
CREATE INDEX idx_queued_messages_session ON queued_messages(session_id, id);
CREATE INDEX idx_runs_session_created ON runs(session_id, created_at DESC);
CREATE INDEX idx_session_messages_run_id ON session_messages(run_id);
CREATE INDEX idx_session_messages_session_turn ON session_messages(session_id, turn_index);
CREATE INDEX idx_thread_files_session ON thread_files(session_id, created_at);
CREATE INDEX idx_thread_summary_sources_source ON thread_summary_sources(source_id,session_id);
CREATE INDEX skill_trigger_events_status ON skill_trigger_events(status, id);
CREATE TRIGGER memory_event_ai AFTER INSERT ON events
 WHEN new.kind IN ('tool.call.succeeded','tool.call.failed') BEGIN
 INSERT INTO memory_sources(id,kind,object_id,version,speaker,session_id,run_id,recorded_at)
 VALUES('event:'||new.sequence,'event',CAST(new.sequence AS TEXT),'1','tool',
 COALESCE((SELECT session_id FROM runs WHERE run_id=new.run_id),''),new.run_id,new.created_at);
 INSERT OR IGNORE INTO memory_source_links(source_id,parent_id)
 SELECT 'event:'||new.sequence,ref.source_id FROM context_snapshot_refs ref
 WHERE ref.run_id=new.run_id AND ref.source_id<>'' AND ref.source_id<>'event:'||new.sequence;
END;
CREATE TRIGGER memory_message_ai AFTER INSERT ON session_messages BEGIN
 INSERT INTO memory_sources(id,kind,object_id,version,speaker,session_id,run_id,recorded_at)
 VALUES('message:'||new.id,'message',CAST(new.id AS TEXT),'1',
 CASE WHEN new.role='user' THEN 'owner' WHEN new.role='assistant' THEN 'assistant' ELSE 'system' END,
 new.session_id,new.run_id,new.created_at);
 INSERT OR IGNORE INTO memory_source_links(source_id,parent_id)
 SELECT 'message:'||new.id,ref.source_id FROM context_snapshot_refs ref
 WHERE new.role='assistant' AND ref.run_id=new.run_id AND ref.source_id<>'';
END;
CREATE TRIGGER memory_message_run_au AFTER UPDATE OF run_id ON session_messages BEGIN
 UPDATE memory_sources SET run_id=new.run_id WHERE id='message:'||new.id;
END;
CREATE TRIGGER memory_source_link_ai AFTER INSERT ON memory_source_links BEGIN
 INSERT OR IGNORE INTO memory_exclusions(epoch,source_id,quote,request_source_id,reason,created_at)
 SELECT x.epoch,new.source_id,'',x.request_source_id,'derived from an excluded source',x.created_at
 FROM memory_exclusions x WHERE x.source_id=new.parent_id AND (x.quote='' OR EXISTS(SELECT 1 FROM memory_sources s
 JOIN context_snapshot_refs r ON r.run_id=s.run_id AND r.source_id=new.parent_id WHERE s.id=new.source_id AND s.run_id<>'' AND r.epoch<x.epoch))
 ORDER BY x.epoch DESC LIMIT 1;
END;
CREATE TRIGGER memory_trigger_event_ai AFTER INSERT ON skill_trigger_events BEGIN
 INSERT INTO memory_sources(id,kind,object_id,version,speaker,recorded_at)
 VALUES('trigger:'||new.id,'trigger',CAST(new.id AS TEXT),'1','external',new.seen_at);
END;
