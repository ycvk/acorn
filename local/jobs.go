package local

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"syscall"
	"time"
	"unicode/utf8"
)

// A job is a shell command the host keeps running past the call that started
// it. Its record and its whole output, stdout and stderr interleaved, live
// under jobs/<id>/ in the host's directory, where the agent can also read
// them with its own tools.
const (
	jobsDirName = "jobs"
	// MaxJobWaitSeconds bounds how long starting a job waits for it to end.
	MaxJobWaitSeconds = 600
	// MaxJobSeconds is how long a job may run before it is stopped.
	MaxJobSeconds = 24 * 60 * 60
	// MaxJobOutputBytes is how much output a job keeps; the rest is counted
	// and dropped.
	MaxJobOutputBytes = 64 << 20
	// MaxJobReadBytes bounds one read of a job's output.
	MaxJobReadBytes = 256 << 10
	// jobRetention is how long a job's record and output stay after it ends.
	jobRetention = 7 * 24 * time.Hour
	// jobStopGrace is how long a stopped job has between SIGTERM and SIGKILL.
	jobStopGrace = 5 * time.Second
	// maxListedJobs bounds the jobs listed at once, newest first.
	maxListedJobs = 20
)

// Job states.
const (
	JobRunning = "running"
	JobExited  = "exited"
	// JobStopped jobs were stopped by request, for running past
	// MaxJobSeconds or as Acorn quit.
	JobStopped = "stopped"
	// JobLost jobs were running when the host restarted.
	JobLost = "lost"
)

// ErrJobNotFound is returned for an id that names no job.
var ErrJobNotFound = errors.New("job not found")

// Job is a job's record.
type Job struct {
	ID string `json:"id"`
	// Thread is the thread whose run started the job.
	Thread    string     `json:"thread,omitempty"`
	Command   string     `json:"command"`
	Dir       string     `json:"dir"`
	State     string     `json:"state"`
	ExitCode  *int       `json:"exit_code,omitempty"`
	Note      string     `json:"note,omitempty"`
	StartedAt time.Time  `json:"started_at"`
	EndedAt   *time.Time `json:"ended_at,omitempty"`
	// OutputPath is the file holding the output; OutputGone says it was
	// removed, and with it the output.
	OutputPath  string `json:"output_path"`
	OutputBytes int64  `json:"output_bytes"`
	OutputGone  bool   `json:"output_gone,omitempty"`
}

// JobStartRequest starts Command for Thread and waits up to WaitSeconds for
// it to end. The result shows at most MaxOutputBytes of its output.
type JobStartRequest struct {
	Thread         string
	Command        string
	Dir            string
	WaitSeconds    int
	MaxOutputBytes int
}

// JobResult is a job as it stands, with its output: the beginning and end of
// it once the job ended, its end while the job runs.
type JobResult struct {
	Job             Job
	Output          string
	OutputTruncated bool
}

// JobOutput is a slice of a job's output from Offset; NextOffset continues it.
type JobOutput struct {
	Job        Job
	Offset     int64
	NextOffset int64
	Text       string
}

// JobFind is the job as it stood before its output was searched, so a job
// that ended without Text in its output never printed it. NextOffset is
// where the next search starts, early enough to find Text the job had only
// begun to print.
type JobFind struct {
	Job        Job
	Found      bool
	NextOffset int64
}

// MaxJobFindText bounds the text a job's output is searched for.
const MaxJobFindText = 1024

type jobs struct {
	dir string

	mu   sync.Mutex
	live map[string]*liveJob
	wg   sync.WaitGroup
}

type liveJob struct {
	cmd  *exec.Cmd
	done chan struct{}
	// stopNote, when set, says why the job was stopped.
	stopNote string
}

// newJobs opens the jobs under root. Jobs recorded as running belong to an
// Acorn that has since quit and are marked lost; jobs that ended more than
// jobRetention ago are removed.
func newJobs(root string) (*jobs, error) {
	dir := filepath.Join(root, jobsDirName)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, fmt.Errorf("create jobs directory: %w", err)
	}
	j := &jobs{dir: dir, live: map[string]*liveJob{}}
	all, err := j.records()
	if err != nil {
		return nil, err
	}
	now := time.Now().UTC()
	for _, job := range all {
		if job.State != JobRunning {
			continue
		}
		job.State, job.EndedAt, job.Note = JobLost, &now, "the app quit while it ran"
		if err := j.save(job); err != nil {
			return nil, err
		}
	}
	return j, j.prune(now)
}

