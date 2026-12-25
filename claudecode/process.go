package claudecode

import (
	"bufio"
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/exec"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/ycvk/acorn/config"
	"github.com/ycvk/acorn/core"
	"github.com/ycvk/acorn/local"
)

const (
	// stopGrace is how long a process that is asked to stop gets to end its
	// turn before its process group is killed.
	stopGrace = 5 * time.Second
	// exitGrace is how long a process gets to exit once its input closes.
	exitGrace = 10 * time.Second
	// stderrTail is how much of Claude Code's standard error a failure quotes.
	stderrTail = 2000
	// pipeGrace is how long the driver waits for Claude Code's output to end
	// once it exited.
	pipeGrace = 2 * time.Second
	// maxLine is the longest line Claude Code may write.
	maxLine = 64 << 20
)

// state is where a process stands.
type state int

const (
	// starting: the driver is starting the process for a turn.
	starting state = iota
	// idle: no turn runs and Claude Code waits for input.
	idle
	// attached: a run's turn reads what the process writes.
	attached
	// unattached: Claude Code runs a turn it started on its own, which no
	// run reads yet; what it writes waits in the queue.
	unattached
)

// item is what the reader hands the turn: a frame, or the end of the process.
type item struct {
	frame  frame
	exited bool
}

// reply answers a control request the driver sent.
type reply struct {
	response json.RawMessage
	err      error
}

// process is Claude Code running for a thread, in a process group of its own
// so that killing it ends what it started.
type process struct {
	agent  config.AgentConfig
	thread core.AgentThread
	mount  core.AgentMount
	// proven names the mounted servers Claude Code reported as the ones the
	// driver mounted.
	proven []string

	cmd    *exec.Cmd
	stdin  io.WriteCloser
	stderr *tailBuffer
	// exited is closed once the process exited and its output is read.
	exited  chan struct{}
	exitErr error
	version string
	models  []model

	writeMu sync.Mutex

	// settling has one caller at a time set the session.
	settling sync.Mutex

	mu    sync.Mutex
	state state
	queue []item
	// wake signals the attached turn that the queue has items.
	wake    chan struct{}
	replies map[string]chan reply
	nextID  int
	// session is the Claude Code session the process runs; confirmed says
	// the thread recorded it.
	session   string
	confirmed bool
	// model and effort are what the driver set, empty before it set one;
	// mode is the permission mode Claude Code reports.
	model  string
	effort string
	mode   string
	// windows are the context windows of the models the session used, as the
	// last result reported them.
	windows map[string]int64
	// run is the run whose turn reads the process; runChanged is closed and
	// replaced when it changes or a turn of its own ends.
	run        *core.AgentRun
	runChanged chan struct{}
	// summary is what the last task notification said while the process was
	// idle; turnEnded says the unattached turn ended.
	summary   string
	turnEnded bool
	lastUsed  time.Time
	idleTimer *time.Timer
	// gone says the process left the driver's processes.
	gone bool
}

// model is a model Claude Code offers.
type model struct {
	Value       string `json:"value"`
	DisplayName string `json:"displayName"`
	Description string `json:"description"`
	// Resolved is the model Value stands for now, as default does for one.
	Resolved string   `json:"resolvedModel"`
	Efforts  []string `json:"supportedEffortLevels"`
}

func newProcess(agent config.AgentConfig, thread core.AgentThread) *process {
	return &process{
		agent:      agent,
		thread:     thread,
		state:      starting,
		wake:       make(chan struct{}, 1),
		replies:    map[string]chan reply{},
		runChanged: make(chan struct{}),
		exited:     make(chan struct{}),
		lastUsed:   time.Now(),
	}
}

// start starts Claude Code with args in the thread's directory; ctx ending
// does not end it. Frames go to handle while the reader runs.
func (p *process) start(ctx context.Context, args, env []string, handle func(*process, frame)) error {
	cmd := exec.CommandContext(context.WithoutCancel(ctx), p.agent.Command[0], append(append([]string{}, p.agent.Command[1:]...), args...)...)
	cmd.Dir = p.thread.WorkDir
	cmd.Env = env
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	// Processes Claude Code leaves behind may hold its standard error open.
	cmd.WaitDelay = pipeGrace
	p.stderr = &tailBuffer{limit: stderrTail}
	cmd.Stderr = p.stderr
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return err
	}
	stdout, out, err := os.Pipe()
	if err != nil {
		return err
	}
	cmd.Stdout = out
	err = local.StartYielding(cmd)
	if closeErr := out.Close(); closeErr != nil && err == nil {
		err = closeErr
	}
	if err != nil {
		return errors.Join(fmt.Errorf("start agent %s: %w", p.agent.Name, err), stdout.Close())
	}
	p.mu.Lock()
	p.cmd, p.stdin = cmd, stdin
	p.mu.Unlock()
	read := make(chan struct{})
	go func() {
		defer close(read)
		p.read(stdout, handle)
	}()
	go p.wait(stdout, read)
	return nil
}

