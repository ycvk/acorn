package claudecode

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/ycvk/acorn/config"
	"github.com/ycvk/acorn/core"
)

const (
	// idleTimeout is how long a thread's process waits for its next turn
	// before it is closed.
	idleTimeout = 30 * time.Minute
	// processLimit is how many processes run at most; a new one replaces
	// the one idle the longest, or waits while all are in turns.
	processLimit = 8
	// openRetry is how often a turn Claude Code started on its own asks the
	// kernel for a run until it gets one.
	openRetry = time.Second
	// mcpWait is how long Claude Code gets to connect to the mounted MCP
	// servers as its process starts.
	mcpWait = 10 * time.Second
	// minVersion is the oldest Claude Code the driver speaks to: the one its
	// protocol was checked against.
	minVersion = "2.1.351"
	// ownTurnInput is the input of a run for a turn Claude Code started on
	// its own without saying why.
	ownTurnInput = "Claude Code started a turn on its own."
)

// Driver runs threads' turns through Claude Code, one process per thread
// that lives on between its turns.
type Driver struct {
	agents []config.AgentConfig
	env    func() []string
	mcp    core.AgentMCPProvider
	opener core.AgentTurnOpener
	idle   time.Duration
	limit  int
	retry  time.Duration

	mu     sync.Mutex
	procs  map[string]*process
	freed  chan struct{}
	closed bool
}

var _ core.AgentRunner = (*Driver)(nil)

// New runs the configured agents with the environment env gives, mounts into
// each process the servers mcp gives, a nil mcp mounting none, and asks
// opener for the runs of turns Claude Code starts on its own.
func New(agents []config.AgentConfig, env func() []string, mcp core.AgentMCPProvider, opener core.AgentTurnOpener) *Driver {
	return &Driver{
		agents: agents,
		env:    env,
		mcp:    mcp,
		opener: opener,
		idle:   idleTimeout,
		limit:  processLimit,
		retry:  openRetry,
		procs:  map[string]*process{},
		freed:  make(chan struct{}),
	}
}

func (d *Driver) agent(name string) (config.AgentConfig, bool) {
	for _, agent := range d.agents {
		if agent.Name == name {
			return agent, true
		}
	}
	return config.AgentConfig{}, false
}

// RunTurn runs the turn on the thread's process, starting one when the
// thread has none it can reuse, and reports what Claude Code does until it
// is idle after the turn. A turn ctx cancels asks Claude Code to stop and
// returns ctx's cause; a process that does not stop in time is killed.
func (d *Driver) RunTurn(ctx context.Context, turn core.AgentTurn, hooks core.AgentTurnHooks) error {
	agent, ok := d.agent(turn.Agent)
	if !ok {
		return fmt.Errorf("%w: the thread runs on %q, which the config no longer names", core.ErrUnknownAgent, turn.Agent)
	}
	if turn.WorkDir == "" {
		return errors.New("an agent's thread needs a working directory")
	}
	var key string
	if d.mcp != nil {
		var err error
		if key, err = d.mcp.MountKey(ctx, turn.Thread()); err != nil {
			return err
		}
	}
	p, joining, err := d.acquire(ctx, agent, turn, key, hooks)
	if err != nil {
		return err
	}
	t := newTurn(ctx, p, turn, hooks)
	t.joining = joining
	// The run's calls to the mounted servers end once it is stopped, before
	// Claude Code winds its turn down.
	runCtx, endRun := context.WithCancel(ctx)
	defer endRun()
	p.mu.Lock()
	p.run = &core.AgentRun{ID: turn.RunID, Done: runCtx.Done()}
	p.changed()
	p.mu.Unlock()
	defer d.detach(p)
	switch {
	case turn.Initiated:
		if p.confirmedSession() {
			if err := hooks.Prompting(); err != nil {
				t.abort(err)
			}
		}
	case !joining:
		if err := t.send(); err != nil {
			if ctx.Err() != nil {
				err = context.Cause(ctx)
			}
			return p.explainIfExited(err)
		}
	}
	t.loop(ctx)
	return t.finish(agent.Name)
}

