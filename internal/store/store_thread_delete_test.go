package store

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/ycvk/acorn/internal/core"
)

func countRows(t *testing.T, s *Store, query string, args ...any) int {
	t.Helper()
	var n int
	if err := s.db.QueryRow(query, args...).Scan(&n); err != nil {
		t.Fatalf("%s: %v", query, err)
	}
	return n
}

func TestDeleteThreadRefusesARunningRun(t *testing.T) {
	s := openTestStore(t)
	ctx := context.Background()
	if _, err := s.CreateSession(ctx, "session_busy", ""); err != nil {
		t.Fatal(err)
	}
	if err := s.CreateRun(ctx, core.RunCreateParams{RunID: "run_busy", SessionID: "session_busy", TurnIndex: 1, Input: "working"}); err != nil {
		t.Fatal(err)
	}
	if err := s.DeleteThread(ctx, "session_busy"); !errors.Is(err, core.ErrThreadBusy) {
		t.Fatalf("err = %v", err)
	}
	if got := countRows(t, s, `SELECT COUNT(*) FROM runs WHERE run_id = 'run_busy'`); got != 1 {
		t.Fatalf("busy thread lost its run")
	}
}

// A version 4 database still holding a thread deleted the old way upgrades:
// the migration finishes the deletion with the tables version 4 has.
func TestUpgradeFromVersion4FinishesThreadsDeletedEarlier(t *testing.T) {
	dir := t.TempDir()
	raw := openRaw(t, dir)
	seed := `INSERT INTO memory_state(id,epoch) VALUES(1,0);
INSERT INTO runs(run_id,session_id,turn_index,status,input_text,created_at,finished_at) VALUES('run_gone','session_gone',1,'succeeded','hi','2026-09-01T10:00:00Z','2026-09-01T10:00:05Z');
INSERT INTO events(run_id,kind,payload_json,created_at) VALUES('run_gone','run.completed','{}','2026-09-01T10:00:05Z');
INSERT INTO memory_sources(id,kind,object_id,version,speaker,session_id,run_id,body,recorded_at) VALUES('message:1','message','1','1','owner','session_gone','run_gone','hi','2026-09-01T10:00:00Z');
PRAGMA user_version = 4;`
	if _, err := raw.Exec(readLayout(t, 4) + seed); err != nil {
		t.Fatalf("build v4: %v", err)
	}
	if err := raw.Close(); err != nil {
		t.Fatal(err)
	}
	s, err := Open(dir)
	if err != nil {
		t.Fatalf("open v4: %v", err)
	}
	t.Cleanup(func() { _ = s.Close() })
	for query, want := range map[string]int{
		`SELECT COUNT(*) FROM runs WHERE run_id = 'run_gone'`:                                 0,
		`SELECT COUNT(*) FROM events WHERE run_id = 'run_gone'`:                               0,
		`SELECT COUNT(*) FROM memory_exclusions WHERE source_id = 'message:1' AND quote = ''`: 1,
	} {
		if got := countRows(t, s, query); got != want {
			t.Errorf("%s = %d, want %d", query, got, want)
		}
	}
}

