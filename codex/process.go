package codex

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/exec"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/ycvk/acorn/config"
	"github.com/ycvk/acorn/core"
	"github.com/ycvk/acorn/local"
)

const (
	// stopGrace is how long a turn asked to interrupt gets before its process
	// group is killed.
	stopGrace = 5 * time.Second
	// exitGrace is how long a process gets to exit once stdin closes.
	exitGrace = 10 * time.Second
	// stderrTail bounds the stderr excerpt attached to process failures.
	stderrTail = 2000
	// pipeGrace bounds waiting for stdout EOF after process exit.
	pipeGrace = 2 * time.Second
	// maxLine is the longest JSON-RPC line accepted from codex app-server.
	maxLine = 64 << 20
	// minVersion is the oldest Codex CLI version the driver speaks to.
	minVersion = "0.180.0"
	// mcpWait is how long a mounted HTTP MCP server gets to report connected.
	mcpWait = 10 * time.Second
)

type state int

const (
	starting state = iota
	idle
	attached
)

type queueItem struct {
	msg    rpcMessage
	exited bool
}

type rpcReply struct {
	result json.RawMessage
	err    error
}

// process is one codex app-server subprocess running in its own process group
// for a single Acorn thread.
type process struct {
	agent  config.AgentConfig
	thread core.AgentThread
	mount  core.AgentMount
	// proven names the mounted MCP servers verified via mcpServerStatus/list
	// against their mounted HTTP URL and non-plugin registration.
	proven []string

	cmd     *exec.Cmd
	stdin   io.WriteCloser
	stderr  *tailBuffer
	exited  chan struct{}
	exitErr error
	version string
	models  []modelInfo

	writeMu sync.Mutex

	mu         sync.Mutex
	state      state
	queue      []queueItem
	wake       chan struct{}
	replies    map[string]chan rpcReply
	nextID     int
	session    string
	confirmed  bool
	activeTurn string
	run        *core.AgentRun
	runChanged chan struct{}
	lastUsed   time.Time
	idleTimer  *time.Timer
	gone       bool
}

func newProcess(agent config.AgentConfig, thread core.AgentThread) *process {
	return &process{
		agent:      agent,
		thread:     thread,
		state:      starting,
		wake:       make(chan struct{}, 1),
		replies:    map[string]chan rpcReply{},
		runChanged: make(chan struct{}),
		exited:     make(chan struct{}),
		lastUsed:   time.Now(),
	}
}

func (p *process) start(ctx context.Context, env []string, handle func(*process, rpcMessage)) error {
	args := append(append([]string{}, p.agent.Command[1:]...), "app-server", "--listen", "stdio://")
	cmd := exec.CommandContext(context.WithoutCancel(ctx), p.agent.Command[0], args...)
	cmd.Dir = p.thread.WorkDir
	cmd.Env = env
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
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

func (p *process) read(stdout io.Reader, handle func(*process, rpcMessage)) {
	scanner := bufio.NewScanner(stdout)
	scanner.Buffer(make([]byte, 64<<10), maxLine)
	for scanner.Scan() {
		line := scanner.Bytes()
		if len(strings.TrimSpace(string(line))) == 0 {
			continue
		}
		msg, err := decodeMessage(line)
		if err != nil {
			p.fail(err)
			return
		}
		if msg.isResponse() {
			p.deliverResponse(msg)
			continue
		}
		handle(p, msg)
	}
	if err := scanner.Err(); err != nil && !errors.Is(err, os.ErrClosed) {
		p.fail(err)
	}
}

func (p *process) fail(err error) {
	p.stderr.add("\n" + err.Error())
	if killErr := p.kill(); killErr != nil {
		slog.Error("kill Codex after its output went wrong", "agent", p.agent.Name, "error", killErr)
	}
}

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
		ch <- rpcReply{err: errors.New("the agent exited before it answered")}
		delete(p.replies, id)
	}
	p.queue = append(p.queue, queueItem{exited: true})
	p.signal()
	p.changed()
	p.mu.Unlock()
	close(p.exited)
	if p.mount.Release != nil {
		p.mount.Release()
	}
}

func (p *process) signal() {
	select {
	case p.wake <- struct{}{}:
	default:
	}
}

func (p *process) changed() {
	close(p.runChanged)
	p.runChanged = make(chan struct{})
}

func (p *process) push(msg rpcMessage) {
	p.queue = append(p.queue, queueItem{msg: msg})
	p.signal()
}

func (p *process) take() []queueItem {
	p.mu.Lock()
	defer p.mu.Unlock()
	items := p.queue
	p.queue = nil
	return items
}

