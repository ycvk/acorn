package local

import (
	"context"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// A job that ends within the wait comes back whole; a long output shows its
// beginning and end and says where the rest is.
func TestJobsShowTheBeginningAndEndOfLongOutput(t *testing.T) {
	home := t.TempDir()
	j, err := newJobs(home)
	if err != nil {
		t.Fatal(err)
	}
	defer j.close()
	got, err := j.start(context.Background(), JobStartRequest{Command: "printf 'hello'; exit 3", WaitSeconds: 10, MaxOutputBytes: 64}, home, os.Environ())
	if err != nil {
		t.Fatal(err)
	}
	if got.Job.State != JobExited || *got.Job.ExitCode != 3 || got.Output != "hello" || got.OutputTruncated {
		t.Fatalf("short job = %+v", got)
	}
	got, err = j.start(context.Background(), JobStartRequest{Command: "printf '开头'; head -c 1000 /dev/zero | tr '\\0' x; printf '结尾'", WaitSeconds: 10, MaxOutputBytes: 40}, home, os.Environ())
	if err != nil {
		t.Fatal(err)
	}
	if !got.OutputTruncated || !strings.HasPrefix(got.Output, "开头") || !strings.HasSuffix(got.Output, "结尾") || !strings.Contains(got.Output, "bytes omitted; read them with job output from offset") {
		t.Fatalf("long job output = %q", got.Output)
	}
	if got.Job.OutputBytes != int64(len("开头结尾"))+1000 || !strings.HasPrefix(got.Job.OutputPath, filepath.Join(home, "jobs", got.Job.ID)) {
		t.Fatalf("long job = %+v", got.Job)
	}
	// A read never ends inside a character.
	out, err := j.read(got.Job.ID, 0, 4)
	if err != nil || out.Text != "开" || out.NextOffset != 3 {
		t.Fatalf("read = %+v, %v", out, err)
	}
	if _, err := j.read(got.Job.ID, got.Job.OutputBytes+1, 10); err == nil {
		t.Fatal("a read past the output must fail")
	}
}

func TestJobsSayWhenTheirOutputFileIsGone(t *testing.T) {
	home := t.TempDir()
	j, err := newJobs(home)
	if err != nil {
		t.Fatal(err)
	}
	defer j.close()
	got, err := j.start(context.Background(), JobStartRequest{Command: "printf 'hello'", WaitSeconds: 10, MaxOutputBytes: 64}, home, os.Environ())
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(got.Job.OutputPath); err != nil {
		t.Fatal(err)
	}
	listed, err := j.list("")
	if err != nil || len(listed) != 1 || !listed[0].OutputGone || listed[0].OutputBytes != 0 {
		t.Fatalf("list = %+v, %v", listed, err)
	}
	status, err := j.result(got.Job.ID, 64)
	if err != nil || !status.Job.OutputGone || status.Job.State != JobExited || status.Output != "" {
		t.Fatalf("status = %+v, %v", status, err)
	}
	if _, err := j.read(got.Job.ID, 0, 10); err == nil || !strings.Contains(err.Error(), "output file") || !strings.Contains(err.Error(), "is gone") {
		t.Fatalf("read err = %v", err)
	}
	if _, err := j.find(got.Job.ID, "hello", 0); err == nil || !strings.Contains(err.Error(), "is gone") {
		t.Fatalf("find err = %v", err)
	}
}

// Jobs a restarted host finds running are lost; jobs that ended more
// than a week ago are removed.
func TestJobsAfterARestart(t *testing.T) {
	home := t.TempDir()
	j, err := newJobs(home)
	if err != nil {
		t.Fatal(err)
	}
	running, err := j.start(context.Background(), JobStartRequest{Command: "sleep 30", WaitSeconds: 0, MaxOutputBytes: 64}, home, os.Environ())
	if err != nil {
		t.Fatal(err)
	}
	ended, err := j.start(context.Background(), JobStartRequest{Command: "true", WaitSeconds: 10, MaxOutputBytes: 64}, home, os.Environ())
	if err != nil {
		t.Fatal(err)
	}
	old := time.Now().Add(-8 * 24 * time.Hour).UTC()
	record, err := j.job(ended.Job.ID)
	if err != nil {
		t.Fatal(err)
	}
	record.EndedAt = &old
	if err := j.save(record); err != nil {
		t.Fatal(err)
	}
	// The process of the first job would die with the host; here it is
	// ended by hand, without the record knowing.
	j.mu.Lock()
	live := j.live[running.Job.ID]
	delete(j.live, running.Job.ID)
	j.mu.Unlock()
	_ = live.cmd.Process.Kill()
	<-live.done
	record, err = j.job(running.Job.ID)
	if err != nil {
		t.Fatal(err)
	}
	record.State, record.EndedAt, record.ExitCode = JobRunning, nil, nil
	if err := j.save(record); err != nil {
		t.Fatal(err)
	}

	again, err := newJobs(home)
	if err != nil {
		t.Fatal(err)
	}
	defer again.close()
	lost, err := again.job(running.Job.ID)
	if err != nil || lost.State != JobLost || lost.EndedAt == nil {
		t.Fatalf("job after restart = %+v, %v", lost, err)
	}
	if _, err := os.Stat(filepath.Join(home, "jobs", ended.Job.ID)); !os.IsNotExist(err) {
		t.Fatalf("old job still on disk: %v", err)
	}
	if _, err := again.job("../escape"); err == nil {
		t.Fatal("an invalid job id must fail")
	}
}

// A job's record sits in the directory of its id. A record that names another
// job is refused, so pruning and saving never reach outside that directory.
func TestJobsRefuseARecordNamingAnotherJob(t *testing.T) {
	home := filepath.Join(t.TempDir(), "home")
	kept := filepath.Join(home, "kept")
	record := filepath.Join(home, "jobs", "job-0000beef")
	for _, dir := range []string{kept, record} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	old := time.Now().Add(-8 * 24 * time.Hour).UTC().Format(time.RFC3339)
	if err := os.WriteFile(filepath.Join(record, "job.json"), []byte(`{"id":"../kept","command":"true","state":"exited","started_at":"`+old+`","ended_at":"`+old+`"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := newJobs(home); err == nil || !strings.Contains(err.Error(), "job-0000beef") {
		t.Errorf("opening jobs with a record naming another job: err = %v", err)
	}
	if _, err := os.Stat(kept); err != nil {
		t.Errorf("a directory outside the jobs directory was touched: %v", err)
	}
}

// A search finds text anywhere in the output, also across the chunks it
// reads, and continues where text cut at the end could still complete.
func TestJobsFindTextInTheirOutput(t *testing.T) {
	client, home := newTestHost(t)
	ctx := context.Background()
	started, err := client.StartJob(ctx, JobStartRequest{Command: "head -c 1048578 /dev/zero | tr '\\0' x; printf 'MARK\\nready on :8080\\n'", WaitSeconds: 10, MaxOutputBytes: 64})
	if err != nil || started.Job.State != JobExited {
		t.Fatalf("start = %+v, %v", started, err)
	}
	id, size := started.Job.ID, started.Job.OutputBytes
	if got, err := client.FindJobOutput(ctx, id, "MARK", 0); err != nil || !got.Found || got.NextOffset != 1048582 {
		t.Fatalf("find across chunks = %+v, %v", got, err)
	}
	if got, err := client.FindJobOutput(ctx, id, "ready on", 1048582); err != nil || !got.Found {
		t.Fatalf("find from an offset = %+v, %v", got, err)
	}
	got, err := client.FindJobOutput(ctx, id, "listening", 0)
	if err != nil || got.Found || got.NextOffset != size-int64(len("listening")-1) || got.Job.State != JobExited {
		t.Fatalf("find missing text = %+v, %v", got, err)
	}
	if _, err := client.FindJobOutput(ctx, id, "", 0); err == nil {
		t.Fatal("empty text must fail")
	}
	if _, err := client.FindJobOutput(ctx, "job-00000000", "x", 0); err == nil || !strings.Contains(err.Error(), "job not found") {
		t.Fatalf("missing job err = %v", err)
	}

	missing, err := client.Stat(ctx, "book.epub")
	if err != nil || missing.Exists || missing.Path != filepath.Join(home, "book.epub") {
		t.Fatalf("stat missing = %+v, %v", missing, err)
	}
	if err := os.WriteFile(filepath.Join(home, "book.epub"), []byte("epub"), 0o600); err != nil {
		t.Fatal(err)
	}
	file, err := client.Stat(ctx, "book.epub")
	if err != nil || !file.Exists || file.Dir || file.Size != 4 || file.ModifiedAt.IsZero() {
		t.Fatalf("stat file = %+v, %v", file, err)
	}
	dir, err := client.Stat(ctx, home)
	if err != nil || !dir.Exists || !dir.Dir {
		t.Fatalf("stat dir = %+v, %v", dir, err)
	}
}

// Output past the limit is counted and dropped.
func TestCappedFileDropsWhatIsPastTheLimit(t *testing.T) {
	f, err := os.Create(filepath.Join(t.TempDir(), "out"))
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	c := &cappedFile{file: f, limit: 5}
	for _, chunk := range []string{"abc", "defg", "hi"} {
		if n, err := c.Write([]byte(chunk)); err != nil || n != len(chunk) {
			t.Fatalf("write %q = %d, %v", chunk, n, err)
		}
	}
	data, err := os.ReadFile(f.Name())
	if err != nil || string(data) != "abcde" || c.dropped() != 4 {
		t.Fatalf("kept %q, dropped %d, %v", data, c.dropped(), err)
	}
}

// A thread lists only the jobs its runs started; any job is still read by
// its id.
func TestJobsAreListedByThread(t *testing.T) {
	client, _ := newTestHost(t)
	ctx := context.Background()
	mine, err := client.StartJob(ctx, JobStartRequest{Thread: "thread_a", Command: "true", WaitSeconds: 10, MaxOutputBytes: 64})
	if err != nil {
		t.Fatal(err)
	}
	other, err := client.StartJob(ctx, JobStartRequest{Thread: "thread_b", Command: "true", WaitSeconds: 10, MaxOutputBytes: 64})
	if err != nil {
		t.Fatal(err)
	}
	listed, err := client.Jobs(ctx, "thread_a")
	if err != nil || len(listed) != 1 || listed[0].ID != mine.Job.ID || listed[0].Thread != "thread_a" {
		t.Fatalf("thread_a's jobs = %+v, %v", listed, err)
	}
	if job, err := client.Job(ctx, other.Job.ID); err != nil || job.Thread != "thread_b" {
		t.Fatalf("job by id = %+v, %v", job, err)
	}
}

// Closing the host stops the jobs still running and says so in their
// records, which the next host reads.
func TestClosingTheHostStopsItsJobs(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	ctx := context.Background()
	dir := t.TempDir()
	host, err := New(Config{Dir: dir, Supervisor: NewSupervisor(io.Discard)})
	if err != nil {
		t.Fatal(err)
	}
	started, err := host.StartJob(ctx, JobStartRequest{Thread: "thread_a", Command: "sleep 30", WaitSeconds: 0, MaxOutputBytes: 64})
	if err != nil || started.Job.State != JobRunning {
		t.Fatalf("start = %+v, %v", started, err)
	}
	host.Close()

	again, err := New(Config{Dir: dir, Supervisor: NewSupervisor(io.Discard)})
	if err != nil {
		t.Fatal(err)
	}
	defer again.Close()
	job, err := again.Job(ctx, started.Job.ID)
	if err != nil || job.State != JobStopped || job.Note != "stopped when the app quit" || job.EndedAt == nil {
		t.Fatalf("job after the host closed = %+v, %v", job, err)
	}
}
