package store

// The upgrade of a database from before the schema was versioned per module.
// Its migrations and the table definitions they use are frozen as they were
// at version 43, the last version of the single schema: they bring an older
// database to version 43, where the kernel and oak modules start at version 1.

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"time"

	"github.com/ycvk/acorn/internal/core"
	kernel "github.com/ycvk/acorn/internal/store"
	"gopkg.in/yaml.v3"
)

// legacyVersion is the last version of the single schema.
const legacyVersion = 43

// upgradeLegacy brings a database without schema modules to version 43. It
// refuses a database with no version and one at a version this build does
// not know.
func upgradeLegacy(ctx context.Context, s *kernel.Store) error {
	db := s.Writer()
	var version int
	if err := db.QueryRowContext(ctx, `PRAGMA user_version`).Scan(&version); err != nil {
		return fmt.Errorf("read schema version: %w", err)
	}
	switch {
	case version == 0:
		return fmt.Errorf("%w: the database has no schema version; restore a backup made by Acorn or start from an empty storage directory", core.ErrUnsupportedStorageSchema)
	case version >= legacyVersion:
		return fmt.Errorf("%w: the database is at schema version %d without schema modules; install a newer Acorn", core.ErrUnsupportedStorageSchema, version)
	}
	return migrateSchema(ctx, db, version, legacyMigrations(s))
}

// legacyMigrations[i] upgrades a database from version i+1 to version i+2.
// The upgrade to version 5 excludes sources, so it runs through the store and
// its extension.
func legacyMigrations(s *kernel.Store) []func(context.Context, *sql.Tx) error {
	return []func(context.Context, *sql.Tx) error{
		addNotificationActionID,
		addNotificationBrowserURL,
		addSkills,
		func(ctx context.Context, tx *sql.Tx) error { return forgetDeletedThreads(ctx, s, tx) },
		adoptAgentSkills,
		addPersona,
		extractOwnerSourcesOnly,
		requeueBudgetFailedMemoryJobs,
		addThreadFiles,
		inheritFragmentExclusionsByEpoch,
		addRunProcesses,
		addSkillSecrets,
		addSkillTriggers,
		addOwner,
		addConcernThreads,
		addConcernOutcomes,
		registerPushByInstallation,
		addThreadViews,
		addViewActions,
		addViewPanels,
		addNewsSections,
		addNewsStories,
		addNewsTrials,
		addOwnerSettings,
		requeueCanceledWork,
		keyFeedEntriesAcrossRevisions,
		addMemoryJobFailures,
		addBriefingPicks,
		addNewsStoryMessages,
		addQueuedMessages,
		addFollowUpsAndGoals,
		addGoalEndRuns,
		addSubRuns,
		addPortrait,
		ownerSourcesFromUserMessages,
		dropUnreadSnapshotRefs,
		addBriefingPieces,
		dropPhoneNotifications,
		addWatchedQuestions,
		addOwnerMessageSends,
		dropRemoteClientTables,
		versionModules,
	}
}

// migrateSchema applies steps[from-1:] in order. Each step commits with its
// version bump, so an interrupted upgrade resumes at the first unfinished
// step. Foreign keys are off during the upgrade, as table rebuilds require,
// and every step must leave none broken.
func migrateSchema(ctx context.Context, db *sql.DB, from int, steps []func(context.Context, *sql.Tx) error) error {
	if from < 1 || from > len(steps)+1 {
		return fmt.Errorf("no migration path from schema version %d", from)
	}
	if _, err := db.ExecContext(ctx, `PRAGMA foreign_keys = OFF`); err != nil {
		return err
	}
	for version := from; version <= len(steps); version++ {
		if err := migrateStep(ctx, db, version, steps[version-1]); err != nil {
			return fmt.Errorf("migrate schema %d to %d: %w", version, version+1, err)
		}
	}
	_, err := db.ExecContext(ctx, `PRAGMA foreign_keys = ON`)
	return err
}

func migrateStep(ctx context.Context, db *sql.DB, version int, step func(context.Context, *sql.Tx) error) (err error) {
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer kernel.RollbackOnErr(tx, &err, "migrate schema")
	if err := step(ctx, tx); err != nil {
		return err
	}
	broken, err := brokenForeignKeys(ctx, tx)
	if err != nil {
		return err
	}
	if broken {
		return fmt.Errorf("migration leaves broken foreign keys")
	}
	if _, err := tx.ExecContext(ctx, fmt.Sprintf("PRAGMA user_version = %d", version+1)); err != nil {
		return err
	}
	return tx.Commit()
}

