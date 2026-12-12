package store

import (
	"testing"
)

func TestReadPoolRejectsWrites(t *testing.T) {
	s := openTestStore(t)
	if _, err := s.read.Exec(`INSERT INTO memory_entities(name) VALUES('owner')`); err == nil {
		t.Fatal("read pool accepted a write")
	}
}
