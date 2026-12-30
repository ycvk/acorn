package codex

import (
	"context"
	"errors"
	"os"
	"slices"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/ycvk/acorn/acorntest"
	"github.com/ycvk/acorn/config"
	"github.com/ycvk/acorn/core"
)

type heard struct {
	mu      sync.Mutex
	items   []core.StreamItem
	opened  []string
	prompt  int
	asked   []core.AgentPermission
	usage   []core.AgentUsage
	ctxUsed []core.AgentContext
	limits  []core.AgentLimits
	plans   []core.PlanUpdate
	queued  []core.AgentMessage
	taken   []int64
	answer  core.AgentAnswer
	refuse  func(core.AgentPermission) bool
}

func (h *heard) hooks() core.AgentTurnHooks {
	return core.AgentTurnHooks{
		Emit: func(item core.StreamItem) error {
			h.mu.Lock()
			h.items = append(h.items, item)
			h.mu.Unlock()
			return nil
		},
		Plan: func(plan core.PlanUpdate) error {
			h.mu.Lock()
			h.plans = append(h.plans, plan)
			h.mu.Unlock()
			return nil
		},
		SessionOpened: func(session string) error {
			h.mu.Lock()
			h.opened = append(h.opened, session)
			h.mu.Unlock()
			return nil
		},
		Prompting: func() error {
			h.mu.Lock()
			h.prompt++
			h.mu.Unlock()
			return nil
		},
		Ask: func(_ context.Context, perm core.AgentPermission) (core.AgentAnswer, error) {
			h.mu.Lock()
			h.asked = append(h.asked, perm)
			refuse := h.refuse
			ans := h.answer
			h.mu.Unlock()
			if refuse != nil && refuse(perm) {
				return core.AgentRefused, nil
			}
			if ans == core.AgentUnanswered {
				return core.AgentAllowed, nil
			}
			return ans, nil
		},
		Question: func(_ context.Context, q core.AgentQuestion) (string, bool, error) {
			if len(q.Options) > 0 {
				return q.Options[0].Label, true, nil
			}
			return "ok", true, nil
		},
		Context: func(c core.AgentContext) error {
			h.mu.Lock()
			h.ctxUsed = append(h.ctxUsed, c)
			h.mu.Unlock()
			return nil
		},
		Usage: func(u core.AgentUsage) error {
			h.mu.Lock()
			h.usage = append(h.usage, u)
			h.mu.Unlock()
			return nil
		},
		Limits: func(l core.AgentLimits) error {
			h.mu.Lock()
			h.limits = append(h.limits, l)
			h.mu.Unlock()
			return nil
		},
		ProcessStarted: func(core.AgentProcessStart) error { return nil },
		Queued: func(after int64) ([]core.AgentMessage, error) {
			h.mu.Lock()
			defer h.mu.Unlock()
			var out []core.AgentMessage
			for _, m := range h.queued {
				if m.QueuedID > after {
					out = append(out, m)
				}
			}
			return out, nil
		},
		Take: func(id int64, _ bool) error {
			h.mu.Lock()
			h.taken = append(h.taken, id)
			h.mu.Unlock()
			return nil
		},
	}
}

func waitUntil(t *testing.T, what string, done func() bool) {
	t.Helper()
	deadline := time.Now().Add(15 * time.Second)
	for !done() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out: %s", what)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func gone(pid int) bool {
	return errors.Is(syscall.Kill(pid, 0), syscall.ESRCH)
}

