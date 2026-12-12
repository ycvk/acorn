// Package store keeps the personal agent's tables beside the kernel's, on the
// kernel store's write connection and read pool.
package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/ycvk/acorn/internal/oak/domain"
	kernel "github.com/ycvk/acorn/internal/store"
)

var (
	_ domain.MemoryStore     = (*Store)(nil)
	_ domain.CommitmentStore = (*Store)(nil)
	_ domain.ActivityStore   = (*Store)(nil)
	_ domain.PersonaStore    = (*Store)(nil)
)

// Store is the kernel store with the personal agent's tables.
type Store struct {
	*kernel.Store
	db   *sql.DB
	read *sql.DB
}

type OpenOptions struct {
	Exclusive bool
}

// Open opens the kernel store with the extension that keeps the agent's
// tables in step with it: thread deletion, source exclusion and the sources
// of the agent's notes and watch items. A database from before schema
// modules is upgraded to version 43 first. The oak module is then laid out
// or upgraded, and its triggers on kernel tables recreated if a kernel
// upgrade dropped them.
func Open(dir string, options ...OpenOptions) (_ *Store, err error) {
	if len(options) > 1 {
		return nil, fmt.Errorf("store.Open accepts one options value")
	}
	var exclusive bool
	if len(options) == 1 {
		exclusive = options[0].Exclusive
	}
	k, err := kernel.Open(dir, kernel.OpenOptions{
		Exclusive: exclusive,
		Extension: kernel.Extension{
			PurgeThread:     purgeThread,
			SourcesExcluded: excludeDerived,
			ReadSource:      readSource,
		},
		UpgradeLegacy: upgradeLegacy,
	})
	if err != nil {
		return nil, err
	}
	defer func() {
		if err != nil {
			err = errors.Join(err, k.Close())
		}
	}()
	ctx := context.Background()
	if err := k.OpenModule(ctx, Schema); err != nil {
		return nil, err
	}
	if _, err := k.Writer().ExecContext(ctx, kernelTableTriggers); err != nil {
		return nil, fmt.Errorf("create oak triggers on kernel tables: %w", err)
	}
	return &Store{Store: k, db: k.Writer(), read: k.Reader()}, nil
}

// purgeThread deletes what a deleted thread and its runs left in the agent's
// tables: notifications, briefing picks, the messages sent from briefing
// stories, follow-ups, goals, views and what made it a coding thread.
func purgeThread(ctx context.Context, tx *sql.Tx, threadID string, runIDs []string) error {
	runs, err := json.Marshal(append([]string{}, runIDs...))
	if err != nil {
		return err
	}
	for _, step := range []struct {
		query string
		args  []any
	}{
		{`DELETE FROM notifications WHERE thread_id = ? OR run_id IN (SELECT value FROM json_each(?))`, []any{threadID, string(runs)}},
		{`DELETE FROM briefing_picks WHERE run_id IN (SELECT value FROM json_each(?))`, []any{string(runs)}},
		{`DELETE FROM news_story_messages WHERE session_id = ?`, []any{threadID}},
		{`DELETE FROM follow_ups WHERE session_id = ?`, []any{threadID}},
		{`DELETE FROM goals WHERE session_id = ?`, []any{threadID}},
		{`DELETE FROM thread_view_actions WHERE session_id = ?`, []any{threadID}},
		{`DELETE FROM thread_views WHERE session_id = ?`, []any{threadID}},
		{`DELETE FROM coding_threads WHERE thread_id = ?`, []any{threadID}},
	} {
		if _, err := tx.ExecContext(ctx, step.query, step.args...); err != nil {
			return err
		}
	}
	return nil
}