// start launches a job in dir with env and waits up to req.WaitSeconds for
// it to end.
func (j *jobs) start(ctx context.Context, req JobStartRequest, dir string, env []string) (JobResult, error) {
	id, err := newJobID()
	if err != nil {
		return JobResult{}, err
	}
	jobDir := filepath.Join(j.dir, id)
	if err := os.Mkdir(jobDir, 0o700); err != nil {
		return JobResult{}, fmt.Errorf("create job directory: %w", err)
	}
	file, err := os.OpenFile(filepath.Join(jobDir, "output.log"), os.O_CREATE|os.O_WRONLY|os.O_EXCL, 0o600)
	if err != nil {
		return JobResult{}, fmt.Errorf("create job output: %w", err)
	}
	output := &cappedFile{file: file, limit: MaxJobOutputBytes}
	// The job outlives the request that started it.
	cmd := shellCommand(context.WithoutCancel(ctx), req.Command, dir, env)
	cmd.Stdout, cmd.Stderr = output, output
	job := Job{ID: id, Thread: req.Thread, Command: req.Command, Dir: dir, State: JobRunning, StartedAt: time.Now().UTC(), OutputPath: file.Name()}
	if err := j.save(job); err != nil {
		return JobResult{}, errors.Join(err, file.Close())
	}
	if err := StartYielding(cmd); err != nil {
		now := time.Now().UTC()
		job.State, job.EndedAt, job.Note = JobExited, &now, "could not start: "+err.Error()
		return JobResult{}, errors.Join(fmt.Errorf("start job: %w", err), j.save(job), file.Close())
	}
	live := &liveJob{cmd: cmd, done: make(chan struct{})}
	j.mu.Lock()
	j.live[id] = live
	j.mu.Unlock()
	j.wg.Go(func() { j.watch(job, live, output) })
	if err := j.prune(job.StartedAt); err != nil {
		slog.Warn("prune old jobs", "error", err)
	}
	select {
	case <-live.done:
	case <-time.After(time.Duration(req.WaitSeconds) * time.Second):
	case <-ctx.Done():
	}
	return j.result(id, req.MaxOutputBytes)
}

// watch waits for the job, stops it past MaxJobSeconds and records its end.
func (j *jobs) watch(job Job, live *liveJob, output *cappedFile) {
	defer close(live.done)
	limit := time.AfterFunc(MaxJobSeconds*time.Second, func() {
		j.stop(job.ID, fmt.Sprintf("ran longer than %d hours", MaxJobSeconds/3600))
	})
	err := live.cmd.Wait()
	limit.Stop()
	now := time.Now().UTC()
	job.EndedAt = &now
	code := live.cmd.ProcessState.ExitCode()
	j.mu.Lock()
	note := live.stopNote
	delete(j.live, job.ID)
	j.mu.Unlock()
	switch {
	case note != "":
		job.State, job.Note = JobStopped, note
	default:
		job.State = JobExited
		job.ExitCode = &code
	}
	var exitErr *exec.ExitError
	if err != nil && !errors.As(err, &exitErr) && !errors.Is(err, exec.ErrWaitDelay) {
		job.Note = strings.TrimSpace(job.Note + " " + err.Error())
	}
	if dropped := output.dropped(); dropped > 0 {
		job.Note = strings.TrimSpace(fmt.Sprintf("%s output past %d MiB dropped (%d bytes)", job.Note, MaxJobOutputBytes>>20, dropped))
	}
	if err := output.file.Close(); err != nil {
		slog.Error("close job output", "job", job.ID, "error", err)
	}
	if err := j.save(job); err != nil {
		slog.Error("record job end", "job", job.ID, "error", err)
	}
}

// stop ends a running job's process group, SIGTERM first; a job that ended
// is left as it is.
func (j *jobs) stop(id, note string) {
	j.mu.Lock()
	live, ok := j.live[id]
	if ok && live.stopNote == "" {
		live.stopNote = note
	}
	j.mu.Unlock()
	if !ok {
		return
	}
	pid := live.cmd.Process.Pid
	signalGroup(id, pid, syscall.SIGTERM)
	select {
	case <-live.done:
		return
	case <-time.After(jobStopGrace):
	}
	signalGroup(id, pid, syscall.SIGKILL)
	select {
	case <-live.done:
	case <-time.After(jobStopGrace):
		slog.Error("job did not end after SIGKILL", "job", id)
	}
}

