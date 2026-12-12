package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/ycvk/acorn/internal/core"
	"github.com/ycvk/acorn/internal/oak/domain"
	kernel "github.com/ycvk/acorn/internal/store"
)

// ForgetMemory resolves the requested fact records to the fragments their
// evidence quotes and excludes them with the requested sources through the
// kernel, which calls excludeDerived in the same transaction.
func (s *Store) ForgetMemory(ctx context.Context, request domain.MemoryForget) (core.MemoryForgotten, error) {
	var forgotten core.MemoryForgotten
	if err := s.Transaction(ctx, func(tx *sql.Tx) error {
		var fragments []core.MemoryExcludedFragment
		for _, id := range request.RecordIDs {
			r, err := loadMemoryRecord(ctx, tx, id)
			if err != nil {
				return err
			}
			if r.Kind == "fact" {
				for _, e := range r.Evidence {
					fragments = append(fragments, core.MemoryExcludedFragment{SourceID: e.SourceID, Quote: e.Quote})
				}
			}
		}
		var err error
		forgotten, err = s.ExcludeSources(ctx, tx, kernel.SourceExclusion{
			RequestSourceID: request.RequestSourceID,
			Reason:          request.Reason,
			Now:             request.Now,
			SourceIDs:       request.SourceIDs,
			Fragments:       fragments,
			RecordIDs:       request.RecordIDs,
		})
		if err != nil {
			return err
		}
		// The portrait is forgotten here: upgrades exclude sources on tables
		// older than the portrait.
		epoch, err := kernel.Epoch(ctx, tx)
		if err != nil {
			return err
		}
		return forgetPortrait(ctx, tx, epoch, request.Now)
	}); err != nil {
		return core.MemoryForgotten{}, err
	}
	exclusion, err := s.MemoryExclusions(ctx)
	if err != nil {
		return core.MemoryForgotten{}, err
	}
	forgotten.Exclusion = exclusion
	return forgotten, nil
}