func brokenForeignKeys(ctx context.Context, tx *sql.Tx) (bool, error) {
	rows, err := tx.QueryContext(ctx, `PRAGMA foreign_key_check`)
	if err != nil {
		return false, err
	}
	defer rows.Close()
	broken := rows.Next()
	return broken, rows.Err()
}

// addNotificationActionID (1 to 2) records which pending action a push
// announces. The table is rebuilt from legacyNotificationsTable so its stored
// definition matches a new database.
func addNotificationActionID(ctx context.Context, tx *sql.Tx) error {
	columns := "id, title, body, thread_id, run_id, status, send_after, error_text, created_at, sent_at"
	for _, statement := range []string{
		`ALTER TABLE notifications RENAME TO notifications_v1`,
		legacyNotificationsTable,
		`INSERT INTO notifications(` + columns + `) SELECT ` + columns + ` FROM notifications_v1`,
		`DROP TABLE notifications_v1`,
		legacyNotificationsDueIndex,
	} {
		if _, err := tx.ExecContext(ctx, statement); err != nil {
			return err
		}
	}
	return nil
}

// addNotificationBrowserURL (2 to 3) records the page a tap on a push opens in
// the agent's browser, rebuilding the table the same way.
func addNotificationBrowserURL(ctx context.Context, tx *sql.Tx) error {
	columns := "id, title, body, thread_id, run_id, status, send_after, error_text, created_at, sent_at, action_id"
	for _, statement := range []string{
		`ALTER TABLE notifications RENAME TO notifications_v2`,
		legacyNotificationsTable,
		`INSERT INTO notifications(` + columns + `) SELECT ` + columns + ` FROM notifications_v2`,
		`DROP TABLE notifications_v2`,
		legacyNotificationsDueIndex,
	} {
		if _, err := tx.ExecContext(ctx, statement); err != nil {
			return err
		}
	}
	return nil
}

// addSkills (3 to 4) adds the skills and their revisions; the built-in skills
// are written on the next start.
func addSkills(ctx context.Context, tx *sql.Tx) error {
	_, err := tx.ExecContext(ctx, legacySkillsTables)
	return err
}

// forgetDeletedThreads (4 to 5) removes a run's search entry with the run, and
// finishes the threads deleted while deletion only removed their messages:
// their conversation sources are excluded on the owner's deletion request and
// their runs' records removed, as DeleteThread does.
func forgetDeletedThreads(ctx context.Context, s *kernel.Store, tx *sql.Tx) error {
	if _, err := tx.ExecContext(ctx, legacyRunsFTSDeleteTrigger); err != nil {
		return err
	}
	rows, err := tx.QueryContext(ctx, `SELECT session_id FROM runs WHERE session_id <> '' AND session_id NOT IN (SELECT session_id FROM sessions)
		UNION SELECT session_id FROM memory_sources WHERE kind IN ('message','event') AND session_id <> '' AND session_id NOT IN (SELECT session_id FROM sessions)`)
	if err != nil {
		return err
	}
	deleted, err := stringRows(rows)
	if err != nil {
		return err
	}
	now := time.Now().UTC()
	for _, sessionID := range deleted {
		rows, err := tx.QueryContext(ctx, `SELECT id FROM memory_sources WHERE session_id = ? AND kind IN ('message','event') ORDER BY id`, sessionID)
		if err != nil {
			return err
		}
		sources, err := stringRows(rows)
		if err != nil {
			return err
		}
		if len(sources) > 0 {
			request := core.MemorySource{ID: "request:deleted-" + sessionID, Kind: core.MemoryRequestSource, ObjectID: "request:deleted-" + sessionID, Version: "1", Speaker: "owner", Body: "Delete conversation " + sessionID, RecordedAt: now}
			if err := kernel.RegisterSource(ctx, tx, request); err != nil {
				return err
			}
			if _, err := s.ExcludeSources(ctx, tx, kernel.SourceExclusion{SourceIDs: sources, RequestSourceID: request.ID, Reason: "owner deleted the conversation", Now: now}); err != nil {
				return err
			}
		}
		paths, err := purgeDeletedThread(ctx, tx, sessionID)
		if err != nil {
			return err
		}
		if len(paths) > 0 {
			return fmt.Errorf("deleted thread %s left artifacts %v, whose files an upgrade cannot remove", sessionID, paths)
		}
	}
	return nil
}