// signalGroup signals a job's process group; a group that already ended is
// no failure.
func signalGroup(id string, pid int, sig syscall.Signal) {
	if err := syscall.Kill(-pid, sig); err != nil && !errors.Is(err, syscall.ESRCH) {
		slog.Error("signal job", "job", id, "signal", sig, "error", err)
	}
}

// close stops every running job and waits for their records.
func (j *jobs) close() {
	j.mu.Lock()
	ids := make([]string, 0, len(j.live))
	for id := range j.live {
		ids = append(ids, id)
	}
	j.mu.Unlock()
	for _, id := range ids {
		j.stop(id, "stopped when the app quit")
	}
	j.wg.Wait()
}

func (j *jobs) job(id string) (Job, error) {
	if !validJobID(id) {
		return Job{}, fmt.Errorf("%w: %q", ErrJobNotFound, id)
	}
	data, err := os.ReadFile(filepath.Join(j.dir, id, "job.json"))
	if errors.Is(err, os.ErrNotExist) {
		return Job{}, fmt.Errorf("%w: %s", ErrJobNotFound, id)
	}
	if err != nil {
		return Job{}, err
	}
	job, err := decodeRecord(id, data)
	if err != nil {
		return Job{}, err
	}
	return withOutputSize(job)
}

// withOutputSize fills in how much output the job has, or that its output
// file is gone.
func withOutputSize(job Job) (Job, error) {
	info, err := os.Stat(job.OutputPath)
	if errors.Is(err, os.ErrNotExist) {
		job.OutputGone = true
		return job, nil
	}
	if err != nil {
		return Job{}, fmt.Errorf("job %s output: %w", job.ID, err)
	}
	job.OutputBytes = info.Size()
	return job, nil
}

// result is the job with its output: beginning and end once it ended, the
// end while it runs.
func (j *jobs) result(id string, maxBytes int) (JobResult, error) {
	job, err := j.job(id)
	if err != nil {
		return JobResult{}, err
	}
	if job.OutputGone {
		return JobResult{Job: job}, nil
	}
	text, truncated, err := outputExcerpt(job, maxBytes)
	if err != nil {
		return JobResult{}, err
	}
	return JobResult{Job: job, Output: text, OutputTruncated: truncated}, nil
}

// list returns the newest jobs of thread first.
func (j *jobs) list(thread string) ([]Job, error) {
	records, err := j.records()
	if err != nil {
		return nil, err
	}
	var all []Job
	for _, job := range records {
		if job.Thread == thread {
			all = append(all, job)
		}
	}
	slices.SortFunc(all, func(a, b Job) int { return b.StartedAt.Compare(a.StartedAt) })
	if len(all) > maxListedJobs {
		all = all[:maxListedJobs]
	}
	for i := range all {
		if all[i], err = withOutputSize(all[i]); err != nil {
			return nil, err
		}
	}
	return all, nil
}

// read returns up to limit bytes of a job's output from offset, ending on a
// whole UTF-8 character.
func (j *jobs) read(id string, offset int64, limit int) (JobOutput, error) {
	job, err := j.job(id)
	if err != nil {
		return JobOutput{}, err
	}
	if job.OutputGone {
		return JobOutput{}, fmt.Errorf("job %s's output file %s is gone", id, job.OutputPath)
	}
	if offset < 0 || offset > job.OutputBytes {
		return JobOutput{}, fmt.Errorf("offset %d is outside the job's %d bytes of output", offset, job.OutputBytes)
	}
	if limit < 1 || limit > MaxJobReadBytes {
		return JobOutput{}, fmt.Errorf("limit must be between 1 and %d", MaxJobReadBytes)
	}
	buf, err := readAt(job.OutputPath, offset, limit)
	if err != nil {
		return JobOutput{}, err
	}
	whole := wholeRunes(buf, offset+int64(len(buf)) < job.OutputBytes)
	return JobOutput{Job: job, Offset: offset, NextOffset: offset + int64(len(whole)), Text: strings.ToValidUTF8(string(whole), "�")}, nil
}

