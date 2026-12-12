package store

import (
	"testing"
)

func TestReadPoolRejectsWrites(t *testing.T) {
	s := openTestStore(t)
	if _, err := s.read.Exec(`INSERT INTO sessions(session_id, created_at, updated_at) VALUES('s', 'now', 'now')`); err == nil {
		t.Fatal("read pool accepted a write")
	}
}