func (p *process) putBack(items []queueItem) {
	if len(items) == 0 {
		return
	}
	p.mu.Lock()
	p.queue = append(items, p.queue...)
	p.signal()
	p.mu.Unlock()
}

func (p *process) isExited() bool {
	select {
	case <-p.exited:
		return true
	default:
		return false
	}
}

func (p *process) currentRun(ctx context.Context) (core.AgentRun, bool, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.run != nil {
		return *p.run, true, nil
	}
	return core.AgentRun{}, false, nil
}

func (p *process) write(v any) error {
	line, err := json.Marshal(v)
	if err != nil {
		return err
	}
	line = append(line, '\n')
	p.writeMu.Lock()
	defer p.writeMu.Unlock()
	if p.stdin == nil {
		return errors.New("the agent input is closed")
	}
	_, err = p.stdin.Write(line)
	return err
}

func (p *process) call(ctx context.Context, method string, params any) (json.RawMessage, error) {
	ch := make(chan rpcReply, 1)
	p.mu.Lock()
	if p.isExited() {
		p.mu.Unlock()
		return nil, errors.New("the agent exited before it answered")
	}
	p.nextID++
	id := p.nextID
	key := strconv.Itoa(id)
	p.replies[key] = ch
	p.mu.Unlock()

	req := map[string]any{"jsonrpc": "2.0", "id": id, "method": method}
	if params != nil {
		req["params"] = params
	}
	if err := p.write(req); err != nil {
		p.mu.Lock()
		delete(p.replies, key)
		p.mu.Unlock()
		return nil, err
	}
	select {
	case r := <-ch:
		return r.result, r.err
	case <-ctx.Done():
		p.mu.Lock()
		delete(p.replies, key)
		p.mu.Unlock()
		return nil, context.Cause(ctx)
	}
}

func (p *process) notify(method string, params any) error {
	msg := map[string]any{"jsonrpc": "2.0", "method": method}
	if params != nil {
		msg["params"] = params
	}
	return p.write(msg)
}

func (p *process) respond(rawID json.RawMessage, result any) error {
	return p.write(map[string]any{
		"jsonrpc": "2.0",
		"id":      rawID,
		"result":  result,
	})
}

func (p *process) respondError(rawID json.RawMessage, code int, message string) error {
	return p.write(map[string]any{
		"jsonrpc": "2.0",
		"id":      rawID,
		"error": map[string]any{
			"code":    code,
			"message": message,
		},
	})
}

func (p *process) deliverResponse(msg rpcMessage) {
	key := idKey(msg.ID)
	p.mu.Lock()
	ch, ok := p.replies[key]
	if ok {
		delete(p.replies, key)
	}
	p.mu.Unlock()
	if !ok {
		return
	}
	if msg.Error != nil {
		ch <- rpcReply{err: msg.Error}
		return
	}
	ch <- rpcReply{result: msg.Result}
}

// handshake runs initialize + initialized + model/list and checks the minimum
// supported Codex version.
func (p *process) handshake(ctx context.Context) error {
	body, err := p.call(ctx, "initialize", map[string]any{
		"clientInfo":   map[string]any{"name": "acorn", "version": "0.1.0"},
		"capabilities": map[string]any{"experimentalApi": true},
	})
	if err != nil {
		return fmt.Errorf("agent %s failed initialize: %w", p.agent.Name, err)
	}
	var init initializeResult
	if err := json.Unmarshal(body, &init); err != nil {
		return fmt.Errorf("agent %s answered initialize with what the kernel cannot read: %w", p.agent.Name, err)
	}
	ver := parseUserAgentVersion(init.UserAgent)
	if olderThan(ver, minVersion) {
		return fmt.Errorf("agent %s is Codex %q, older than %s, the oldest the kernel speaks to: update it", p.agent.Name, ver, minVersion)
	}
	p.version = ver
	if err := p.notify("initialized", nil); err != nil {
		return fmt.Errorf("agent %s failed initialized notification: %w", p.agent.Name, err)
	}
	models, err := p.listModels(ctx)
	if err != nil {
		return err
	}
	p.models = models
	return nil
}

func (p *process) listModels(ctx context.Context) ([]modelInfo, error) {
	var all []modelInfo
	cursor := ""
	for {
		params := map[string]any{}
		if cursor != "" {
			params["cursor"] = cursor
		}
		body, err := p.call(ctx, "model/list", params)
		if err != nil {
			return nil, fmt.Errorf("agent %s failed model/list: %w", p.agent.Name, err)
		}
		var page modelListResult
		if err := json.Unmarshal(body, &page); err != nil {
			return nil, fmt.Errorf("agent %s answered model/list with what the kernel cannot read: %w", p.agent.Name, err)
		}
		all = append(all, page.Data...)
		if page.NextCursor == "" || page.NextCursor == cursor {
			return all, nil
		}
		cursor = page.NextCursor
	}
}

