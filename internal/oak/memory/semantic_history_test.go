package memory

import (
	"context"
	"encoding/json"
	"fmt"
	"testing"
	"time"

	"github.com/ycvk/acorn/internal/core"
	"github.com/ycvk/acorn/internal/oak/domain"
	"github.com/ycvk/acorn/internal/oak/store"
)

func semanticFixtureFact(t *testing.T, db *store.Store, id, content string, now time.Time) domain.MemoryRecord {
	t.Helper()
	source, err := db.RegisterMemorySource(context.Background(), core.MemorySource{ID: id, Kind: "standalone", ObjectID: id, Version: "1", Speaker: "owner", Body: content, RecordedAt: now})
	if err != nil {
		t.Fatal(err)
	}
	records, err := db.CommitMemory(context.Background(), domain.MemoryMutation{Now: now, Changes: []domain.MemoryChange{{Draft: domain.MemoryDraft{Kind: "fact", Content: content, Evidence: []domain.MemoryEvidence{{SourceID: source.ID, Quote: content}}}, Reason: "owner evidence"}}})
	if err != nil {
		t.Fatal(err)
	}
	return records[0]
}

func semanticFixtureVector(t *testing.T, db *store.Store, record domain.MemoryRecord, values []float32, now time.Time) {
	t.Helper()
	job, err := db.ClaimMemoryJob(context.Background(), now, time.Minute, "embed")
	if err != nil || job == nil || job.ObjectID != record.ID || job.Version != fmt.Sprint(record.Revision) {
		t.Fatalf("embedding job=%+v err=%v", job, err)
	}
	if err := db.SaveMemoryVectors(context.Background(), *job, []domain.MemoryVector{{ID: record.ID, Revision: record.Revision, Generation: 1, Values: values}}, now); err != nil {
		t.Fatal(err)
	}
}

func TestConsolidationFindsRelatedEvidenceWithoutSharedWordsOrEntities(t *testing.T) {
	model := &protocolModel{}
	e, db := testEngine(t, model, 0)
	now := time.Now()
	a := semanticFixtureFact(t, db, "first", "先实际体验小工具", now)
	b := semanticFixtureFact(t, db, "second", "Use a prototype before planning", now)
	semanticFixtureVector(t, db, a, []float32{1, 0}, now)
	semanticFixtureVector(t, db, b, []float32{1, 0}, now)
	job, err := db.ClaimMemoryJob(context.Background(), now, time.Minute, "consolidate")
	if err != nil || job == nil || job.ObjectID != a.ID {
		t.Fatalf("consolidation job=%+v err=%v", job, err)
	}
	// b was consolidated earlier, so only the semantic route can bring it in.
	done, err := db.ClaimMemoryJob(context.Background(), now, time.Minute, "consolidate")
	if err != nil || done == nil || done.ObjectID != b.ID {
		t.Fatalf("second consolidation job=%+v err=%v", done, err)
	}
	if err := db.FinishMemoryJob(context.Background(), *done, "fixture setup", now); err != nil {
		t.Fatal(err)
	}
	if err := e.consolidate(context.Background(), *job); err != nil {
		t.Fatal(err)
	}
	var in consolidationInput
	if model.calls != 1 || json.Unmarshal([]byte(model.seen[0]), &in) != nil || len(in.Changed) != 1 || len(in.Related) == 0 || in.Related[0].ID != b.ID {
		t.Fatalf("semantic evidence did not reach consolidation: %v", model.seen)
	}
}

func TestSemanticHistoryUsesTheVectorOfTheKnownRevision(t *testing.T) {
	for _, tc := range []struct {
		name         string
		old, current []float32
		want         int
	}{
		{"past meaning remains searchable", []float32{1, 0}, []float32{0, 1}, 1},
		{"future meaning cannot rank old evidence", []float32{0, 1}, []float32{1, 0}, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e, db := testEngine(t, &protocolModel{}, 0)
			now := time.Now().Add(-time.Hour)
			r := semanticFixtureFact(t, db, "first", "清晨读书", now)
			semanticFixtureVector(t, db, r, tc.old, now)
			newSource, err := db.RegisterMemorySource(context.Background(), core.MemorySource{ID: "second", Kind: "standalone", ObjectID: "second", Version: "1", Speaker: "owner", Body: "傍晚游泳", RecordedAt: now.Add(time.Minute)})
			if err != nil {
				t.Fatal(err)
			}
			revised, err := db.CommitMemory(context.Background(), domain.MemoryMutation{Now: now.Add(time.Minute), Changes: []domain.MemoryChange{{ExpectedRevision: 1, Draft: domain.MemoryDraft{ID: r.ID, Kind: "fact", Content: newSource.Content, Evidence: []domain.MemoryEvidence{{SourceID: newSource.ID, Quote: newSource.Content}}}, Reason: "updated understanding"}}})
			if err != nil {
				t.Fatal(err)
			}
			semanticFixtureVector(t, db, revised[0], tc.current, now.Add(time.Minute))
			got, err := e.semanticCandidates(context.Background(), domain.MemoryQuery{Query: "semantic only", Mode: "history", KnownAt: now.Add(30 * time.Second)}, e.cfg.Index)
			if err != nil || len(got) != tc.want {
				t.Fatalf("historical semantic candidates=%+v err=%v want=%d", got, err, tc.want)
			}
			if len(got) > 0 && got[0].Revision != 1 {
				t.Fatalf("future revision returned: %+v", got)
			}
		})
	}
}
