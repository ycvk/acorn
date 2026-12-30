package codex

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"sync"
	"time"

	"github.com/ycvk/acorn/config"
	"github.com/ycvk/acorn/core"
)

const (
	// idleTimeout is how long a thread's process waits between turns before it
	// is closed.
	idleTimeout = 30 * time.Minute
	// processLimit caps how many Codex app-server processes live at once.
	processLimit = 8
)

// Driver runs threads' turns through Codex over `codex app-server --listen stdio://`,
// keeping one process per thread between turns.
type Driver struct {
	agents []config.AgentConfig
	env    func() []string
	mcp    core.AgentMCPProvider
	idle   time.Duration
	limit  int

	mu     sync.Mutex
	procs  map[string]*process
	freed  chan struct{}
	closed bool
}

var _ core.AgentRunner = (*Driver)(nil)

// New returns a Codex driver that runs configured agents with env and mounts
// HTTP MCP servers from mcp (nil mounts none).
func New(agents []config.AgentConfig, env func() []string, mcp core.AgentMCPProvider) *Driver {
	return &Driver{
		agents: agents,
		env:    env,
		mcp:    mcp,
		idle:   idleTimeout,
		limit:  processLimit,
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

// RunTurn executes one thread turn on a persistent Codex process, starting or
// replacing the thread's process when needed.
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
	p, modelID, effort, spec, err := d.acquire(ctx, agent, turn, key, hooks)
	if err != nil {
		return err
	}
	runCtx, endRun := context.WithCancel(ctx)
	defer endRun()
	p.mu.Lock()
	p.run = &core.AgentRun{ID: turn.RunID, Done: runCtx.Done()}
	threadID := p.session
	p.changed()
	p.mu.Unlock()
	defer d.detach(p)

	t := newTurn(ctx, p, threadID, turn, hooks, modelID, effort, spec)
	if err := t.start(); err != nil {
		if ctx.Err() != nil {
			err = context.Cause(ctx)
		}
		return p.explainIfExited(err)
	}
	t.loop(ctx)
	return t.finish(agent.Name)
}

func (d *Driver) acquire(ctx context.Context, agent config.AgentConfig, turn core.AgentTurn, key string, hooks core.AgentTurnHooks) (*process, string, string, modeSpec, error) {
	for {
		d.mu.Lock()
		if d.closed {
			d.mu.Unlock()
			return nil, "", "", modeSpec{}, core.ErrShuttingDown
		}
		wait := d.freed
		if p := d.procs[turn.SessionID]; p != nil {
			p.mu.Lock()
			switch {
			case p.isExited():
				d.drop(p)
			case p.state == starting || p.state == attached:
				p.mu.Unlock()
				d.mu.Unlock()
				if err := waitFor(ctx, wait); err != nil {
					return nil, "", "", modeSpec{}, err
				}
				continue
			case p.reusable(agent, turn, key):
				modelID, effort, spec, err := p.resolveSettings(turn.Settings)
				if err != nil {
					p.mu.Unlock()
					d.mu.Unlock()
					return nil, "", "", modeSpec{}, err
				}
				p.state = attached
				p.lastUsed = time.Now()
				if p.idleTimer != nil {
					p.idleTimer.Stop()
				}
				p.mu.Unlock()
				d.mu.Unlock()
				return p, modelID, effort, spec, nil
			default:
				d.drop(p)
				go closeProcess(p, exitGrace)
			}
			p.mu.Unlock()
		}
		if len(d.procs) >= d.limit {
			victim := d.longestIdle()
			if victim == nil {
				d.mu.Unlock()
				if err := waitFor(ctx, wait); err != nil {
					return nil, "", "", modeSpec{}, err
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
		modelID, effort, spec, err := d.startProcess(ctx, p, turn, hooks)
		if err != nil {
			d.mu.Lock()
			p.mu.Lock()
			d.drop(p)
			p.mu.Unlock()
			d.mu.Unlock()
			return nil, "", "", modeSpec{}, err
		}
		p.mu.Lock()
		p.state = attached
		p.mu.Unlock()
		return p, modelID, effort, spec, nil
	}
}

func waitFor(ctx context.Context, wait <-chan struct{}) error {
	select {
	case <-wait:
		return nil
	case <-ctx.Done():
		return context.Cause(ctx)
	}
}

func (p *process) reusable(agent config.AgentConfig, turn core.AgentTurn, key string) bool {
	return p.agent.Name == agent.Name && slices.Equal(p.agent.Command, agent.Command) &&
		p.thread.WorkDir == turn.WorkDir && p.mount.Key == key &&
		(p.session == turn.AgentSession || turn.AgentSession == "" && !p.confirmed)
}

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

func (d *Driver) free() {
	close(d.freed)
	d.freed = make(chan struct{})
}

func (d *Driver) longestIdle() *process {
	var victim *process
	for _, p := range d.procs {
		p.mu.Lock()
		resting, used := p.state == idle, p.lastUsed
		p.mu.Unlock()
		if resting && (victim == nil || used.Before(victim.lastUsed)) {
			victim = p
		}
	}
	return victim
}

func (d *Driver) startProcess(ctx context.Context, p *process, turn core.AgentTurn, hooks core.AgentTurnHooks) (string, string, modeSpec, error) {
	spec, err := lookupMode(p.agent.Name, turn.Settings.Mode)
	if err != nil {
		return "", "", modeSpec{}, err
	}
	if d.mcp != nil {
		mount, err := d.mcp.Mount(ctx, core.AgentProcess{AgentThread: p.thread, Run: p.currentRun})
		if err != nil {
			return "", "", modeSpec{}, err
		}
		p.mount = mount
	}
	if err := p.start(ctx, d.env(), d.handle); err != nil {
		if p.mount.Release != nil {
			p.mount.Release()
		}
		return "", "", modeSpec{}, err
	}
	fail := func(err error) (string, string, modeSpec, error) {
		if killErr := p.kill(); killErr != nil {
			return "", "", modeSpec{}, errors.Join(err, killErr)
		}
		<-p.exited
		return "", "", modeSpec{}, p.explain(err)
	}
	if err := p.handshake(ctx); err != nil {
		return fail(err)
	}
	modelID, effort, spec, err := p.resolveSettings(turn.Settings)
	if err != nil {
		return fail(err)
	}
	threadParams := map[string]any{
		"cwd":               turn.WorkDir,
		"approvalPolicy":    spec.approvalPolicy,
		"approvalsReviewer": "user",
		"sandbox":           spec.sandbox,
	}
	if modelID != "" {
		threadParams["model"] = modelID
	}
	if len(p.mount.Servers) > 0 {
		servers := map[string]any{}
		for _, s := range p.mount.Servers {
			entry := map[string]any{"url": s.URL}
			if len(s.Headers) > 0 {
				entry["http_headers"] = s.Headers
			}
			servers[s.Name] = entry
		}
		threadParams["config"] = map[string]any{"mcp_servers": servers}
	}
	var raw json.RawMessage
	if turn.AgentSession != "" {
		threadParams["threadId"] = turn.AgentSession
		threadParams["excludeTurns"] = true
		raw, err = p.call(ctx, "thread/resume", threadParams)
	} else {
		raw, err = p.call(ctx, "thread/start", threadParams)
	}
	if err != nil {
		return fail(fmt.Errorf("agent %s failed to open thread: %w", p.agent.Name, err))
	}
	var opened threadEnvelope
	if err := json.Unmarshal(raw, &opened); err != nil || opened.Thread.ID == "" {
		return fail(fmt.Errorf("agent %s answered thread open without a thread id: %w", p.agent.Name, err))
	}
	p.mu.Lock()
	p.session = opened.Thread.ID
	p.confirmed = turn.AgentSession != "" && opened.Thread.ID == turn.AgentSession
	p.mu.Unlock()
	if len(p.mount.Servers) > 0 {
		proven, err := p.verifyMCP(ctx, opened.Thread.ID, p.mount.Servers)
		if err != nil {
			return fail(err)
		}
		p.proven = proven
	}
	if err := hooks.ProcessStarted(core.AgentProcessStart{
		PID:     p.cmd.Process.Pid,
		Resumed: turn.AgentSession != "",
		Version: p.version,
	}); err != nil {
		return fail(err)
	}
	return modelID, effort, spec, nil
}

func (d *Driver) handle(p *process, msg rpcMessage) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.state == attached {
		p.push(msg)
		return
	}
	if msg.isRequest() {
		go answerIdle(p, msg)
	}
}

func answerIdle(p *process, msg rpcMessage) {
	var err error
	switch msg.Method {
	case "item/commandExecution/requestApproval", "item/fileChange/requestApproval":
		err = p.respond(msg.ID, map[string]any{"decision": "decline"})
	case "item/permissions/requestApproval":
		err = p.respond(msg.ID, map[string]any{"permissions": map[string]any{}, "scope": "turn"})
	case "mcpServer/elicitation/request":
		err = p.respond(msg.ID, map[string]any{"action": "decline"})
	case "item/tool/requestUserInput":
		err = p.respond(msg.ID, map[string]any{"answers": map[string]any{}})
	case "execCommandApproval", "applyPatchApproval":
		err = p.respond(msg.ID, map[string]any{"decision": "denied"})
	default:
		err = p.respondError(msg.ID, -32601, "the kernel does not answer "+msg.Method+" between turns")
	}
	if err != nil {
		slog.Error("answer Codex between turns", "agent", p.agent.Name, "method", msg.Method, "error", err)
	}
}

func (d *Driver) detach(p *process) {
	d.mu.Lock()
	defer d.mu.Unlock()
	p.mu.Lock()
	defer p.mu.Unlock()
	p.run = nil
	p.activeTurn = ""
	p.queue = nil
	p.changed()
	p.lastUsed = time.Now()
	if p.isExited() {
		d.drop(p)
		return
	}
	p.state = idle
	if !p.gone {
		p.idleTimer = time.AfterFunc(d.idle, func() { d.reap(p) })
	}
	d.free()
}

func (d *Driver) reap(p *process) {
	d.mu.Lock()
	p.mu.Lock()
	if p.gone || p.state != idle || time.Since(p.lastUsed) < d.idle {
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
		slog.Error("close Codex", "agent", p.agent.Name, "thread", p.thread.SessionID, "error", err)
	}
}

// Busy reports whether any Codex process is currently executing a turn.
func (d *Driver) Busy() bool {
	d.mu.Lock()
	defer d.mu.Unlock()
	for _, p := range d.procs {
		p.mu.Lock()
		busy := p.state == starting || p.state == attached
		p.mu.Unlock()
		if busy {
			return true
		}
	}
	return false
}

// Close interrupts any in-flight turns and shuts down all persistent Codex
// processes, releasing their MCP mounts.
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
			busy := p.state == starting || p.state == attached
			tid, turnID := p.session, p.activeTurn
			p.mu.Unlock()
			grace := exitGrace
			if busy {
				grace = stopGrace
				if tid != "" && turnID != "" {
					ctx, cancel := context.WithTimeout(context.Background(), stopGrace)
					if _, err := p.call(ctx, "turn/interrupt", map[string]any{"threadId": tid, "turnId": turnID}); err != nil {
						slog.Debug("ask Codex to stop as the kernel closes", "error", err)
					}
					cancel()
				}
			}
			errs[i] = p.close(grace)
		})
	}
	wg.Wait()
	return errors.Join(errs...)
}