// acquire gives the turn the thread's process: the one it has when that one
// runs the same agent, session and mount, else a new one, which replaces it.
// A turn the kernel opened for a turn Claude Code started on its own joins
// the process that started it. joining says the turn joins a turn of Claude
// Code's own, which is going or waits to be read.
func (d *Driver) acquire(ctx context.Context, agent config.AgentConfig, turn core.AgentTurn, key string, hooks core.AgentTurnHooks) (p *process, joining bool, err error) {
	for {
		d.mu.Lock()
		if d.closed {
			d.mu.Unlock()
			return nil, false, core.ErrShuttingDown
		}
		wait := d.freed
		if p := d.procs[turn.SessionID]; p != nil {
			p.mu.Lock()
			switch {
			case p.isExited():
				d.drop(p)
			case p.state == starting || p.state == attached:
				// A turn of the thread still has it, as one that is stopping.
				p.mu.Unlock()
				d.mu.Unlock()
				if err := waitFor(ctx, wait); err != nil {
					return nil, false, err
				}
				continue
			case turn.Initiated && p.state != unattached:
				p.mu.Unlock()
				d.mu.Unlock()
				return nil, false, fmt.Errorf("agent %s has no turn of its own waiting for a run in this thread", agent.Name)
			case turn.Initiated || p.reusable(agent, turn, key):
				joining = p.state == unattached
				p.state = attached
				p.lastUsed = time.Now()
				if p.idleTimer != nil {
					p.idleTimer.Stop()
				}
				p.mu.Unlock()
				d.mu.Unlock()
				return p, joining, nil
			default:
				d.drop(p)
				go closeProcess(p, exitGrace)
			}
			p.mu.Unlock()
		}
		if turn.Initiated {
			d.mu.Unlock()
			return nil, false, fmt.Errorf("agent %s exited before the kernel could record the turn it started on its own", agent.Name)
		}
		if len(d.procs) >= d.limit {
			victim := d.longestIdle()
			if victim == nil {
				d.mu.Unlock()
				if err := waitFor(ctx, wait); err != nil {
					return nil, false, err
				}
				continue
			}
			victim.mu.Lock()
			d.drop(victim)
			victim.mu.Unlock()
			go closeProcess(victim, exitGrace)
		}
		p := newProcess(agent, turn.Thread())
		d.procs[turn.SessionID] = p
		d.mu.Unlock()
		if err := d.startProcess(ctx, p, turn, hooks); err != nil {
			d.mu.Lock()
			p.mu.Lock()
			d.drop(p)
			p.mu.Unlock()
			d.mu.Unlock()
			return nil, false, err
		}
		p.mu.Lock()
		p.state = attached
		p.mu.Unlock()
		return p, false, nil
	}
}

// Settle sets the session of a thread whose turn runs now, and reports whether
// one does; the next turn of any other thread sets its session itself.
func (d *Driver) Settle(ctx context.Context, threadID string, settings core.AgentSettings) (bool, error) {
	d.mu.Lock()
	p := d.procs[threadID]
	d.mu.Unlock()
	if p == nil {
		return false, nil
	}
	p.mu.Lock()
	running := p.state == attached
	p.mu.Unlock()
	if !running {
		return false, nil
	}
	if err := p.settle(ctx, settings); err != nil {
		return false, p.explainIfExited(err)
	}
	return true, nil
}

func waitFor(ctx context.Context, wait <-chan struct{}) error {
	select {
	case <-wait:
		return nil
	case <-ctx.Done():
		return context.Cause(ctx)
	}
}