// read reads Claude Code's output until it ends and hands the frames to
// handle, but for the answers to the driver's control requests. A line it
// cannot read kills the process, which can no longer go on.
func (p *process) read(stdout io.Reader, handle func(*process, frame)) {
	scanner := bufio.NewScanner(stdout)
	scanner.Buffer(make([]byte, 64<<10), maxLine)
	for scanner.Scan() {
		line := scanner.Bytes()
		if len(strings.TrimSpace(string(line))) == 0 {
			continue
		}
		f, err := decodeFrame(line)
		if err != nil {
			p.fail(err)
			return
		}
		if f.Type == "control_response" && f.Response != nil {
			p.answer(*f.Response)
			continue
		}
		handle(p, f)
	}
	if err := scanner.Err(); err != nil && !errors.Is(err, os.ErrClosed) {
		p.fail(err)
	}
}

// fail ends a process whose output went wrong, noting why with its standard
// error.
func (p *process) fail(err error) {
	p.stderr.add("\n" + err.Error())
	if err := p.kill(); err != nil {
		slog.Error("kill Claude Code after its output went wrong", "agent", p.agent.Name, "error", err)
	}
}

// wait waits for the process to exit and its output to be read, closing the
// output when processes it left behind hold it open; then it fails the
// requests still waiting, queues the process's end and releases the mount.
func (p *process) wait(stdout *os.File, read <-chan struct{}) {
	err := p.cmd.Wait()
	select {
	case <-read:
	case <-time.After(pipeGrace):
		_ = stdout.Close()
		<-read
	}
	_ = stdout.Close()
	p.mu.Lock()
	p.exitErr = err
	for id, ch := range p.replies {
		ch <- reply{err: errors.New("the agent exited before it answered")}
		delete(p.replies, id)
	}
	p.queue = append(p.queue, item{exited: true})
	p.signal()
	p.changed()
	p.mu.Unlock()
	close(p.exited)
	if p.mount.Release != nil {
		p.mount.Release()
	}
}

// signal wakes the turn that reads the queue; callers hold p.mu.
func (p *process) signal() {
	select {
	case p.wake <- struct{}{}:
	default:
	}
}

// push queues f for the turn; callers hold p.mu.
func (p *process) push(f frame) {
	p.queue = append(p.queue, item{frame: f})
	p.signal()
}

// take takes what the queue holds.
func (p *process) take() []item {
	p.mu.Lock()
	defer p.mu.Unlock()
	items := p.queue
	p.queue = nil
	return items
}

