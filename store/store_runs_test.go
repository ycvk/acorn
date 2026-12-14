package store

import (
	"context"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/ycvk/acorn/core"
)

func TestStoreLifecycle(t *testing.T) {
	dir := t.TempDir()
	store, err := Open(filepath.Join(dir, "state"))
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })

	if err := store.CreateRun(context.Background(), core.RunCreateParams{
		RunID: "run_1",
		Input: "hello",
	}); err != nil {
		t.Fatalf("create run: %v", err)
	}
	if _, err := store.AppendEvent(context.Background(), "run_1", "run.started", map[string]any{"input": "hello"}); err != nil {
		t.Fatalf("append event: %v", err)
	}
	if _, _, err := store.FinishRun(context.Background(), core.RunEnd{RunID: "run_1", Status: core.RunStatusSucceeded, Output: "done", Error: "", Event: "run.completed"}); err != nil {
		t.Fatalf("finish run: %v", err)
	}

	run, err := store.LoadRun(context.Background(), "run_1")
	if err != nil {
		t.Fatalf("load run: %v", err)
	}
	items, err := store.LoadEvents(context.Background(), "run_1")
	if err != nil {
		t.Fatalf("load events: %v", err)
	}
	// The run's terminal event is recorded with its end.
	if run == nil || len(items) != 2 || items[1].Kind != "run.completed" {
		t.Fatalf("expected run and its started and completed events, got run=%#v items=%#v", run, items)
	}
	if run.Status != core.RunStatusSucceeded {
		t.Fatalf("Status = %q, want %q", run.Status, core.RunStatusSucceeded)
	}
	if run.Output != "done" {
		t.Fatalf("Output = %q, want %q", run.Output, "done")
	}
	if run.FinishedAt.IsZero() {
		t.Fatal("FinishedAt should be set after FinishRun")
	}
}

func TestCreateRunWithParamsPersistsFields(t *testing.T) {
	dir := t.TempDir()
	store, err := Open(filepath.Join(dir, "state"))
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })

	err = store.CreateRun(context.Background(), core.RunCreateParams{
		RunID:     "run_child",
		SessionID: "session_child",
		TurnIndex: 2,
		Input:     "child task",
	})
	if err != nil {
		t.Fatalf("CreateRun: %v", err)
	}

	run, err := store.LoadRun(context.Background(), "run_child")
	if err != nil {
		t.Fatalf("LoadRun: %v", err)
	}
	if run.SessionID != "session_child" {
		t.Fatalf("SessionID = %q, want session_child", run.SessionID)
	}
	if run.TurnIndex != 2 {
		t.Fatalf("TurnIndex = %d, want 2", run.TurnIndex)
	}
	if run.Input != "child task" {
		t.Fatalf("Input = %q, want child task", run.Input)
	}
	if run.Status != core.RunStatusRunning {
		t.Fatalf("Status = %q, want %q", run.Status, core.RunStatusRunning)
	}
	if !run.FinishedAt.IsZero() {
		t.Fatalf("FinishedAt should be zero on create, got %v", run.FinishedAt)
	}
}

func TestLoadEventsFailsLoudlyOnCorruptPayloadJSON(t *testing.T) {
	dir := t.TempDir()
	store, err := Open(filepath.Join(dir, "state"))
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })

	if err := store.CreateRun(context.Background(), core.RunCreateParams{
		RunID: "run_bad_event",
		Input: "hello",
	}); err != nil {
		t.Fatalf("create run: %v", err)
	}
	_, err = store.db.Exec(
		`INSERT INTO events(run_id, kind, payload_json, created_at) VALUES(?, ?, ?, ?)`,
		"run_bad_event",
		"assistant.delta",
		`{"assistant_delta":`,
		FormatTimestamp(time.Now().UTC()),
	)
	if err != nil {
		t.Fatalf("insert corrupt event: %v", err)
	}

	_, err = store.LoadEvents(context.Background(), "run_bad_event")
	if err == nil {
		t.Fatal("expected corrupt payload error, got nil")
	}
	for _, want := range []string{"run_id=run_bad_event", "sequence=", "kind=assistant.delta"} {
		if !strings.Contains(err.Error(), want) {
			t.Fatalf("error = %q, want substring %q", err.Error(), want)
		}
	}
}