// reusable reports whether the process can run the turn: it runs the
// thread's agent with the same command in the same directory, with the
// servers the thread gets mounted now, in the thread's session or in a
// session the thread has not recorded while it has none. Callers hold p.mu.
func (p *process) reusable(agent config.AgentConfig, turn core.AgentTurn, key string) bool {
	return p.agent.Name == agent.Name && slices.Equal(p.agent.Command, agent.Command) &&
		p.thread.WorkDir == turn.WorkDir && p.mount.Key == key &&
		(p.session == turn.AgentSession || turn.AgentSession == "" && !p.confirmed)
}

// drop takes a process out of the driver's processes; callers hold d.mu and
// p.mu.
func (d *Driver) drop(p *process) {
	if d.procs[p.thread.SessionID] == p {
		delete(d.procs, p.thread.SessionID)
	}
	p.gone = true
	if p.idleTimer != nil {
		p.idleTimer.Stop()
	}
	d.free()
}

// free tells turns waiting for a process that one may be free; callers hold
// d.mu.
func (d *Driver) free() {
	close(d.freed)
	d.freed = make(chan struct{})
}

// longestIdle is the process idle the longest, or nil when every process is
// in a turn; callers hold d.mu.
func (d *Driver) longestIdle() *process {
	var victim *process
	for _, p := range d.procs {
		p.mu.Lock()
		resting, used := p.resting(), p.lastUsed
		p.mu.Unlock()
		if resting && (victim == nil || used.Before(victim.lastUsed)) {
			victim = p
		}
	}
	return victim
}

// resting reports whether no turn runs on the process: it is idle, or the
// turn Claude Code started on its own ended and waits to be read. Callers
// hold p.mu.
func (p *process) resting() bool {
	return p.state == idle || p.state == unattached && p.turnEnded
}

// busy reports whether a turn runs on the process; callers hold p.mu.
func (p *process) busy() bool {
	return p.state == starting || p.state == attached || p.state == unattached && !p.turnEnded
}

// startProcess starts Claude Code for the turn with the product's servers
// mounted, resuming the thread's session when it has one, and checks it:
// its version, and that it reports the mounted servers as the ones the
// driver mounted, connected. It records the process on the turn's run.
func (d *Driver) startProcess(ctx context.Context, p *process, turn core.AgentTurn, hooks core.AgentTurnHooks) error {
	mode := cmpOr(turn.Settings.Mode, defaultMode)
	if err := checkMode(p.agent.Name, mode); err != nil {
		return err
	}
	if d.mcp != nil {
		mount, err := d.mcp.Mount(ctx, core.AgentProcess{AgentThread: p.thread, Run: p.currentRun})
		if err != nil {
			return err
		}
		p.mount = mount
	}
	args := baseArgs(mode)
	if turn.AgentSession != "" {
		args = append(args, "--resume", turn.AgentSession)
		p.session, p.confirmed = turn.AgentSession, true
	}
	if len(p.mount.Servers) > 0 {
		servers := map[string]any{}
		for _, s := range p.mount.Servers {
			servers[s.Name] = map[string]any{"type": "http", "url": s.URL, "headers": s.Headers}
		}
		mcpConfig, err := json.Marshal(map[string]any{"mcpServers": servers})
		if err != nil {
			return err
		}
		args = append(args, "--mcp-config", string(mcpConfig))
	}
	// The owner sent the files for the agent to read, so reading them asks
	// for nothing; writing there does. The rule's path is absolute after //,
	// and an empty one would allow reading everything.
	if turn.FilesDir != "" {
		args = append(args, "--allowedTools", "Read(/"+turn.FilesDir+"/**)")
	}
	p.mode = mode
	if err := p.start(ctx, args, childEnv(d.env()), d.handle); err != nil {
		if p.mount.Release != nil {
			p.mount.Release()
		}
		return err
	}
	fail := func(err error) error {
		if killErr := p.kill(); killErr != nil {
			return errors.Join(err, killErr)
		}
		<-p.exited
		return p.explain(err)
	}
	if err := p.handshake(ctx); err != nil {
		return fail(err)
	}
	if len(p.mount.Servers) > 0 {
		proven, err := p.verify(ctx, p.mount.Servers)
		if err != nil {
			return fail(err)
		}
		p.proven = proven
	}
	if err := hooks.ProcessStarted(core.AgentProcessStart{PID: p.cmd.Process.Pid, Resumed: turn.AgentSession != "", Version: p.version}); err != nil {
		return fail(err)
	}
	return nil
}