// putBack returns items a turn did not read to the front of the queue.
func (p *process) putBack(items []item) {
	if len(items) == 0 {
		return
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	p.queue = append(items, p.queue...)
	p.signal()
}

func (p *process) answer(r controlResponse) {
	p.mu.Lock()
	ch, ok := p.replies[r.RequestID]
	delete(p.replies, r.RequestID)
	p.mu.Unlock()
	if !ok {
		return
	}
	if r.Subtype != "success" {
		ch <- reply{err: fmt.Errorf("the agent refused it: %s", r.Error)}
		return
	}
	ch <- reply{response: r.Response}
}

// request sends a control request and waits for its answer, or for ctx to
// end.
func (p *process) request(ctx context.Context, subtype string, fields map[string]any) (json.RawMessage, error) {
	body := map[string]any{"subtype": subtype}
	for k, v := range fields {
		body[k] = v
	}
	ch := make(chan reply, 1)
	p.mu.Lock()
	p.nextID++
	id := fmt.Sprintf("acorn_%d", p.nextID)
	p.replies[id] = ch
	p.mu.Unlock()
	if err := p.write(map[string]any{"type": "control_request", "request_id": id, "request": body}); err != nil {
		p.mu.Lock()
		delete(p.replies, id)
		p.mu.Unlock()
		return nil, err
	}
	select {
	case r := <-ch:
		if r.err != nil {
			return nil, fmt.Errorf("agent %s failed %s: %w", p.agent.Name, subtype, r.err)
		}
		return r.response, nil
	case <-ctx.Done():
		p.mu.Lock()
		delete(p.replies, id)
		p.mu.Unlock()
		return nil, context.Cause(ctx)
	}
}

// respond answers a control request Claude Code sent.
func (p *process) respond(requestID string, response any) error {
	return p.write(map[string]any{"type": "control_response", "response": map[string]any{
		"subtype": "success", "request_id": requestID, "response": response,
	}})
}

// refuse answers a control request Claude Code sent with an error.
func (p *process) refuse(requestID, reason string) error {
	return p.write(map[string]any{"type": "control_response", "response": map[string]any{
		"subtype": "error", "request_id": requestID, "error": reason,
	}})
}

// write writes one line to Claude Code's input.
func (p *process) write(v any) error {
	line, err := json.Marshal(v)
	if err != nil {
		return err
	}
	p.writeMu.Lock()
	defer p.writeMu.Unlock()
	if _, err := p.stdin.Write(append(line, '\n')); err != nil {
		return fmt.Errorf("write to agent %s: %w", p.agent.Name, err)
	}
	return nil
}

// readNext is the priority of a message sent during a turn: Claude Code
// reads it with the results of the calls it is making.
const readNext = "next"

// sendMessage writes the owner's message with its images under a new id,
// with the priority unless it is empty, and returns the id. Claude Code
// makes images smaller where the model needs it.
func (p *process) sendMessage(text string, images []core.AgentImage, priority string) (string, error) {
	id, err := newUUID()
	if err != nil {
		return "", err
	}
	var content any = text
	if len(images) > 0 {
		blocks := []any{map[string]any{"type": "text", "text": text}}
		for _, image := range images {
			blocks = append(blocks, map[string]any{"type": "image", "source": map[string]any{"type": "base64", "media_type": image.MIME, "data": image.Data}})
		}
		content = blocks
	}
	line := map[string]any{
		"type":               "user",
		"message":            map[string]any{"role": "user", "content": content},
		"parent_tool_use_id": nil,
		"uuid":               id,
	}
	if priority != "" {
		line["priority"] = priority
	}
	return id, p.write(line)
}

// interrupt asks Claude Code to stop its turn and to drop the messages it
// has not read, which it would otherwise go on with.
func (p *process) interrupt(ctx context.Context) error {
	_, err := p.request(ctx, "interrupt", map[string]any{"cancel_queued": true})
	return err
}

// kill ends the process group; a group already gone is ended.
func (p *process) kill() error {
	if err := syscall.Kill(-p.cmd.Process.Pid, syscall.SIGKILL); err != nil && !errors.Is(err, syscall.ESRCH) {
		return fmt.Errorf("kill the agent's processes: %w", err)
	}
	return nil
}

// isExited reports whether the process exited.
func (p *process) isExited() bool {
	select {
	case <-p.exited:
		return true
	default:
		return false
	}
}

// close closes Claude Code's input and waits grace for it to exit, killing
// it when it does not.
func (p *process) close(grace time.Duration) error {
	p.writeMu.Lock()
	err := p.stdin.Close()
	p.writeMu.Unlock()
	if err != nil && !errors.Is(err, io.ErrClosedPipe) {
		slog.Debug("close Claude Code's input", "error", err)
	}
	select {
	case <-p.exited:
		return nil
	case <-time.After(grace):
	}
	if err := p.kill(); err != nil {
		return err
	}
	<-p.exited
	return nil
}

// explain adds to a failed turn how the process ended, when it did, and the
// last of what it wrote to standard error, after a blank line, so the
// failure's first line is why the turn failed.
func (p *process) explain(turnErr error) error {
	var notes []string
	if p.isExited() {
		p.mu.Lock()
		exitErr := p.exitErr
		p.mu.Unlock()
		if exitErr != nil {
			notes = append(notes, "the agent exited: "+exitErr.Error())
		}
	}
	if tail := strings.TrimSpace(p.stderr.String()); tail != "" {
		notes = append(notes, "its last output:\n"+tail)
	}
	if len(notes) == 0 {
		return turnErr
	}
	return fmt.Errorf("%w\n\n%s", turnErr, strings.Join(notes, "\n"))
}

// explainIfExited explains a failure by how the process ended when it did.
func (p *process) explainIfExited(err error) error {
	if p.isExited() {
		return p.explain(err)
	}
	return err
}

// currentRun is the run the process works for now: the run whose turn reads
// it, or, while Claude Code runs a turn it started on its own, the run the
// kernel opens for that turn once it does.
func (p *process) currentRun(ctx context.Context) (core.AgentRun, bool, error) {
	for {
		p.mu.Lock()
		run, waiting, changed := p.run, p.state == unattached && !p.turnEnded, p.runChanged
		p.mu.Unlock()
		switch {
		case run != nil:
			return *run, true, nil
		case !waiting:
			return core.AgentRun{}, false, nil
		}
		select {
		case <-changed:
		case <-p.exited:
			return core.AgentRun{}, false, nil
		case <-ctx.Done():
			return core.AgentRun{}, false, context.Cause(ctx)
		}
	}
}

// changed tells those waiting for the process's run that it may have
// changed; callers hold p.mu.
func (p *process) changed() {
	close(p.runChanged)
	p.runChanged = make(chan struct{})
}

// newUUID is a random UUID, version 4.
func newUUID() (string, error) {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", err
	}
	b[6] = b[6]&0x0f | 0x40
	b[8] = b[8]&0x3f | 0x80
	return fmt.Sprintf("%x-%x-%x-%x-%x", b[0:4], b[4:6], b[6:8], b[8:10], b[10:16]), nil
}

// tailBuffer keeps the last limit bytes written to it.
type tailBuffer struct {
	mu    sync.Mutex
	limit int
	buf   []byte
}

func (b *tailBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.keep(p)
	return len(p), nil
}

// add adds text, as a note of the driver's beside what the process wrote.
func (b *tailBuffer) add(text string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.keep([]byte(text))
}

// keep keeps p at the end; callers hold b.mu.
func (b *tailBuffer) keep(p []byte) {
	b.buf = append(b.buf, p...)
	if extra := len(b.buf) - b.limit; extra > 0 {
		b.buf = b.buf[extra:]
	}
}

func (b *tailBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return string(b.buf)
}