// verifyMCP polls mcpServerStatus/list until every server mounted into this
// process reports connected at its mounted HTTP URL without plugin shadowing.
func (p *process) verifyMCP(ctx context.Context, threadID string, mounted []core.AgentMCPServer) ([]string, error) {
	deadline := time.Now().Add(mcpWait)
	for {
		statuses, err := p.listMCPStatus(ctx, threadID)
		if err != nil {
			return nil, err
		}
		var proven []string
		pending := ""
		for _, server := range mounted {
			i := slices.IndexFunc(statuses, func(s mcpServerStatus) bool { return s.Name == server.Name })
			if i < 0 {
				pending = server.Name
				continue
			}
			got := statuses[i]
			if got.PluginID != "" || got.HTTPURL != server.URL {
				continue
			}
			switch got.RuntimeStatus {
			case "connected":
				proven = append(proven, server.Name)
			case "notStarted", "starting", "":
				pending = server.Name
			default:
				reason := got.RuntimeStatus
				if got.ToolsError != "" {
					reason += ": " + got.ToolsError
				}
				return nil, fmt.Errorf("agent %s could not connect to the MCP server %s: %s", p.agent.Name, server.Name, reason)
			}
		}
		if pending == "" {
			return proven, nil
		}
		if time.Now().After(deadline) {
			return nil, fmt.Errorf("agent %s did not connect to the MCP server %s within %s", p.agent.Name, pending, mcpWait)
		}
		select {
		case <-time.After(150 * time.Millisecond):
		case <-ctx.Done():
			return nil, context.Cause(ctx)
		}
	}
}

func (p *process) listMCPStatus(ctx context.Context, threadID string) ([]mcpServerStatus, error) {
	var all []mcpServerStatus
	cursor := ""
	for {
		params := map[string]any{"threadId": threadID}
		if cursor != "" {
			params["cursor"] = cursor
		}
		body, err := p.call(ctx, "mcpServerStatus/list", params)
		if err != nil {
			return nil, fmt.Errorf("agent %s failed mcpServerStatus/list: %w", p.agent.Name, err)
		}
		var page mcpServerStatusListResult
		if err := json.Unmarshal(body, &page); err != nil {
			return nil, fmt.Errorf("agent %s answered mcpServerStatus/list with what the kernel cannot read: %w", p.agent.Name, err)
		}
		all = append(all, page.Data...)
		if page.NextCursor == "" || page.NextCursor == cursor {
			return all, nil
		}
		cursor = page.NextCursor
	}
}

func (p *process) close(grace time.Duration) error {
	p.writeMu.Lock()
	stdin := p.stdin
	p.stdin = nil
	p.writeMu.Unlock()
	if stdin != nil {
		_ = stdin.Close()
	}
	select {
	case <-p.exited:
		return nil
	case <-time.After(grace):
	}
	killErr := p.kill()
	<-p.exited
	return killErr
}

func (p *process) kill() error {
	p.mu.Lock()
	cmd := p.cmd
	p.mu.Unlock()
	if cmd == nil || cmd.Process == nil {
		return nil
	}
	err := syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
	if errors.Is(err, syscall.ESRCH) {
		return nil
	}
	return err
}

func (p *process) explain(err error) error {
	if err == nil {
		return nil
	}
	var parts []string
	if p.isExited() && p.exitErr != nil {
		parts = append(parts, p.exitErr.Error())
	}
	if p.stderr != nil {
		if tail := strings.TrimSpace(p.stderr.String()); tail != "" {
			parts = append(parts, tail)
		}
	}
	if len(parts) == 0 {
		return err
	}
	return fmt.Errorf("%w (%s)", err, strings.Join(parts, "; "))
}

func (p *process) explainIfExited(err error) error {
	if err == nil || !p.isExited() {
		return err
	}
	return p.explain(err)
}

type tailBuffer struct {
	limit int
	mu    sync.Mutex
	buf   []byte
}

func (b *tailBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.buf = append(b.buf, p...)
	if len(b.buf) > b.limit {
		b.buf = append(b.buf[:0], b.buf[len(b.buf)-b.limit:]...)
	}
	return len(p), nil
}

func (b *tailBuffer) add(s string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.buf = append(b.buf, s...)
	if len(b.buf) > b.limit {
		b.buf = append(b.buf[:0], b.buf[len(b.buf)-b.limit:]...)
	}
}

func (b *tailBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return string(b.buf)
}