// find searches a job's output for text from offset to its current end,
// reading it in chunks that overlap by one byte less than the text.
func (j *jobs) find(id, text string, offset int64) (JobFind, error) {
	if text == "" || len(text) > MaxJobFindText {
		return JobFind{}, fmt.Errorf("text must be 1 to %d bytes", MaxJobFindText)
	}
	job, err := j.job(id)
	if err != nil {
		return JobFind{}, err
	}
	if job.OutputGone {
		return JobFind{}, fmt.Errorf("job %s's output file %s is gone", id, job.OutputPath)
	}
	if offset < 0 || offset > job.OutputBytes {
		return JobFind{}, fmt.Errorf("offset %d is outside the job's %d bytes of output", offset, job.OutputBytes)
	}
	f, err := os.Open(job.OutputPath)
	if err != nil {
		return JobFind{}, err
	}
	defer f.Close()
	want, overlap := []byte(text), int64(len(text)-1)
	buf := make([]byte, 1<<20+len(want))
	for pos := offset; pos < job.OutputBytes; {
		n := min(int64(len(buf)), job.OutputBytes-pos)
		got, err := f.ReadAt(buf[:n], pos)
		if err != nil && !errors.Is(err, io.EOF) {
			return JobFind{}, err
		}
		if i := bytes.Index(buf[:got], want); i >= 0 {
			return JobFind{Job: job, Found: true, NextOffset: pos + int64(i+len(want))}, nil
		}
		if int64(got) < n || pos+n >= job.OutputBytes {
			break
		}
		pos += n - overlap
	}
	return JobFind{Job: job, NextOffset: max(offset, job.OutputBytes-overlap)}, nil
}

func (j *jobs) records() ([]Job, error) {
	entries, err := os.ReadDir(j.dir)
	if err != nil {
		return nil, fmt.Errorf("list jobs: %w", err)
	}
	var out []Job
	for _, entry := range entries {
		if !entry.IsDir() || !validJobID(entry.Name()) {
			continue
		}
		data, err := os.ReadFile(filepath.Join(j.dir, entry.Name(), "job.json"))
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return nil, err
		}
		job, err := decodeRecord(entry.Name(), data)
		if err != nil {
			return nil, err
		}
		out = append(out, job)
	}
	return out, nil
}

// decodeRecord reads the record kept in the directory of job id. A record
// names its own job: save and prune build paths from the id, and a command
// the agent runs can rewrite the record.
func decodeRecord(id string, data []byte) (Job, error) {
	var job Job
	if err := json.Unmarshal(data, &job); err != nil {
		return Job{}, fmt.Errorf("job %s record: %w", id, err)
	}
	if job.ID != id {
		return Job{}, fmt.Errorf("job %s record names job %q", id, job.ID)
	}
	return job, nil
}

// save writes the job's record whole, in place of the old one.
func (j *jobs) save(job Job) error {
	job.OutputBytes = 0
	data, err := json.Marshal(job)
	if err != nil {
		return err
	}
	path := filepath.Join(j.dir, job.ID, "job.json")
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, data, 0o600); err != nil {
		return fmt.Errorf("record job %s: %w", job.ID, err)
	}
	if err := os.Rename(tmp, path); err != nil {
		return fmt.Errorf("record job %s: %w", job.ID, err)
	}
	return nil
}

// prune removes the jobs that ended more than jobRetention before now.
func (j *jobs) prune(now time.Time) error {
	all, err := j.records()
	if err != nil {
		return err
	}
	var errs []error
	for _, job := range all {
		if job.EndedAt != nil && now.Sub(*job.EndedAt) > jobRetention {
			errs = append(errs, os.RemoveAll(filepath.Join(j.dir, job.ID)))
		}
	}
	return errors.Join(errs...)
}

func newJobID() (string, error) {
	var b [4]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", fmt.Errorf("job id: %w", err)
	}
	return "job-" + hex.EncodeToString(b[:]), nil
}

func validJobID(id string) bool {
	rest, ok := strings.CutPrefix(id, "job-")
	if !ok || len(rest) != 8 {
		return false
	}
	_, err := hex.DecodeString(rest)
	return err == nil
}

