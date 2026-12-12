package agent

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/ycvk/acorn/internal/core"
	"github.com/ycvk/acorn/internal/oak/domain"
	"github.com/ycvk/acorn/internal/oak/memory"
	"github.com/ycvk/acorn/internal/oak/store"
	"github.com/ycvk/acorn/internal/runtime"
)

// unchangedRecall recalls a fixed result and keeps it as it is.
type unchangedRecall struct {
	recall domain.MemoryRecall
	asked  *domain.MemoryQuery
}

func (r unchangedRecall) Recall(_ context.Context, q domain.MemoryQuery) (domain.MemoryRecall, error) {
	if r.asked != nil {
		*r.asked = q
	}
	return r.recall, nil
}

func (unchangedRecall) RefreshRecall(_ context.Context, prior domain.MemoryRecall) (domain.MemoryRecall, error) {
	return prior, nil
}

func renderedPortrait(t *testing.T, rendered string) []string {
	t.Helper()
	var value struct {
		Portrait []string `json:"owner_portrait"`
	}
	body := strings.TrimSuffix(strings.TrimPrefix(rendered, "<memory_context>\n"), "\n</memory_context>")
	if err := json.Unmarshal([]byte(body), &value); err != nil {
		t.Fatalf("memory context %q: %v", rendered, err)
	}
	return value.Portrait
}

func openStore(t *testing.T) *store.Store {
	t.Helper()
	db, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	return db
}

func commitPortrait(t *testing.T, db *store.Store, now time.Time, lines ...domain.PortraitDraft) {
	t.Helper()
	ctx := context.Background()
	if err := db.QueuePortrait(ctx, "day:1", now); err != nil {
		t.Fatal(err)
	}
	job, err := db.ClaimMemoryJob(ctx, now, time.Minute, domain.PortraitOperation)
	if err != nil || job == nil {
		t.Fatalf("claim = %+v, %v", job, err)
	}
	if err := db.CommitPortrait(ctx, domain.PortraitMutation{Lease: *job, Now: now, Lines: lines}); err != nil {
		t.Fatal(err)
	}
}

// Opening sizes the memory context to a third of what the run's input
// leaves, within [256, memory.ContextTokens]; the first rendering recalls
// for the input, the files sent with it and the wake, and fails when the
// recall saw another exclusion epoch than the run.
func TestMemoryContextRecallsForTheRunsInput(t *testing.T) {
	ctx := context.Background()
	db := openStore(t)
	counter, err := runtime.NewTokenCounter()
	if err != nil {
		t.Fatal(err)
	}
	var asked domain.MemoryQuery
	source := memoryContext{recaller: unchangedRecall{recall: domain.MemoryRecall{Epoch: 2}, asked: &asked}, store: db, counter: counter}
	run := runtime.ContextRun{RunID: "run_1", Input: "整理这些", FileNames: []string{"a.csv"}, Wake: "goal #3", InputTokens: 100, Available: 2100}
	opened, reserve, err := source.Open(ctx, run)
	if err != nil || reserve != (2100-100-512)/3 {
		t.Fatalf("open = %d, %v", reserve, err)
	}
	if _, err := opened.Render(ctx, 1); !errors.Is(err, core.ErrMemoryExcluded) {
		t.Fatalf("render under another epoch = %v", err)
	}
	if asked.Query != "goal #3\n整理这些\na.csv" || asked.MaxTokens != reserve || asked.Mode != "current" {
		t.Fatalf("recall query = %+v", asked)
	}
	if _, reserve, err := source.Open(ctx, runtime.ContextRun{InputTokens: 100, Available: 1_000_000}); err != nil || reserve != memory.ContextTokens {
		t.Fatalf("open with room = %d, %v", reserve, err)
	}
	if _, _, err := source.Open(ctx, runtime.ContextRun{InputTokens: 100, Available: 612}); err == nil || !strings.Contains(err.Error(), "run input and tools exceed context budget (612 available)") {
		t.Fatalf("open without room = %v", err)
	}
}

