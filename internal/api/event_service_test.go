package api

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/ycvk/acorn/internal/core"
)

type eventLoadFailureStore struct {
	unimplementedStore
	err error
}

func (s eventLoadFailureStore) LoadRun(context.Context, string) (*core.RunRecord, error) {
	return &core.RunRecord{RunID: "run_1"}, nil
}

func (s eventLoadFailureStore) LoadEvents(context.Context, string) ([]core.EventRecord, error) {
	return nil, s.err
}

func (s eventLoadFailureStore) LoadEventsAfter(context.Context, string, int64) ([]core.EventRecord, error) {
	return nil, s.err
}

func TestEventServiceReportsStoreFailuresAsStoreErrors(t *testing.T) {
	storeErr := errors.New("disk I/O error")
	service := NewEventService(eventLoadFailureStore{err: storeErr}, nil, RuntimeEvents{})

	_, afterErr := service.LoadRunEventsAfter(context.Background(), "run_1", 0)
	_, detailErr := service.LoadRunEventsForDetail(context.Background(), "run_1")
	for name, err := range map[string]error{"after": afterErr, "detail": detailErr} {
		if !errors.Is(err, storeErr) {
			t.Fatalf("%s err = %v, want the store error", name, err)
		}
		if errors.Is(err, ErrClientProjectionFailed) {
			t.Fatalf("%s err = %v, reported as a projection failure", name, err)
		}
	}
}

func TestModelUsageIsDiagnostic(t *testing.T) {
	if (RuntimeEvents{}).Live("model.usage") {
		t.Fatal("usage must not change the live event contract")
	}
}

func TestAnEventThatCannotBeShownSaysSoOnce(t *testing.T) {
	_, err := projectLiveEvents([]core.EventRecord{{RunID: "run_1", Sequence: 7, Kind: "run.started", Payload: []any{1}}}, RuntimeEvents{})
	if !errors.Is(err, ErrClientProjectionFailed) || strings.Count(err.Error(), ErrClientProjectionFailed.Error()) != 1 {
		t.Fatalf("err = %v, want the projection failure named once", err)
	}
}