// outputExcerpt is up to maxBytes of a job's output: its beginning and end
// once it ended, its end while it runs, with the omission said in place.
func outputExcerpt(job Job, maxBytes int) (string, bool, error) {
	size := job.OutputBytes
	if size <= int64(maxBytes) {
		buf, err := readAt(job.OutputPath, 0, int(size))
		return strings.ToValidUTF8(string(buf), "�"), false, err
	}
	if job.State == JobRunning {
		tail, err := readAt(job.OutputPath, size-int64(maxBytes), maxBytes)
		if err != nil {
			return "", false, err
		}
		tail = trimLeadingPartialRune(tail)
		return fmt.Sprintf("[%d earlier bytes; read them with job output or from %s]\n", size-int64(len(tail)), job.OutputPath) +
			strings.ToValidUTF8(string(tail), "�"), true, nil
	}
	half := maxBytes / 2
	head, err := readAt(job.OutputPath, 0, half)
	if err != nil {
		return "", false, err
	}
	tail, err := readAt(job.OutputPath, size-int64(half), half)
	if err != nil {
		return "", false, err
	}
	head, tail = wholeRunes(head, true), trimLeadingPartialRune(tail)
	omitted := size - int64(len(head)) - int64(len(tail))
	return strings.ToValidUTF8(string(head), "�") +
		fmt.Sprintf("\n[%d bytes omitted; read them with job output from offset %d or from %s]\n", omitted, len(head), job.OutputPath) +
		strings.ToValidUTF8(string(tail), "�"), true, nil
}

func readAt(path string, offset int64, n int) ([]byte, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	buf := make([]byte, n)
	got, err := f.ReadAt(buf, offset)
	if err != nil && !errors.Is(err, io.EOF) {
		return nil, err
	}
	return buf[:got], nil
}

// wholeRunes drops a UTF-8 character cut at the end of buf when more follows.
func wholeRunes(buf []byte, more bool) []byte {
	if !more {
		return buf
	}
	for i := len(buf) - 1; i >= 0 && i >= len(buf)-utf8.UTFMax; i-- {
		if utf8.RuneStart(buf[i]) {
			if !utf8.FullRune(buf[i:]) {
				return buf[:i]
			}
			break
		}
	}
	return buf
}

func trimLeadingPartialRune(buf []byte) []byte {
	for i := 0; i < len(buf) && i < utf8.UTFMax; i++ {
		if utf8.RuneStart(buf[i]) {
			return buf[i:]
		}
	}
	return buf
}

// cappedFile writes to file up to limit bytes and counts the rest.
type cappedFile struct {
	file  *os.File
	limit int64

	mu      sync.Mutex
	written int64
	over    int64
}

func (c *cappedFile) Write(p []byte) (int, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	room := c.limit - c.written
	if room <= 0 {
		c.over += int64(len(p))
		return len(p), nil
	}
	keep := p
	if int64(len(keep)) > room {
		keep = keep[:room]
		c.over += int64(len(p)) - room
	}
	n, err := c.file.Write(keep)
	c.written += int64(n)
	if err != nil {
		return n, err
	}
	return len(p), nil
}

func (c *cappedFile) dropped() int64 {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.over
}

// StartJob starts a command as a job and waits up to req.WaitSeconds for it.
func (h *Host) StartJob(ctx context.Context, req JobStartRequest) (JobResult, error) {
	switch {
	case strings.TrimSpace(req.Command) == "":
		return JobResult{}, errors.New("command is required")
	case req.WaitSeconds < 0 || req.WaitSeconds > MaxJobWaitSeconds:
		return JobResult{}, fmt.Errorf("wait_seconds must be between 0 and %d", MaxJobWaitSeconds)
	case req.MaxOutputBytes < 2 || req.MaxOutputBytes > MaxOutputBytes:
		return JobResult{}, fmt.Errorf("max_output_bytes must be between 2 and %d", MaxOutputBytes)
	}
	return h.jobs.start(ctx, req, h.resolve(req.Dir), h.ChildEnv(nil))
}

// Jobs lists the newest jobs of a thread first.
func (h *Host) Jobs(_ context.Context, thread string) ([]Job, error) {
	return h.jobs.list(thread)
}

// Job reads a job's record; an id that names no job is ErrJobNotFound.
func (h *Host) Job(_ context.Context, id string) (Job, error) {
	return h.jobs.job(id)
}

// JobOutput reads up to limit bytes of a job's output from offset.
func (h *Host) JobOutput(_ context.Context, id string, offset int64, limit int) (JobOutput, error) {
	return h.jobs.read(id, offset, limit)
}

// FindJobOutput searches a job's output for text from offset on.
func (h *Host) FindJobOutput(_ context.Context, id, text string, offset int64) (JobFind, error) {
	return h.jobs.find(id, text, offset)
}

// StopJob stops a running job; a job that ended comes back as it is.
func (h *Host) StopJob(_ context.Context, id string) (Job, error) {
	if _, err := h.jobs.job(id); err != nil {
		return Job{}, err
	}
	h.jobs.stop(id, "stopped on request")
	return h.jobs.job(id)
}