func cmpOr(value, fallback string) string {
	if value == "" {
		return fallback
	}
	return value
}

// baseArgs are the arguments every Claude Code process takes: the
// stream-json protocol both ways with partial messages, permission requests
// sent to the driver, and the permission mode, which Claude Code would
// otherwise take from the owner's settings.
func baseArgs(mode string) []string {
	return []string{
		"-p", "--input-format", "stream-json", "--output-format", "stream-json", "--verbose", "--include-partial-messages",
		"--permission-prompt-tool", "stdio", "--permission-mode", mode,
	}
}

// childEnv is the environment of a Claude Code process: env without the
// variables a Claude Code session the kernel runs in passes on, with the one
// that makes Claude Code report its session's state.
func childEnv(env []string) []string {
	out := make([]string, 0, len(env)+1)
	for _, kv := range env {
		key, _, _ := strings.Cut(kv, "=")
		if key == "CLAUDECODE" || strings.HasPrefix(key, "CLAUDE_") {
			continue
		}
		out = append(out, kv)
	}
	return append(out, "CLAUDE_CODE_SDK_READS_SESSION_STATE=1")
}

// handshake initializes the protocol and reads Claude Code's version and
// models; a version older than the driver speaks to fails.
func (p *process) handshake(ctx context.Context) error {
	body, err := p.request(ctx, "initialize", map[string]any{"hooks": nil})
	if err != nil {
		return err
	}
	var info struct {
		Version string  `json:"claude_code_version"`
		Models  []model `json:"models"`
	}
	if err := json.Unmarshal(body, &info); err != nil {
		return fmt.Errorf("agent %s answered initialize with what the kernel cannot read: %w", p.agent.Name, err)
	}
	if olderThan(info.Version, minVersion) {
		return fmt.Errorf("agent %s is Claude Code %q, older than %s, the oldest the kernel speaks to: update it", p.agent.Name, info.Version, minVersion)
	}
	p.version, p.models = info.Version, info.Models
	return nil
}

// olderThan reports whether version is older than min, comparing their
// dotted numbers; a version that is not one is older.
func olderThan(version, min string) bool {
	parse := func(v string) []int {
		v, _, _ = strings.Cut(strings.TrimSpace(v), " ")
		v, _, _ = strings.Cut(v, "-")
		var nums []int
		for _, part := range strings.Split(v, ".") {
			n, err := strconv.Atoi(part)
			if err != nil {
				return nil
			}
			nums = append(nums, n)
		}
		return nums
	}
	have, want := parse(version), parse(min)
	if have == nil {
		return true
	}
	return slices.Compare(have, want) < 0
}