// purgeDeletedThread deletes a thread's rows with the tables of version 4
// and returns the relative paths of its artifact files. The migration keeps
// its own copy because purgeThread follows the current schema.
func purgeDeletedThread(ctx context.Context, tx *sql.Tx, sessionID string) ([]string, error) {
	rows, err := tx.QueryContext(ctx, `SELECT run_id FROM runs WHERE session_id = ?`, sessionID)
	if err != nil {
		return nil, err
	}
	runIDs, err := stringRows(rows)
	if err != nil {
		return nil, err
	}
	runs, err := json.Marshal(append([]string{}, runIDs...))
	if err != nil {
		return nil, err
	}
	rows, err = tx.QueryContext(ctx, `SELECT relative_path FROM artifacts WHERE session_id = ? OR run_id IN (SELECT value FROM json_each(?))`, sessionID, string(runs))
	if err != nil {
		return nil, err
	}
	paths, err := stringRows(rows)
	if err != nil {
		return nil, err
	}
	for _, step := range []struct {
		query string
		args  []any
	}{
		// A snapshot leaves with the thread when no other run used it.
		{`DELETE FROM context_snapshots WHERE hash IN (
			SELECT hash FROM context_snapshot_refs WHERE run_id IN (SELECT value FROM json_each(?1))
			UNION SELECT json_extract(payload_json, '$.hash') FROM events WHERE kind = 'presence.snapshot' AND run_id IN (SELECT value FROM json_each(?1)))
		  AND hash NOT IN (SELECT hash FROM context_snapshot_refs WHERE run_id NOT IN (SELECT value FROM json_each(?1)))
		  AND hash NOT IN (SELECT json_extract(payload_json, '$.hash') FROM events WHERE kind = 'presence.snapshot' AND run_id NOT IN (SELECT value FROM json_each(?1)) AND json_extract(payload_json, '$.hash') IS NOT NULL)`, []any{string(runs)}},
		{`DELETE FROM context_snapshot_refs WHERE run_id IN (SELECT value FROM json_each(?))`, []any{string(runs)}},
		{`DELETE FROM events WHERE run_id IN (SELECT value FROM json_each(?))`, []any{string(runs)}},
		{`DELETE FROM pending_actions WHERE run_id IN (SELECT value FROM json_each(?))`, []any{string(runs)}},
		{`DELETE FROM agent_checkpoints WHERE checkpoint_id IN (SELECT value FROM json_each(?))`, []any{string(runs)}},
		{`DELETE FROM artifacts WHERE session_id = ? OR run_id IN (SELECT value FROM json_each(?))`, []any{sessionID, string(runs)}},
		{`DELETE FROM notifications WHERE thread_id = ? OR run_id IN (SELECT value FROM json_each(?))`, []any{sessionID, string(runs)}},
		{`DELETE FROM thread_summary_sources WHERE session_id = ?`, []any{sessionID}},
		{`DELETE FROM thread_summaries WHERE session_id = ?`, []any{sessionID}},
		{`DELETE FROM runs WHERE session_id = ?`, []any{sessionID}},
		{`DELETE FROM session_messages WHERE session_id = ?`, []any{sessionID}},
		{`DELETE FROM sessions WHERE session_id = ?`, []any{sessionID}},
	} {
		if _, err := tx.ExecContext(ctx, step.query, step.args...); err != nil {
			return nil, err
		}
	}
	return paths, nil
}

