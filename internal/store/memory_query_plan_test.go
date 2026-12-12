package store

import (
	"strings"
	"testing"
)

func TestMemoryEntityNeighborsUseEntityIndex(t *testing.T) {
	s := openTestStore(t)
	rows, err := s.db.Query(`EXPLAIN QUERY PLAN SELECT b.record_id FROM memory_mentions a JOIN memory_mentions b ON a.entity_id=b.entity_id WHERE a.record_id=?`, "record")
	if err != nil {
		t.Fatal(err)
	}
	var plans []string
	if err := scanRows(rows, func(scan func(...any) error) error {
		var id, parent, unused int
		var detail string
		if err := scan(&id, &parent, &unused, &detail); err != nil {
			return err
		}
		plans = append(plans, detail)
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(strings.Join(plans, "\n"), "SEARCH b USING COVERING INDEX idx_memory_mentions_entity") {
		t.Fatalf("entity expansion must seek the shared entity: %v", plans)
	}
}