// verify asks Claude Code for its MCP servers until each mounted one is
// connected and returns the names of those it reports as the driver mounted
// them: added at its start (source dynamic) at the mounted address. A
// mounted server Claude Code does not report, or cannot connect to, fails.
// The answer carries the servers' headers, and the token in them; only the
// fields read here leave it.
func (p *process) verify(ctx context.Context, mounted []core.AgentMCPServer) ([]string, error) {
	deadline := time.Now().Add(mcpWait)
	for {
		body, err := p.request(ctx, "mcp_status", nil)
		if err != nil {
			return nil, err
		}
		var status struct {
			Servers []struct {
				Name   string `json:"name"`
				Status string `json:"status"`
				Source string `json:"source"`
				Error  string `json:"error"`
				Config struct {
					URL string `json:"url"`
				} `json:"config"`
			} `json:"mcpServers"`
		}
		if err := json.Unmarshal(body, &status); err != nil {
			return nil, fmt.Errorf("agent %s answered mcp_status with what the kernel cannot read: %w", p.agent.Name, err)
		}
		var proven []string
		pending := ""
		for _, server := range mounted {
			i := slices.IndexFunc(status.Servers, func(s struct {
				Name   string `json:"name"`
				Status string `json:"status"`
				Source string `json:"source"`
				Error  string `json:"error"`
				Config struct {
					URL string `json:"url"`
				} `json:"config"`
			}) bool {
				return s.Name == server.Name
			})
			if i < 0 {
				return nil, fmt.Errorf("agent %s did not mount the MCP server %s", p.agent.Name, server.Name)
			}
			got := status.Servers[i]
			if got.Source != "dynamic" || got.Config.URL != server.URL {
				continue
			}
			switch got.Status {
			case "connected":
				proven = append(proven, server.Name)
			case "pending":
				pending = server.Name
			default:
				reason := got.Status
				if got.Error != "" {
					reason += ": " + got.Error
				}
				return nil, fmt.Errorf("agent %s could not connect to the MCP server %s: %s", p.agent.Name, server.Name, reason)
			}
		}
		if pending == "" {
			return proven, nil
		}
		if time.Now().After(deadline) {
			return nil, fmt.Errorf("agent %s was still connecting to the MCP server %s after %s", p.agent.Name, pending, mcpWait)
		}
		select {
		case <-time.After(200 * time.Millisecond):
		case <-ctx.Done():
			return nil, context.Cause(ctx)
		}
	}
}

// handle takes what a process writes, but for the answers to the driver's
// requests. A turn that reads the process gets it in order. While no turn
// does, Claude Code may start a turn on its own: what it writes for that turn
// waits in the queue until a run reads it, and the kernel is asked to open
// one. A permission request while Claude Code is idle is refused, as the
// owner allows calls only in a turn.
func (d *Driver) handle(p *process, f frame) {
	p.mu.Lock()
	defer p.mu.Unlock()
	switch p.state {
	case attached:
		p.push(f)
	case unattached:
		p.push(f)
		if state, ok := f.stateChange(); ok {
			p.turnEnded = state == "idle"
			p.lastUsed = time.Now()
			p.changed()
		}
	case idle:
		switch state, _ := f.stateChange(); {
		case f.is("system", "task_notification"):
			p.summary = f.Summary
		case state == "running":
			d.unattached(p, []item{{frame: f}})
		case f.Type == "control_request":
			go answerIdle(p, f)
		}
	case starting:
		if f.Type == "control_request" {
			go answerIdle(p, f)
		}
	}
}

// unattached queues what Claude Code writes for a turn it started on its
// own and asks the kernel for a run for it; callers hold p.mu.
func (d *Driver) unattached(p *process, items []item) {
	p.state, p.turnEnded, p.queue = unattached, false, items
	p.lastUsed = time.Now()
	if p.idleTimer != nil {
		p.idleTimer.Stop()
	}
	p.signal()
	p.changed()
	input := cmpOr(strings.TrimSpace(p.summary), ownTurnInput)
	p.summary = ""
	go d.adopt(p, input)
}

func answerIdle(p *process, f frame) {
	var err error
	if f.requestSubtype() == "can_use_tool" {
		err = p.respond(f.RequestID, deny("The owner allows calls only during a turn of the thread; make the call in the next turn."))
	} else {
		err = p.refuse(f.RequestID, "the kernel does not answer "+f.requestSubtype())
	}
	if err != nil {
		slog.Error("answer Claude Code between turns", "agent", p.agent.Name, "error", err)
	}
}