func TestLoadEventsAfterFiltersExclusiveCursor(t *testing.T) {
	dir := t.TempDir()
	store, err := Open(filepath.Join(dir, "state"))
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })

	if err := store.CreateRun(context.Background(), core.RunCreateParams{
		RunID: "run_after",
		Input: "hello",
	}); err != nil {
		t.Fatalf("create run: %v", err)
	}
	first, err := store.AppendEvent(context.Background(), "run_after", "run.started", map[string]any{"input": "hello"})
	if err != nil {
		t.Fatalf("append first event: %v", err)
	}
	second, err := store.AppendEvent(context.Background(), "run_after", "assistant.delta", map[string]any{"delta": "he"})
	if err != nil {
		t.Fatalf("append second event: %v", err)
	}
	third, err := store.AppendEvent(context.Background(), "run_after", "run.completed", map[string]any{"message": map[string]any{"content": "done"}})
	if err != nil {
		t.Fatalf("append third event: %v", err)
	}

	items, err := store.LoadEventsAfter(context.Background(), "run_after", first.Sequence)
	if err != nil {
		t.Fatalf("LoadEventsAfter: %v", err)
	}
	if len(items) != 2 {
		t.Fatalf("len(items) = %d, want 2", len(items))
	}
	if items[0].Sequence != second.Sequence || items[1].Sequence != third.Sequence {
		t.Fatalf("sequences = [%d, %d], want [%d, %d]", items[0].Sequence, items[1].Sequence, second.Sequence, third.Sequence)
	}
}

func TestLoadEventsAfterFailsLoudlyOnCorruptPayloadJSON(t *testing.T) {
	dir := t.TempDir()
	store, err := Open(filepath.Join(dir, "state"))
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })

	if err := store.CreateRun(context.Background(), core.RunCreateParams{
		RunID: "run_bad_event_after",
		Input: "hello",
	}); err != nil {
		t.Fatalf("create run: %v", err)
	}
	_, err = store.db.Exec(
		`INSERT INTO events(run_id, kind, payload_json, created_at) VALUES(?, ?, ?, ?)`,
		"run_bad_event_after",
		"assistant.delta",
		`{"assistant_delta":`,
		FormatTimestamp(time.Now().UTC()),
	)
	if err != nil {
		t.Fatalf("insert corrupt event: %v", err)
	}

	_, err = store.LoadEventsAfter(context.Background(), "run_bad_event_after", 0)
	if err == nil {
		t.Fatal("expected corrupt payload error, got nil")
	}
	for _, want := range []string{"run_id=run_bad_event_after", "sequence=", "kind=assistant.delta"} {
		if !strings.Contains(err.Error(), want) {
			t.Fatalf("error = %q, want substring %q", err.Error(), want)
		}
	}
}

func TestLoadEventsAfterFailsLoudlyOnBadTimestamp(t *testing.T) {
	dir := t.TempDir()
	store, err := Open(filepath.Join(dir, "state"))
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })

	if err := store.CreateRun(context.Background(), core.RunCreateParams{
		RunID: "run_bad_timestamp",
		Input: "hello",
	}); err != nil {
		t.Fatalf("create run: %v", err)
	}
	_, err = store.db.Exec(
		`INSERT INTO events(run_id, kind, payload_json, created_at) VALUES(?, ?, ?, ?)`,
		"run_bad_timestamp",
		"assistant.delta",
		`{"assistant_delta":{"delta":"hello"}}`,
		"not-a-timestamp",
	)
	if err != nil {
		t.Fatalf("insert bad timestamp event: %v", err)
	}

	_, err = store.LoadEventsAfter(context.Background(), "run_bad_timestamp", 0)
	if err == nil {
		t.Fatal("expected timestamp parse error, got nil")
	}
	if !strings.Contains(err.Error(), "event.created_at") {
		t.Fatalf("error = %q, want event.created_at context", err.Error())
	}
}