func TestEveryModelCallCarriesTheShownPortrait(t *testing.T) {
	ctx := context.Background()
	db := openStore(t)
	now := time.Now()
	source, err := db.RegisterMemorySource(ctx, core.MemorySource{ID: "owner:a", Kind: "fixture", ObjectID: "owner:a", Version: "1", Speaker: "owner", Body: "我在做 Acorn，平时用 Go", RecordedAt: now})
	if err != nil {
		t.Fatal(err)
	}
	commitPortrait(t, db, now,
		domain.PortraitDraft{Content: "在做个人 agent Acorn", SourceIDs: []string{source.ID}},
		domain.PortraitDraft{Content: "平时写 Go", SourceIDs: []string{source.ID}},
	)
	counter, err := runtime.NewTokenCounter()
	if err != nil {
		t.Fatal(err)
	}
	mem := &runMemoryContext{source: memoryContext{recaller: unchangedRecall{}, store: db, counter: counter}, budget: 4096, runID: "run_portrait", recalled: true}
	rendered, err := mem.Render(ctx, 0)
	if err != nil {
		t.Fatal(err)
	}
	if got := renderedPortrait(t, rendered.Text); !slices.Equal(got, []string{"在做个人 agent Acorn", "平时写 Go"}) || !rendered.Sourced {
		t.Fatalf("portrait in memory context = %v", got)
	}
	// A tight budget gives up the portrait's last lines before failing.
	full, err := counter.CountText(ctx, strings.TrimSuffix(strings.TrimPrefix(rendered.Text, "<memory_context>\n"), "\n</memory_context>"))
	if err != nil {
		t.Fatal(err)
	}
	mem.budget = full - 1
	trimmed, err := mem.Render(ctx, 0)
	if err != nil {
		t.Fatal(err)
	}
	if got := renderedPortrait(t, trimmed.Text); !slices.Equal(got, []string{"在做个人 agent Acorn"}) {
		t.Fatalf("portrait within a tight budget = %v", got)
	}
	mem.budget = 4096
	lines, err := db.Portrait(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if err := db.RemovePortraitLine(ctx, lines[0].ID, now); err != nil {
		t.Fatal(err)
	}
	rendered, err = mem.Render(ctx, 0)
	if err != nil {
		t.Fatal(err)
	}
	if got := renderedPortrait(t, rendered.Text); !slices.Equal(got, []string{"平时写 Go"}) {
		t.Fatalf("portrait after removing a line = %v", got)
	}
}

// saveRendered saves a rendered memory context for runID as the runtime does.
func saveRendered(t *testing.T, db *store.Store, runID string, text runtime.ContextText) {
	t.Helper()
	ctx := context.Background()
	sum := sha256.Sum256([]byte(text.Text))
	hash := hex.EncodeToString(sum[:])
	if err := db.SaveContextSnapshot(ctx, hash, text.Text); err != nil {
		t.Fatal(err)
	}
	if err := db.SaveMemorySnapshotRefs(ctx, hash, runID, text.SourceIDs, text.RecordIDs, 0); err != nil {
		t.Fatal(err)
	}
}

func TestForgettingReachesTheRepliesOfRunsThatReadTheSource(t *testing.T) {
	ctx := context.Background()
	db := openStore(t)
	now := time.Now()
	register := func(id, speaker, runID, body string) core.MemorySource {
		t.Helper()
		source, err := db.RegisterMemorySource(ctx, core.MemorySource{ID: id, Kind: "fixture", ObjectID: id, Version: "1", Speaker: speaker, RunID: runID, Body: body, RecordedAt: now})
		if err != nil {
			t.Fatal(err)
		}
		return source
	}
	portrayed := register("owner:portrayed", "owner", "", "我在做 Acorn")
	recalled := register("owner:recalled", "owner", "", "早安卡要中新网要闻")
	trimmed := register("owner:trimmed", "owner", "", "以后经常丢 CSV 链接给你，按某一列统计每组多少行")
	commitPortrait(t, db, now, domain.PortraitDraft{Content: "在做个人 agent Acorn", SourceIDs: []string{portrayed.ID}})
	counter, err := runtime.NewTokenCounter()
	if err != nil {
		t.Fatal(err)
	}
	source := memoryContext{recaller: unchangedRecall{}, store: db, counter: counter}
	recall := domain.MemoryRecall{Sources: []core.MemorySource{recalled, trimmed}}
	measure := &runMemoryContext{source: source, budget: 4096, runID: "run_measure", recall: recall, recalled: true}
	rendered, err := measure.Render(ctx, 0)
	if err != nil {
		t.Fatal(err)
	}
	full, err := counter.CountText(ctx, strings.TrimSuffix(strings.TrimPrefix(rendered.Text, "<memory_context>\n"), "\n</memory_context>"))
	if err != nil {
		t.Fatal(err)
	}
	// Within this budget the model reads the portrait and the first recalled
	// source, without the second.
	mem := &runMemoryContext{source: source, budget: full - 1, runID: "run_read", recall: recall, recalled: true}
	if rendered, err = mem.Render(ctx, 0); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(rendered.Text, trimmed.ID) || !strings.Contains(rendered.Text, recalled.ID) || len(renderedPortrait(t, rendered.Text)) != 1 {
		t.Fatalf("memory context within budget = %s", rendered.Text)
	}
	saveRendered(t, db, "run_read", rendered)
	reply := register("reply:read", "assistant", "run_read", "按你的要求排好了")
	request := register("request:forget", "owner", "", "忘掉这些")
	forget := func(id string) core.MemoryExclusion {
		t.Helper()
		forgotten, err := db.ForgetMemory(ctx, domain.MemoryForget{SourceIDs: []string{id}, RequestSourceID: request.ID, Reason: "owner asked", Now: now})
		if err != nil {
			t.Fatal(err)
		}
		return forgotten.Exclusion
	}
	// The run saw one source only through the portrait and never read the
	// other; forgetting them leaves its reply, and the portrait line goes.
	for _, id := range []string{portrayed.ID, trimmed.ID} {
		if exclusion := forget(id); slices.Contains(exclusion.SourceIDs, reply.ID) || slices.Contains(exclusion.RunIDs, "run_read") {
			t.Fatalf("forgetting %s reached the run: %+v", id, exclusion)
		}
	}
	if lines, err := db.Portrait(ctx); err != nil || len(lines) != 0 {
		t.Fatalf("portrait after forgetting its source = %+v, %v", lines, err)
	}
	if exclusion := forget(recalled.ID); !slices.Contains(exclusion.SourceIDs, reply.ID) || !slices.Contains(exclusion.RunIDs, "run_read") {
		t.Fatalf("forgetting the recalled source = %+v", exclusion)
	}
}