// adoptAgentSkills (5 to 6) adds skill files and staged packages, and moves
// each skill to the Agent Skills format as a new revision: its id becomes a
// name such as csv-group-count, its summary and trigger hints a description,
// and its required tools metadata. Built-in skills then get their new
// content from the next start's seed.
func adoptAgentSkills(ctx context.Context, tx *sql.Tx) error {
	if _, err := tx.ExecContext(ctx, legacySkillPackageTables); err != nil {
		return err
	}
	rows, err := tx.QueryContext(ctx, `SELECT id, markdown, revision, retired FROM skills ORDER BY id`)
	if err != nil {
		return err
	}
	type stored struct {
		id, markdown string
		revision     int64
		retired      bool
	}
	var skills []stored
	if err := scanRows(rows, func(scan func(...any) error) error {
		var s stored
		if err := scan(&s.id, &s.markdown, &s.revision, &s.retired); err != nil {
			return err
		}
		skills = append(skills, s)
		return nil
	}); err != nil {
		return err
	}
	now := kernel.FormatTimestamp(time.Now().UTC())
	taken := map[string]string{}
	for _, s := range skills {
		name, markdown, err := agentSkillOf(s.id, s.markdown)
		if err != nil {
			return fmt.Errorf("skill %s: %w", s.id, err)
		}
		if other, ok := taken[name]; ok {
			return fmt.Errorf("skills %s and %s both become %s", other, s.id, name)
		}
		taken[name] = s.id
		sum := sha256.Sum256([]byte(markdown))
		for _, statement := range []struct {
			query string
			args  []any
		}{
			{`UPDATE skill_revisions SET id = ? WHERE id = ?`, []any{name, s.id}},
			{`UPDATE skills SET id = ?, markdown = ?, revision = ?, updated_at = ? WHERE id = ?`, []any{name, markdown, s.revision + 1, now, s.id}},
			{`INSERT INTO skill_revisions (id, revision, markdown, markdown_sha256, retired, author, run_id, at) VALUES (?, ?, ?, ?, ?, 'release', '', ?)`, []any{name, s.revision + 1, markdown, hex.EncodeToString(sum[:]), s.retired, now}},
		} {
			if _, err := tx.ExecContext(ctx, statement.query, statement.args...); err != nil {
				return err
			}
		}
	}
	return nil
}

// agentSkillOf rewrites a skill of schema version 5 in the Agent Skills
// format and returns its name.
func agentSkillOf(id, markdown string) (string, string, error) {
	front, body, ok := strings.Cut(strings.TrimPrefix(markdown, "---\n"), "\n---\n")
	if !strings.HasPrefix(markdown, "---\n") || !ok {
		return "", "", errors.New("no frontmatter")
	}
	var old struct {
		Summary      string   `yaml:"summary"`
		TriggerHints []string `yaml:"trigger_hints"`
		Requires     struct {
			Tools []string `yaml:"tools"`
		} `yaml:"requires"`
	}
	if err := yaml.Unmarshal([]byte(front), &old); err != nil {
		return "", "", fmt.Errorf("frontmatter: %w", err)
	}
	name := strings.Trim(skillNameRun.ReplaceAllString(strings.ToLower(strings.TrimPrefix(id, "skill.")), "-"), "-")
	description := strings.TrimSpace(old.Summary)
	if len(old.TriggerHints) > 0 {
		description += " Use for: " + strings.Join(old.TriggerHints, "; ") + "."
	}
	if runes := []rune(description); len(runes) > 1024 {
		description = string(runes[:1024])
	}
	meta := struct {
		Name        string            `yaml:"name"`
		Description string            `yaml:"description"`
		Metadata    map[string]string `yaml:"metadata,omitempty"`
	}{Name: name, Description: description}
	if len(old.Requires.Tools) > 0 {
		meta.Metadata = map[string]string{"acorn-requires-tools": strings.Join(old.Requires.Tools, " ")}
	}
	front2, err := yaml.Marshal(meta)
	if err != nil {
		return "", "", err
	}
	return name, "---\n" + string(front2) + "---\n" + strings.TrimLeft(body, "\n"), nil
}

// skillNameRun matches what a skill name cannot hold.
var skillNameRun = regexp.MustCompile(`[^a-z0-9]+`)

// addPersona (6 to 7) adds the persona revisions. The next start writes the
// default persona as the first revision.
func addPersona(ctx context.Context, tx *sql.Tx) error {
	_, err := tx.ExecContext(ctx, legacyPersonaTable)
	return err
}

// extractOwnerSourcesOnly (7 to 8) stops queueing extraction for tool results
// and watch items: the triggers are recreated without the job insert, and the
// extraction still queued for sources the owner did not speak is finished.
func extractOwnerSourcesOnly(ctx context.Context, tx *sql.Tx) error {
	if _, err := tx.ExecContext(ctx, `DROP TRIGGER memory_event_ai; DROP TRIGGER memory_watch_ai;`+legacyMemoryEventTrigger+legacyMemoryWatchTrigger); err != nil {
		return err
	}
	_, err := tx.ExecContext(ctx, `UPDATE memory_jobs SET state='done',completed_at=?,lease_until='',error='source retained with its original attribution'
		WHERE operation='extract' AND state IN ('pending','running','failed') AND object_id IN (SELECT id FROM memory_sources WHERE speaker<>'owner')`, kernel.FormatTimestamp(time.Now()))
	return err
}

