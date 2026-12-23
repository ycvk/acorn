package store

import (
	"database/sql"
	"testing"
	"time"
)

func TestReadPoolRejectsWrites(t *testing.T) {
	s := openTestStore(t)
	if _, err := s.read.Exec(`INSERT INTO sessions(session_id, created_at, updated_at) VALUES('s', 'now', 'now')`); err == nil {
		t.Fatal("read pool accepted a write")
	}
}

// A transaction that reads before it writes is safe from a write another
// process makes in between: that one waits for it.
func TestATransactionKeepsOtherProcessesFromWriting(t *testing.T) {
	ctx := t.Context()
	dir := t.TempDir()
	var stores [2]*Store
	for i := range stores {
		s, err := Open(dir)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = s.Close() })
		stores[i] = s
	}
	other := make(chan error, 1)
	err := stores[0].Transaction(ctx, func(tx *sql.Tx) error {
		var n int
		if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM sessions`).Scan(&n); err != nil {
			return err
		}
		go func() {
			_, err := stores[1].CreateSession(ctx, "thread_other", "other")
			other <- err
		}()
		select {
		case err := <-other:
			t.Errorf("the other process wrote during the transaction: %v", err)
			other <- err
		case <-time.After(200 * time.Millisecond):
		}
		_, err := tx.ExecContext(ctx, `INSERT INTO sessions(session_id, created_at, updated_at) VALUES('thread_own', 'now', 'now')`)
		return err
	})
	if err != nil {
		t.Fatalf("write after a read: %v", err)
	}
	if err := <-other; err != nil {
		t.Fatalf("the other process: %v", err)
	}
}