// adopt asks the kernel for a run for the turn Claude Code started on its
// own until it opens one or a run of the thread reads the turn.
func (d *Driver) adopt(p *process, input string) {
	for {
		p.mu.Lock()
		waiting := p.state == unattached && !p.gone
		p.mu.Unlock()
		d.mu.Lock()
		closed := d.closed
		d.mu.Unlock()
		if !waiting || closed || p.isExited() {
			return
		}
		opened, err := d.opener.OpenAgentTurn(context.Background(), p.thread.SessionID, input)
		switch {
		case err != nil:
			slog.Error("open a run for a turn Claude Code started on its own", "thread", p.thread.SessionID, "error", err)
		case opened:
			return
		}
		select {
		case <-time.After(d.retry):
		case <-p.exited:
			return
		}
	}
}

// detach ends a turn's hold on its process. What Claude Code wrote after the
// turn ended stays queued when it starts a turn of its own; otherwise the
// process waits idle for the thread's next turn, and is closed once it waited
// too long.
func (d *Driver) detach(p *process) {
	d.mu.Lock()
	defer d.mu.Unlock()
	p.mu.Lock()
	defer p.mu.Unlock()
	p.run = nil
	p.changed()
	p.lastUsed = time.Now()
	if p.isExited() {
		d.drop(p)
		return
	}
	queued := p.queue
	p.queue = nil
	if i := slices.IndexFunc(queued, func(it item) bool { state, _ := it.frame.stateChange(); return state == "running" }); i >= 0 && !p.gone {
		for _, it := range queued[:i] {
			if it.frame.is("system", "task_notification") {
				p.summary = it.frame.Summary
			}
		}
		d.unattached(p, queued[i:])
		ended := slices.ContainsFunc(queued[i:], func(it item) bool { state, _ := it.frame.stateChange(); return state == "idle" })
		p.turnEnded = ended
		d.free()
		return
	}
	p.state = idle
	if !p.gone {
		p.idleTimer = time.AfterFunc(d.idle, func() { d.reap(p) })
	}
	d.free()
}

// reap closes a process that waited idle too long.
func (d *Driver) reap(p *process) {
	d.mu.Lock()
	p.mu.Lock()
	if p.gone || !p.resting() || time.Since(p.lastUsed) < d.idle {
		p.mu.Unlock()
		d.mu.Unlock()
		return
	}
	d.drop(p)
	p.mu.Unlock()
	d.mu.Unlock()
	closeProcess(p, exitGrace)
}

func closeProcess(p *process, grace time.Duration) {
	if err := p.close(grace); err != nil {
		slog.Error("close Claude Code", "agent", p.agent.Name, "thread", p.thread.SessionID, "error", err)
	}
}

// Busy reports whether a turn runs on one of the driver's processes, as one
// Claude Code started on its own.
func (d *Driver) Busy() bool {
	d.mu.Lock()
	defer d.mu.Unlock()
	for _, p := range d.procs {
		p.mu.Lock()
		busy := p.busy()
		p.mu.Unlock()
		if busy {
			return true
		}
	}
	return false
}

// Close closes the processes and takes no turn after: one in a turn is asked
// to stop and gets stopGrace, an idle one gets exitGrace to exit once its
// input closes, and either is killed after. Their mounts are released.
func (d *Driver) Close() error {
	d.mu.Lock()
	d.closed = true
	procs := make([]*process, 0, len(d.procs))
	for _, p := range d.procs {
		p.mu.Lock()
		started := p.cmd != nil
		d.drop(p)
		p.mu.Unlock()
		if started {
			procs = append(procs, p)
		}
	}
	d.mu.Unlock()
	var wg sync.WaitGroup
	errs := make([]error, len(procs))
	for i, p := range procs {
		wg.Go(func() {
			p.mu.Lock()
			busy := p.busy()
			p.mu.Unlock()
			grace := exitGrace
			if busy {
				grace = stopGrace
				if err := p.write(map[string]any{"type": "control_request", "request_id": "acorn_close", "request": map[string]any{"subtype": "interrupt", "cancel_queued": true}}); err != nil {
					slog.Debug("ask Claude Code to stop as the kernel closes", "error", err)
				}
			}
			errs[i] = p.close(grace)
		})
	}
	wg.Wait()
	return errors.Join(errs...)
}