// requeueBudgetFailedMemoryJobs (8 to 9) returns memory jobs that retries
// gave up on the daily token budget to the queue: pending, with no attempts
// and available at upgrade time. The stored error wraps the budget message in
// the job's context.
func requeueBudgetFailedMemoryJobs(ctx context.Context, tx *sql.Tx) error {
	_, err := tx.ExecContext(ctx, `UPDATE memory_jobs SET state='pending',attempts=0,available_at=?,lease_until='' WHERE state='failed' AND error LIKE ?`, kernel.FormatTimestamp(time.Now()), "%memory daily token budget exhausted%")
	return err
}

// addThreadFiles (9 to 10) adds the files of conversations.
func addThreadFiles(ctx context.Context, tx *sql.Tx) error {
	_, err := tx.ExecContext(ctx, legacyThreadFilesTable)
	return err
}

// inheritFragmentExclusionsByEpoch (10 to 11) recreates memory_source_link_ai
// so a source derived from a partly excluded parent is excluded whole only
// when its run read that parent before the fragment was excluded.
func inheritFragmentExclusionsByEpoch(ctx context.Context, tx *sql.Tx) error {
	_, err := tx.ExecContext(ctx, `DROP TRIGGER memory_source_link_ai;`+legacyMemorySourceLinkTrigger)
	return err
}

// addRunProcesses (11 to 12) records which process executes each running run.
// Runs left running before it have no process and count as abandoned.
func addRunProcesses(ctx context.Context, tx *sql.Tx) error {
	_, err := tx.ExecContext(ctx, legacyRunProcessesTable)
	return err
}

// addSkillSecrets (12 to 13) adds the values of the secrets skill packages
// declare.
func addSkillSecrets(ctx context.Context, tx *sql.Tx) error {
	_, err := tx.ExecContext(ctx, legacySkillSecretsTable)
	return err
}

// addSkillTriggers (13 to 14) adds the schedules and events of package
// triggers, registering events as memory sources.
func addSkillTriggers(ctx context.Context, tx *sql.Tx) error {
	_, err := tx.ExecContext(ctx, legacySkillTriggerTables+legacyMemoryTriggerEventTrigger)
	return err
}

// addOwner (14 to 15) adds the table that holds what Acorn calls the owner.
func addOwner(ctx context.Context, tx *sql.Tx) error {
	_, err := tx.ExecContext(ctx, legacyOwnerTable)
	return err
}