// Threads deleted before deletion forgot them are finished by the upgrade to
// version 5.
func TestUpgradeForgetsThreadsDeletedEarlier(t *testing.T) {
	s := openTestStore(t)
	ctx := context.Background()
	seedThread(t, s, "session_gone", "run_gone", "shared")
	seedThread(t, s, "session_kept", "run_kept", "shared")
	sources, err := s.ThreadMemorySourceIDs(ctx, "session_gone")
	if err != nil {
		t.Fatal(err)
	}
	// What deleting a thread used to do.
	if _, err := s.db.Exec(`DELETE FROM artifacts WHERE run_id = 'run_gone'`); err != nil {
		t.Fatal(err)
	}
	for _, statement := range []string{`DELETE FROM session_messages WHERE session_id = 'session_gone'`, `DELETE FROM sessions WHERE session_id = 'session_gone'`} {
		if _, err := s.db.Exec(statement); err != nil {
			t.Fatal(err)
		}
	}

	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.forgetDeletedThreads(ctx, tx); err != nil {
		_ = tx.Rollback()
		t.Fatal(err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	for query, want := range map[string]int{
		`SELECT COUNT(*) FROM runs WHERE run_id = 'run_gone'`:                                                 0,
		`SELECT COUNT(*) FROM events WHERE run_id = 'run_gone'`:                                               0,
		`SELECT COUNT(*) FROM pending_actions WHERE run_id = 'run_gone'`:                                      0,
		`SELECT COUNT(*) FROM notifications WHERE thread_id = 'session_gone'`:                                 0,
		`SELECT COUNT(*) FROM runs WHERE run_id = 'run_kept'`:                                                 1,
		`SELECT COUNT(*) FROM memory_sources WHERE id = 'request:deleted-session_gone' AND speaker = 'owner'`: 1,
	} {
		if got := countRows(t, s, query); got != want {
			t.Errorf("%s = %d, want %d", query, got, want)
		}
	}
	for _, id := range sources {
		if got := countRows(t, s, `SELECT COUNT(*) FROM memory_exclusions WHERE source_id = ? AND quote = ''`, id); got != 1 {
			t.Errorf("source %s is not excluded", id)
		}
	}
	kept, err := s.ThreadMemorySourceIDs(ctx, "session_kept")
	if err != nil {
		t.Fatal(err)
	}
	for _, id := range kept {
		if _, err := s.LoadMemorySource(ctx, id); err != nil {
			t.Errorf("kept source %s: %v", id, err)
		}
	}
}

// seedThread gives a thread what its run leaves behind: messages, a tool
// result, context snapshots, a pending action, a checkpoint, an artifact and a
// notification.
func seedThread(t *testing.T, s *Store, sessionID, runID, shared string) core.ArtifactRecord {
	t.Helper()
	ctx := context.Background()
	if _, err := s.CreateSession(ctx, sessionID, "orders"); err != nil {
		t.Fatal(err)
	}
	if err := s.CreateRun(ctx, core.RunCreateParams{RunID: runID, SessionID: sessionID, TurnIndex: 1, Input: "查一下订单 " + runID}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.AppendSessionMessage(ctx, sessionID, 1, "user", "查一下订单 "+runID, runID); err != nil {
		t.Fatal(err)
	}
	if _, err := s.AppendSessionMessage(ctx, sessionID, 1, "assistant", "订单已发货", runID); err != nil {
		t.Fatal(err)
	}
	if _, err := s.AppendEvent(ctx, runID, "tool.call.succeeded", map[string]any{"tool_name": "shell", "output": "shipped"}); err != nil {
		t.Fatal(err)
	}
	for _, hash := range []string{"own-" + runID, shared} {
		if err := s.SaveContextSnapshot(ctx, hash, "context of "+runID); err != nil {
			t.Fatal(err)
		}
		if _, err := s.AppendEvent(ctx, runID, "presence.snapshot", map[string]any{"hash": hash}); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := s.CreatePendingAction(ctx, core.PendingActionInput{ActionID: "action_" + runID, RunID: runID, Kind: core.PendingActionKindToolApproval, Subject: "Approve shell", PayloadJSON: "{}"}); err != nil {
		t.Fatal(err)
	}
	if err := s.SaveCheckpoint(ctx, runID, []byte("checkpoint")); err != nil {
		t.Fatal(err)
	}
	artifact, err := s.WriteArtifact(ctx, core.ArtifactWriteRequest{ArtifactID: "artifact_" + runID, RunID: runID, SessionID: sessionID, Kind: string(ArtifactKindLog), Title: "stdout", MIMEType: "text/plain", Content: []byte("shipped"), CreatedAt: time.Now()})
	if err != nil {
		t.Fatal(err)
	}
	now := FormatTimestamp(time.Now())
	if _, err := s.db.ExecContext(ctx, `INSERT INTO notifications(title, body, thread_id, run_id, status, send_after, created_at) VALUES('订单', '已发货', ?, ?, 'queued', ?, ?)`, sessionID, runID, now, now); err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.FinishRun(ctx, core.RunEnd{RunID: runID, Status: core.RunStatusSucceeded, Output: "订单已发货", Error: "", Event: "run.completed"}); err != nil {
		t.Fatal(err)
	}
	return artifact
}
