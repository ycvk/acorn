package local

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

type syncBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (s *syncBuffer) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.Write(p)
}

func (s *syncBuffer) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.String()
}

func TestSupervisorRestartsAndStopsProcesses(t *testing.T) {
	dir := t.TempDir()
	starts := filepath.Join(dir, "starts")
	child := filepath.Join(dir, "child-alive")
	out := &syncBuffer{}
	s := &Supervisor{MinBackoff: 50 * time.Millisecond, MaxBackoff: 100 * time.Millisecond, StableAfter: time.Minute, StopGrace: time.Second, Output: out}
	keep := func(ctx context.Context, name, command string) {
		s.Keep(ctx, name, func(ctx context.Context) error {
			cmd := s.Command(ctx, "bash", "-c", command)
			cmd.Stdout = s.Lines(name)
			if err := cmd.Start(); err != nil {
				return err
			}
			return s.Wait(cmd)
		})
	}
	ctx, cancel := context.WithCancel(t.Context())
	var wg sync.WaitGroup
	wg.Go(func() { keep(ctx, "flaky", "echo started >> "+starts+"; printf '\\033[32mhello\\033[0m\\n'; exit 3") })
	wg.Go(func() { keep(ctx, "steady", "(while true; do touch "+child+"; sleep 0.1; done) & wait") })
	done := make(chan struct{})
	go func() {
		wg.Wait()
		close(done)
	}()
	deadline := time.Now().Add(5 * time.Second)
	for {
		data, _ := os.ReadFile(starts)
		if strings.Count(string(data), "started") >= 3 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("flaky process started %d times", strings.Count(string(data), "started"))
		}
		time.Sleep(20 * time.Millisecond)
	}
	cancel()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("supervisor did not stop")
	}
	if err := os.Remove(child); err != nil {
		t.Fatal(err)
	}
	time.Sleep(300 * time.Millisecond)
	if _, err := os.Stat(child); !os.IsNotExist(err) {
		t.Fatalf("steady process's child outlived the supervisor: %v", err)
	}
	if got := out.String(); !strings.Contains(got, "[flaky] hello") || !strings.Contains(got, "[flaky] exited (exit status 3)") {
		t.Fatalf("output = %q", got)
	}
}