func TestIdleProcessesCloseAndTheLimitHolds(t *testing.T) {
	quick := acorntest.NewCodex(t, acorntest.CodexScript{
		Turns: []acorntest.CodexTurn{{Steps: []acorntest.CodexStep{{Say: "Done."}}}},
	})
	holding := acorntest.NewCodex(t, acorntest.CodexScript{
		Turns: []acorntest.CodexTurn{{Steps: []acorntest.CodexStep{{Hold: true}}}},
	})
	driver := func(idle time.Duration) *Driver {
		d := New([]config.AgentConfig{
			{Name: "quick", Command: quick.Command, Protocol: config.AgentProtocolCodex},
			{Name: "holding", Command: holding.Command, Protocol: config.AgentProtocolCodex},
		}, os.Environ, nil)
		d.idle, d.limit = idle, 1
		t.Cleanup(func() {
			if err := d.Close(); err != nil {
				t.Error(err)
			}
		})
		return d
	}
	ctx := context.Background()
	run := func(ctx context.Context, d *Driver, thread, agent string) error {
		return d.RunTurn(ctx, core.AgentTurn{
			RunID:     "run-" + thread,
			SessionID: thread,
			Agent:     agent,
			WorkDir:   t.TempDir(),
			Input:     "Go",
		}, (&heard{}).hooks())
	}

	d := driver(300 * time.Millisecond)
	if err := run(ctx, d, "idle", "quick"); err != nil {
		t.Fatal(err)
	}
	idlePID := quick.Logged(t, "start")[0].PID
	waitUntil(t, "idle process to close", func() bool { return gone(idlePID) })
	d.mu.Lock()
	left := len(d.procs)
	d.mu.Unlock()
	if d.Busy() || left != 0 {
		t.Fatalf("driver keeps %d processes (busy=%v)", left, d.Busy())
	}

	d = driver(time.Hour)
	if err := run(ctx, d, "replaced", "quick"); err != nil {
		t.Fatal(err)
	}
	replacedPID := quick.Logged(t, "start")[1].PID
	holdCtx, stop := context.WithCancelCause(ctx)
	held := make(chan error, 1)
	go func() { held <- run(holdCtx, d, "held", "holding") }()
	waitUntil(t, "held turn to start", func() bool { return len(holding.Logged(t, "turn/start")) == 1 })
	waitUntil(t, "idle process to be replaced at limit", func() bool { return gone(replacedPID) })
	if !d.Busy() {
		t.Fatal("driver with a running turn is not busy")
	}
	waiting := make(chan error, 1)
	go func() { waiting <- run(ctx, d, "waiting", "quick") }()
	time.Sleep(250 * time.Millisecond)
	if started := quick.Logged(t, "start"); len(started) != 2 {
		t.Fatalf("a waiting turn started while limit was full: %+v", started)
	}
	stop(core.ErrRunStopped)
	if err := <-held; !errors.Is(err, core.ErrRunStopped) {
		t.Fatalf("stopped turn err = %v", err)
	}
	if err := <-waiting; err != nil {
		t.Fatalf("waiting turn err = %v", err)
	}
	if started := quick.Logged(t, "start"); len(started) != 3 {
		t.Fatalf("quick starts = %+v", started)
	}
}

func TestOptionsReadsModelsEffortsAndRejectsOldVersion(t *testing.T) {
	codexBin := acorntest.NewCodex(t, acorntest.CodexScript{
		Models: []string{"gpt-6-luna", "gpt-5.6-luna"},
		Efforts: map[string][]string{
			"gpt-6-luna":   {"low", "medium", "xhigh"},
			"gpt-5.6-luna": {"low", "high"},
		},
	})
	oldBin := acorntest.NewCodex(t, acorntest.CodexScript{Version: "0.179.0"})
	d := New([]config.AgentConfig{
		{Name: "codex", Command: codexBin.Command, Protocol: config.AgentProtocolCodex},
		{Name: "old", Command: oldBin.Command, Protocol: config.AgentProtocolCodex},
	}, os.Environ, nil)
	defer func() { _ = d.Close() }()

	opts, err := d.Options(context.Background(), "codex", t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if opts.Model == nil || opts.Model.Current != "gpt-6-luna" || len(opts.Model.Values) != 2 {
		t.Fatalf("models = %+v", opts.Model)
	}
	if opts.Model.Values[0].Effort == nil || opts.Model.Values[0].Effort.Current != "medium" {
		t.Fatalf("gpt-6-luna effort = %+v", opts.Model.Values[0].Effort)
	}
	var gotModes []string
	for _, m := range opts.Mode.Values {
		gotModes = append(gotModes, m.ID)
	}
	if !slices.Equal(gotModes, []string{modeDefault, modeOnRequest, modeReadOnly, modeFullAccess}) {
		t.Fatalf("modes = %v", gotModes)
	}

	if _, err := d.Options(context.Background(), "old", t.TempDir()); err == nil || !strings.Contains(err.Error(), "older than 0.180.0") {
		t.Fatalf("old version err = %v", err)
	}
}

func TestUnknownServerRequestFailsTurnCleanly(t *testing.T) {
	bin := acorntest.NewCodex(t, acorntest.CodexScript{UnknownRequest: "experimental/unknownPrompt"})
	d := New([]config.AgentConfig{{Name: "codex", Command: bin.Command, Protocol: config.AgentProtocolCodex}}, os.Environ, nil)
	defer func() { _ = d.Close() }()

	err := d.RunTurn(context.Background(), core.AgentTurn{
		RunID:     "run-1",
		SessionID: "thread-1",
		Agent:     "codex",
		WorkDir:   t.TempDir(),
		Input:     "Hi",
	}, (&heard{}).hooks())
	if err == nil || !strings.Contains(err.Error(), "experimental/unknownPrompt") {
		t.Fatalf("err = %v", err)
	}
}