// excludeDerived removes what memory derived from an exclusion's sources and
// records, and reports the records this exclusion excluded.
func excludeDerived(ctx context.Context, tx *sql.Tx, excluded kernel.Excluded) ([]string, error) {
	request := excluded.Request
	// A record whose current revision cites an excluded source keeps the rest
	// of its evidence when that rest still supports it; otherwise the whole
	// record goes.
	rows, err := tx.QueryContext(ctx, `SELECT DISTINCT e.record_id FROM memory_revision_evidence e JOIN memory_records cur ON cur.id=e.record_id AND cur.revision=e.revision JOIN memory_exclusions x ON e.source_id=x.source_id
	 WHERE cur.excluded=0 AND (x.quote='' OR instr(e.quote,x.quote)>0 OR instr(x.quote,e.quote)>0)`)
	if err != nil {
		return nil, err
	}
	cited, err := stringRows(rows)
	if err != nil {
		return nil, err
	}
	wholly := append([]string{}, request.RecordIDs...)
	retained := map[string][]domain.MemoryEvidence{}
	for _, id := range cited {
		if slices.Contains(request.RecordIDs, id) {
			continue
		}
		kept, err := retainedMemoryEvidence(ctx, tx, id)
		if err != nil {
			return nil, err
		}
		if slices.ContainsFunc(kept, func(e domain.MemoryEvidence) bool { return e.Relation == "supports" }) {
			retained[id] = kept
		} else {
			wholly = append(wholly, id)
		}
	}
	// Exclusion cascades along derives_from only from wholly excluded records;
	// an insight loses its last unexcluded parent only this way.
	targetsJSON, err := json.Marshal(wholly)
	if err != nil {
		return nil, err
	}
	rows, err = tx.QueryContext(ctx, `WITH RECURSIVE affected(id) AS(SELECT value FROM json_each(?) UNION SELECT l.from_id FROM memory_links l JOIN affected a ON l.to_id=a.id WHERE l.relation='derives_from') SELECT id FROM affected`, string(targetsJSON))
	if err != nil {
		return nil, err
	}
	recordIDs, err := stringRows(rows)
	if err != nil {
		return nil, err
	}
	recordIDs = kernel.UniqueStrings(recordIDs)
	// The cascade can reach records an earlier request excluded; this request
	// reports only the records it excludes.
	var forgotten []string
	for _, id := range recordIDs {
		res, err := tx.ExecContext(ctx, `UPDATE memory_records SET excluded=1 WHERE id=? AND excluded=0`, id)
		if err != nil {
			return nil, err
		}
		changed, err := res.RowsAffected()
		if err != nil {
			return nil, err
		}
		if changed > 0 {
			forgotten = append(forgotten, id)
		}
		if _, err := tx.ExecContext(ctx, `DELETE FROM memory_embeddings WHERE record_id=?`, id); err != nil {
			return nil, err
		}
		if _, err := tx.ExecContext(ctx, `UPDATE memory_jobs SET state='done',completed_at=?,error='owner excluded memory',lease_until='' WHERE object_id=?`, kernel.FormatTimestamp(request.Now), id); err != nil {
			return nil, err
		}
	}
	if err := stripExcludedEvidence(ctx, tx, retained, request.Now); err != nil {
		return nil, err
	}
	// A current revision may have replaced its evidence. Remove embeddings
	// of excluded historical evidence even when that current record survives.
	if _, err := tx.ExecContext(ctx, `DELETE FROM memory_embeddings AS e WHERE EXISTS(SELECT 1 FROM memory_revisions v WHERE v.record_id=e.record_id AND v.revision=e.revision AND NOT (`+memoryRevisionVisibility+`))`); err != nil {
		return nil, err
	}
	// When source evidence is forgotten, surviving parents can support a new
	// understanding after review. Withdrawing only an inference preserves its
	// parents without scheduling that same inference again.
	if len(request.SourceIDs)+len(request.Fragments) > 0 {
		removed, err := json.Marshal(recordIDs)
		if err != nil {
			return nil, err
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO memory_jobs(operation,object_id,version,available_at,created_at)
    SELECT DISTINCT 'consolidate',r.id,CAST(r.revision AS TEXT),?,? FROM memory_links l JOIN memory_records r ON r.id=l.to_id
    WHERE l.relation='derives_from' AND l.from_id IN(SELECT value FROM json_each(?)) AND r.excluded=0 AND r.state IN ('current','disputed')
    ON CONFLICT(operation,object_id,version,processor_version) DO UPDATE SET state='pending',token=memory_jobs.token+1,attempts=0,cursor=0,lease_until='',error='',completed_at='',available_at=excluded.available_at`, kernel.FormatTimestamp(request.Now), kernel.FormatTimestamp(request.Now), string(removed)); err != nil {
			return nil, err
		}
	}
	if _, err := tx.ExecContext(ctx, `UPDATE memory_jobs SET state='done',completed_at=?,error='owner excluded source',lease_until='' WHERE object_id IN(SELECT source_id FROM memory_exclusions WHERE quote='')`, kernel.FormatTimestamp(request.Now)); err != nil {
		return nil, err
	}
	return forgotten, nil
}

// retainedMemoryEvidence is the evidence of record id's current revision whose
// source is not excluded, under the fragment rule memoryRevisionVisibility
// applies.
func retainedMemoryEvidence(ctx context.Context, q kernel.Querier, id string) ([]domain.MemoryEvidence, error) {
	rows, err := q.QueryContext(ctx, `SELECT e.source_id,e.quote,e.relation FROM memory_revision_evidence e JOIN memory_records r ON r.id=e.record_id AND r.revision=e.revision
	 WHERE e.record_id=? AND NOT EXISTS(SELECT 1 FROM memory_exclusions x WHERE x.source_id=e.source_id AND (x.quote='' OR instr(e.quote,x.quote)>0 OR instr(x.quote,e.quote)>0)) ORDER BY e.rowid`, id)
	if err != nil {
		return nil, err
	}
	kept := []domain.MemoryEvidence{}
	err = scanRows(rows, func(scan func(...any) error) error {
		var e domain.MemoryEvidence
		if err := scan(&e.SourceID, &e.Quote, &e.Relation); err != nil {
			return err
		}
		kept = append(kept, e)
		return nil
	})
	return kept, err
}

// stripExcludedEvidence writes a new revision for each surviving record with
// its excluded evidence removed, and marks the insights derived from them for
// review. A parent is rewritten before its children, so a child's root sources
// come from the parent's new revision.
func stripExcludedEvidence(ctx context.Context, q kernel.Querier, retained map[string][]domain.MemoryEvidence, now time.Time) error {
	if len(retained) == 0 {
		return nil
	}
	seeds, err := json.Marshal(slices.Sorted(maps.Keys(retained)))
	if err != nil {
		return err
	}
	rows, err := q.QueryContext(ctx, `WITH RECURSIVE derived(id) AS(SELECT value FROM json_each(?) UNION SELECT l.from_id FROM memory_links l JOIN derived d ON l.to_id=d.id WHERE l.relation='derives_from')
	 SELECT d.id FROM derived d JOIN memory_records r ON r.id=d.id WHERE r.excluded=0`, string(seeds))
	if err != nil {
		return err
	}
	ids, err := stringRows(rows)
	if err != nil {
		return err
	}
	ordered, err := memoryDerivationOrder(ctx, q, kernel.UniqueStrings(ids))
	if err != nil {
		return err
	}
	for _, id := range ordered {
		r, err := loadMemoryRecord(ctx, q, id)
		if err != nil {
			return err
		}
		reason := "supporting evidence excluded"
		if kept, ok := retained[id]; ok {
			dropped := slices.DeleteFunc(slices.Clone(r.Evidence), func(e domain.MemoryEvidence) bool { return slices.Contains(kept, e) })
			r.Entities = retainedMemoryEntities(r, kept, dropped)
			r.Aliases = retainedMemoryAliases(r.Aliases, kept)
			r.Evidence = kept
			reason = "evidence excluded by owner"
		}
		derived := slices.ContainsFunc(r.Parents, func(parent string) bool { return slices.Contains(ordered, parent) })
		if derived {
			r.NeedsReview = true
		}
		if r.SourceIDs, err = memoryRecordSources(ctx, q, r); err != nil {
			return err
		}
		r.Revision++
		r.UpdatedAt = now
		if err := persistMemoryRecord(ctx, q, r, reason); err != nil {
			return err
		}
		if err := replaceMemoryMentions(ctx, q, r); err != nil {
			return err
		}
		if derived {
			if err := enqueueMemoryJob(ctx, q, "consolidate", r.ID, fmt.Sprint(r.Revision), now); err != nil {
				return err
			}
		}
	}
	return nil
}

// memoryDerivationOrder sorts ids so every record follows the records it
// derives from within the set.
func memoryDerivationOrder(ctx context.Context, q kernel.Querier, ids []string) ([]string, error) {
	data, err := json.Marshal(ids)
	if err != nil {
		return nil, err
	}
	rows, err := q.QueryContext(ctx, `SELECT l.from_id,l.to_id FROM memory_links l WHERE l.relation='derives_from' AND l.from_id IN(SELECT value FROM json_each(?)) AND l.to_id IN(SELECT value FROM json_each(?))`, string(data), string(data))
	if err != nil {
		return nil, err
	}
	parents := map[string][]string{}
	if err := scanRows(rows, func(scan func(...any) error) error {
		var from, to string
		if err := scan(&from, &to); err != nil {
			return err
		}
		parents[from] = append(parents[from], to)
		return nil
	}); err != nil {
		return nil, err
	}
	ordered := make([]string, 0, len(ids))
	for remaining := ids; len(remaining) > 0; {
		var next []string
		for _, id := range remaining {
			if slices.ContainsFunc(parents[id], func(parent string) bool { return !slices.Contains(ordered, parent) }) {
				next = append(next, id)
				continue
			}
			ordered = append(ordered, id)
		}
		if len(next) == len(remaining) {
			return nil, fmt.Errorf("memory derivation cycle among %v", next)
		}
		remaining = next
	}
	return ordered, nil
}

// retainedMemoryEntities drops the entities that only the dropped evidence
// names; the content or the kept evidence vouches for the rest.
func retainedMemoryEntities(r domain.MemoryRecord, kept, dropped []domain.MemoryEvidence) []string {
	named := func(entity string, evidence []domain.MemoryEvidence) bool {
		return slices.ContainsFunc(evidence, func(e domain.MemoryEvidence) bool { return strings.Contains(e.Quote, entity) })
	}
	return slices.DeleteFunc(slices.Clone(r.Entities), func(entity string) bool {
		return named(entity, dropped) && !named(entity, kept) && !strings.Contains(r.Content, entity)
	})
}

// retainedMemoryAliases keeps the aliases the kept evidence still quotes, the
// same support validateMemoryAliases demands on write.
func retainedMemoryAliases(aliases []domain.MemoryEntityAlias, kept []domain.MemoryEvidence) []domain.MemoryEntityAlias {
	return slices.DeleteFunc(slices.Clone(aliases), func(a domain.MemoryEntityAlias) bool {
		return !slices.ContainsFunc(kept, func(e domain.MemoryEvidence) bool {
			return e.SourceID == a.SourceID && e.Relation == "supports" && strings.Contains(e.Quote, a.Quote)
		})
	})
}

// memoryRecordSources resolves a record's root sources: its evidence sources
// and the current root sources of its parents.
func memoryRecordSources(ctx context.Context, q kernel.Querier, r domain.MemoryRecord) ([]string, error) {
	var ids []string
	for _, e := range r.Evidence {
		ids = append(ids, e.SourceID)
	}
	for _, parentID := range r.Parents {
		parent, err := loadMemoryRecord(ctx, q, parentID)
		if err != nil {
			return nil, err
		}
		ids = append(ids, parent.SourceIDs...)
	}
	return kernel.UniqueStrings(ids), nil
}

// MemoryExclusions adds to the kernel's exclusion the excluded records and the
// runs that read one, with their sub-runs. Recall never returns an excluded
// record, so every reference to one was taken before its exclusion.
func (s *Store) MemoryExclusions(ctx context.Context) (core.MemoryExclusion, error) {
	out, err := s.Store.MemoryExclusions(ctx)
	if err != nil {
		return out, err
	}
	rows, err := s.read.QueryContext(ctx, `SELECT id FROM memory_records WHERE excluded=1`)
	if err != nil {
		return out, err
	}
	if out.RecordIDs, err = stringRows(rows); err != nil {
		return out, err
	}
	rows, err = s.read.QueryContext(ctx, `WITH affected(run_id) AS(SELECT run_id FROM context_snapshot_refs WHERE record_id IN(SELECT id FROM memory_records WHERE excluded=1))
 SELECT run_id FROM affected UNION SELECT s.run_id FROM sub_runs s JOIN affected a ON a.run_id=s.parent_run_id`)
	if err != nil {
		return out, err
	}
	runs, err := stringRows(rows)
	if err != nil {
		return out, err
	}
	if len(runs) > 0 {
		out.RunIDs = kernel.UniqueStrings(append(out.RunIDs, runs...))
	}
	return out, nil
}