// addConcernThreads (15 to 16) records the conversation each concern was
// created in: the conversation of its first revision's source, or of that
// source's run. A concern whose conversation is gone is no longer listed.
func addConcernThreads(ctx context.Context, tx *sql.Tx) error {
	columns := "id, title, state, reason, source_id, revision, review_at, created_at, updated_at"
	for _, statement := range []string{
		`CREATE TEMP TABLE memory_concerns_v15 AS SELECT ` + columns + ` FROM memory_concerns`,
		`DROP TABLE memory_concerns`,
		legacyMemoryConcernsTable,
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
		legacyMemoryConcernsTable,
		legacyMemoryConcernRevisionsTable,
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

// addThreadViews (18 to 19) adds the views runs show in conversations.
func addThreadViews(ctx context.Context, tx *sql.Tx) error {
	_, err := tx.ExecContext(ctx, legacyThreadViewsTable)
	return err
}

// addViewActions (19 to 20) adds the buttons and choices the owner sends
// from views.
func addViewActions(ctx context.Context, tx *sql.Tx) error {
	_, err := tx.ExecContext(ctx, legacyThreadViewActionsTable)
	return err
}

// addViewPanels (20 to 21) records the trigger that feeds a view, when its
// content last changed and when the owner pinned it to the now page. The
// table is rebuilt from legacyThreadViewsTable so its stored definition matches a
// new database.
func addViewPanels(ctx context.Context, tx *sql.Tx) error {
	for _, statement := range []string{
		`DROP INDEX IF EXISTS idx_thread_views_session`,
		`ALTER TABLE thread_views RENAME TO thread_views_v20`,
		legacyThreadViewsTable,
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

// addNewsSections (21 to 22) adds news sections, the section and issue flag
// of each watch, and stops registering items of news watches as memory
// sources. The watches table is rebuilt from legacyWatchesTable so its stored
// definition matches a new database.
func addNewsSections(ctx context.Context, tx *sql.Tx) error {
	columns := "id, name, kind, target, selector, mode, interval_seconds, status, session_id, next_check_at, last_checked_at, last_error, failures, snapshot, created_at, updated_at"
	for _, statement := range []string{
		legacyNewsSectionsTable,
		`CREATE TEMP TABLE watches_v21 AS SELECT ` + columns + ` FROM watches`,
		`DROP TABLE watches`,
		legacyWatchesTable,
		`INSERT INTO watches(` + columns + `) SELECT ` + columns + ` FROM watches_v21`,
		`DROP TABLE watches_v21`,
		`CREATE INDEX IF NOT EXISTS idx_watches_due ON watches(status, next_check_at)`,
		`DROP TRIGGER memory_watch_ai`,
		legacyMemoryWatchTrigger,
	} {
		if _, err := tx.ExecContext(ctx, statement); err != nil {
			return err
		}
	}
	return nil
}

// addNewsStories (22 to 23) adds the sorting of news items into stories.
func addNewsStories(ctx context.Context, tx *sql.Tx) error {
	_, err := tx.ExecContext(ctx, legacyNewsStoriesTables)
	return err
}

// addNewsTrials (23 to 24) adds the trial flag of news watches. The watches
// table is rebuilt from legacyWatchesTable so its stored definition matches a new
// database.
func addNewsTrials(ctx context.Context, tx *sql.Tx) error {
	columns := "id, name, kind, target, selector, mode, section, issue, interval_seconds, status, session_id, next_check_at, last_checked_at, last_error, failures, snapshot, created_at, updated_at"
	for _, statement := range []string{
		`CREATE TEMP TABLE watches_v23 AS SELECT ` + columns + ` FROM watches`,
		`DROP TABLE watches`,
		legacyWatchesTable,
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

// addOwnerSettings (24 to 25) adds the table of the settings the owner saved.
func addOwnerSettings(ctx context.Context, tx *sql.Tx) error {
	_, err := tx.ExecContext(ctx, legacyOwnerSettingsTable)
	return err
}

// requeueCanceledWork (25 to 26) puts back the memory jobs and news items
// given up on because Acorn stopped during their model calls, which earlier
// builds counted as failures.
func requeueCanceledWork(ctx context.Context, tx *sql.Tx) error {
	canceled := "%" + context.Canceled.Error() + "%"
	if _, err := tx.ExecContext(ctx, `UPDATE memory_jobs SET state='pending',attempts=0,available_at=?,lease_until='' WHERE state='failed' AND error LIKE ?`, kernel.FormatTimestamp(time.Now()), canceled); err != nil {
		return err
	}
	_, err := tx.ExecContext(ctx, `DELETE FROM news_scores WHERE story_id IS NULL AND error LIKE ?`, canceled)
	return err
}

// keyFeedEntriesAcrossRevisions (26 to 27) gives stored feed items the keys
// feeds that count revisions in an id's fragment (BBC's .../trad#0, #1, …)
// now get: of each entry's stored revisions the newest takes the id without
// the fragment, so the entry does not come back as new. A fragment key whose
// base is already a key of the watch, such as an issue page's entry
// (<page>#1), stays as it is.
func keyFeedEntriesAcrossRevisions(ctx context.Context, tx *sql.Tx) error {
	rows, err := tx.QueryContext(ctx, `SELECT i.id, i.watch_id, i.item_key FROM watch_items i JOIN watches w ON w.id = i.watch_id
		WHERE w.kind = 'rss' AND (i.item_key LIKE 'http://%#%' OR i.item_key LIKE 'https://%#%') ORDER BY i.id`)
	if err != nil {
		return err
	}
	type entry struct {
		watchID int64
		key     string
	}
	newest := map[entry]int64{}
	if err := scanRows(rows, func(scan func(...any) error) error {
		var (
			id, watchID int64
			key         string
		)
		if err := scan(&id, &watchID, &key); err != nil {
			return err
		}
		base, fragment, _ := strings.Cut(key, "#")
		if fragment != "" && strings.Trim(fragment, "0123456789") == "" {
			newest[entry{watchID, base}] = id
		}
		return nil
	}); err != nil {
		return err
	}
	for e, id := range newest {
		if _, err := tx.ExecContext(ctx, `UPDATE watch_items SET item_key = ? WHERE id = ? AND NOT EXISTS (SELECT 1 FROM watch_items WHERE watch_id = ? AND item_key = ?)`, e.key, id, e.watchID, e.key); err != nil {
			return err
		}
	}
	return nil
}

// addMemoryJobFailures (27 to 28) records when each memory job was given up
// on. The table is rebuilt from legacyMemoryJobsTable so its stored definition
// matches a new database; a job given up on earlier takes the retry time its
// last failure set, minutes after the failure.
func addMemoryJobFailures(ctx context.Context, tx *sql.Tx) error {
	columns := "id, operation, object_id, version, processor_version, state, token, epoch, attempts, cursor, lease_until, available_at, error, created_at, completed_at"
	for _, statement := range []string{
		`CREATE TEMP TABLE memory_jobs_v27 AS SELECT ` + columns + ` FROM memory_jobs`,
		`DROP TABLE memory_jobs`,
		legacyMemoryJobsTable,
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

// addBriefingPicks (28 to 29) adds the stories briefings picked and the
// owner's reactions to them.
func addBriefingPicks(ctx context.Context, tx *sql.Tx) error {
	_, err := tx.ExecContext(ctx, legacyBriefingPicksTables)
	return err
}

// addNewsStoryMessages (29 to 30) adds the owner messages sent from stories
// on the briefing card.
func addNewsStoryMessages(ctx context.Context, tx *sql.Tx) error {
	_, err := tx.ExecContext(ctx, legacyNewsStoryMessagesTable)
	return err
}

// addQueuedMessages (30 to 31) adds the owner messages that wait for the run
// of their conversation.
func addQueuedMessages(ctx context.Context, tx *sql.Tx) error {
	_, err := tx.ExecContext(ctx, legacyQueuedMessagesTable)
	return err
}

// addFollowUpsAndGoals (31 to 32) adds the follow-ups that wake the agent on
// workstation events and the goals it continues toward.
func addFollowUpsAndGoals(ctx context.Context, tx *sql.Tx) error {
	for _, statement := range []string{legacyFollowUpsTable, legacyGoalsTable} {
		if _, err := tx.ExecContext(ctx, statement); err != nil {
			return err
		}
	}
	return nil
}

// addGoalEndRuns (32 to 33) records the run in which the agent ended each
// goal, rebuilding the table from legacyGoalsTable.
func addGoalEndRuns(ctx context.Context, tx *sql.Tx) error {
	columns := "id, session_id, source_run_id, objective, max_runs, runs, state, result, announced, created_at, updated_at"
	for _, statement := range []string{
		`CREATE TEMP TABLE goals_v32 AS SELECT ` + columns + ` FROM goals`,
		`DROP TABLE goals`,
		legacyGoalsTable,
		`INSERT INTO goals(` + columns + `) SELECT ` + columns + ` FROM goals_v32`,
		`DROP TABLE goals_v32`,
	} {
		if _, err := tx.ExecContext(ctx, statement); err != nil {
			return err
		}
	}
	return nil
}

// addSubRuns (33 to 34) records the sub-runs runs delegate.
func addSubRuns(ctx context.Context, tx *sql.Tx) error {
	_, err := tx.ExecContext(ctx, legacySubRunsTable)
	return err
}

// addPortrait (34 to 35) adds the portrait and, when the owner has said
// anything, queues its first refresh.
func addPortrait(ctx context.Context, tx *sql.Tx) error {
	if _, err := tx.ExecContext(ctx, legacyPortraitSchema); err != nil {
		return err
	}
	now := kernel.FormatTimestamp(time.Now())
	_, err := tx.ExecContext(ctx, `INSERT OR IGNORE INTO memory_jobs(operation,object_id,version,available_at,created_at)
 SELECT ?,?,'bootstrap',?,? WHERE EXISTS(SELECT 1 FROM memory_sources WHERE speaker='owner' AND kind<>?)`, "portrait", "owner", now, now, core.MemoryRequestSource)
	return err
}

// ownerSourcesFromUserMessages (35 to 36) recreates memory_message_ai so only
// what the owner wrote is an owner source.
func ownerSourcesFromUserMessages(ctx context.Context, tx *sql.Tx) error {
	_, err := tx.ExecContext(ctx, `DROP TRIGGER memory_message_ai;`+legacyMemoryMessageTrigger)
	return err
}

// dropUnreadSnapshotRefs (36 to 37) drops the snapshot references to sources
// a run's model did not read, the portrait's sources among them, and the
// links its replies and tool results took from them. A run reads its own
// thread's sources as history and the others through the recall and run
// sources its snapshot names.
func dropUnreadSnapshotRefs(ctx context.Context, tx *sql.Tx) error {
	if _, err := tx.ExecContext(ctx, `DELETE FROM context_snapshot_refs WHERE rowid IN (
		SELECT r.rowid FROM context_snapshot_refs r JOIN runs u ON u.run_id=r.run_id JOIN memory_sources s ON s.id=r.source_id JOIN context_snapshots c ON c.hash=r.hash
		WHERE s.session_id<>u.session_id AND instr(c.content,'"'||r.source_id||'"')=0)`); err != nil {
		return err
	}
	_, err := tx.ExecContext(ctx, `DELETE FROM memory_source_links WHERE rowid IN (
		SELECT l.rowid FROM memory_source_links l JOIN memory_sources s ON s.id=l.source_id JOIN runs u ON u.run_id=s.run_id
		WHERE s.speaker IN ('assistant','tool') AND NOT EXISTS(SELECT 1 FROM context_snapshot_refs r WHERE r.run_id=s.run_id AND r.source_id=l.parent_id))`)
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
		legacyBriefingPicksTables,
		`INSERT INTO briefing_picks(run_id, briefed_at, unmatched, pieces_at, pushed_at) SELECT run_id, briefed_at, unmatched, briefed_at, briefed_at FROM briefing_picks_v37`,
		`DROP TABLE briefing_picks_v37`,
		`CREATE TEMP TABLE news_story_messages_v37 AS SELECT ` + messages + ` FROM news_story_messages`,
		`DROP TABLE news_story_messages`,
		legacyNewsStoryMessagesTable,
		`INSERT INTO news_story_messages(` + messages + `) SELECT ` + messages + ` FROM news_story_messages_v37`,
		`DROP TABLE news_story_messages_v37`,
	} {
		if _, err := tx.ExecContext(ctx, statement); err != nil {
			return err
		}
	}
	return nil
}

// dropPhoneNotifications (38 to 39) removes the notifications the owner's
// phone forwarded, along with their index.
func dropPhoneNotifications(ctx context.Context, tx *sql.Tx) error {
	_, err := tx.ExecContext(ctx, `DROP TABLE phone_notifications`)
	return err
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
		legacyMemoryConcernsTable,
		legacyMemoryConcernRevisionsTable,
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

// addOwnerMessageSends (40 to 41) adds the client ids of owner messages.
func addOwnerMessageSends(ctx context.Context, tx *sql.Tx) error {
	_, err := tx.ExecContext(ctx, legacyOwnerMessageSendsTable)
	return err
}

// dropRemoteClientTables (41 to 42) removes the paired devices, their
// pairing codes and push installations; no remote client reaches Acorn.
func dropRemoteClientTables(ctx context.Context, tx *sql.Tx) error {
	for _, table := range []string{"push_installations", "pairing_codes", "devices"} {
		if _, err := tx.ExecContext(ctx, `DROP TABLE `+table); err != nil {
			return fmt.Errorf("drop %s: %w", table, err)
		}
	}
	return nil
}

// versionModules (42 to 43) is the last version of the single schema: from
// here the kernel and oak modules version themselves, both starting at 1. The
// two kernel triggers that queued and finished extraction jobs now write only
// kernel tables; oak triggers on memory_sources and memory_exclusions do the
// rest.
func versionModules(ctx context.Context, tx *sql.Tx) error {
	_, err := tx.ExecContext(ctx, `DROP TRIGGER memory_message_ai; DROP TRIGGER memory_source_link_ai;`+legacyKernelMessageTrigger+legacyKernelSourceLinkTrigger+legacyOakTriggers+`
CREATE TABLE IF NOT EXISTS schema_modules (module TEXT PRIMARY KEY, version INTEGER NOT NULL);
INSERT INTO schema_modules(module,version) VALUES('kernel',1),('oak',1);`)
	return err
}
