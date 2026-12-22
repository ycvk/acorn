package claudecode

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/ycvk/acorn/config"
	"github.com/ycvk/acorn/core"
)

// recorded is a line of a recording of real Claude Code, scrubbed: what the
// client wrote (in) or what Claude Code wrote (out).
type recorded struct {
	Dir string          `json:"dir"`
	Msg json.RawMessage `json:"msg"`
}

// recording reads testdata/name.ndjson.
func recording(t *testing.T, name string) []recorded {
	t.Helper()
	file, err := os.Open(filepath.Join("testdata", name+".ndjson"))
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	var lines []recorded
	scanner := bufio.NewScanner(file)
	scanner.Buffer(make([]byte, 64<<10), 4<<20)
	for scanner.Scan() {
		var line recorded
		if err := json.Unmarshal(scanner.Bytes(), &line); err != nil {
			t.Fatal(err)
		}
		lines = append(lines, line)
	}
	if err := scanner.Err(); err != nil {
		t.Fatal(err)
	}
	return lines
}

// written collects what the driver writes to Claude Code.
type written struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (w *written) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.buf.Write(p)
}

func (w *written) Close() error { return nil }

// responses are the answers to Claude Code's control requests the driver
// wrote.
func (w *written) responses(t *testing.T) []map[string]any {
	t.Helper()
	w.mu.Lock()
	defer w.mu.Unlock()
	var found []map[string]any
	for _, line := range strings.Split(strings.TrimSpace(w.buf.String()), "\n") {
		var frame struct {
			Type     string `json:"type"`
			Response struct {
				Response map[string]any `json:"response"`
			} `json:"response"`
		}
		if err := json.Unmarshal([]byte(line), &frame); err != nil {
			t.Fatalf("the driver wrote %q: %v", line, err)
		}
		if frame.Type == "control_response" {
			found = append(found, frame.Response.Response)
		}
	}
	return found
}

// heard records what a turn reports.
type heard struct {
	mu        sync.Mutex
	items     []core.StreamItem
	plans     []core.PlanUpdate
	asked     []core.AgentPermission
	questions []core.AgentQuestion
	usage     []core.AgentUsage
	contexts  []core.AgentContext
	limits    []core.AgentLimits
	opened    []string
	answer    core.AgentAnswer
	// refuse, when set, refuses the calls it names and allows the others.
	refuse func(core.AgentPermission) bool
	reply  string
	// queued are the owner's messages that wait in the thread, and taken
	// the ones the turn took.
	queued []core.AgentMessage
	taken  []int64
}

func (h *heard) hooks() core.AgentTurnHooks {
	return core.AgentTurnHooks{
		Emit: func(item core.StreamItem) error {
			h.mu.Lock()
			defer h.mu.Unlock()
			h.items = append(h.items, item)
			return nil
		},
		Plan: func(plan core.PlanUpdate) error {
			h.mu.Lock()
			defer h.mu.Unlock()
			h.plans = append(h.plans, plan)
			return nil
		},
		SessionOpened: func(session string) error {
			h.mu.Lock()
			defer h.mu.Unlock()
			h.opened = append(h.opened, session)
			return nil
		},
		Prompting: func() error { return nil },
		Ask: func(_ context.Context, permission core.AgentPermission) (core.AgentAnswer, error) {
			h.mu.Lock()
			defer h.mu.Unlock()
			h.asked = append(h.asked, permission)
			if h.refuse != nil {
				if h.refuse(permission) {
					return core.AgentRefused, nil
				}
				return core.AgentAllowed, nil
			}
			return h.answer, nil
		},
		Question: func(_ context.Context, question core.AgentQuestion) (string, bool, error) {
			h.mu.Lock()
			defer h.mu.Unlock()
			h.questions = append(h.questions, question)
			return h.reply, h.reply != "", nil
		},
		Context: func(filled core.AgentContext) error {
			h.mu.Lock()
			defer h.mu.Unlock()
			h.contexts = append(h.contexts, filled)
			return nil
		},
		Usage: func(usage core.AgentUsage) error {
			h.mu.Lock()
			defer h.mu.Unlock()
			h.usage = append(h.usage, usage)
			return nil
		},
		Limits: func(limits core.AgentLimits) error {
			h.mu.Lock()
			defer h.mu.Unlock()
			h.limits = append(h.limits, limits)
			return nil
		},
		ProcessStarted: func(core.AgentProcessStart) error { return nil },
		Queued: func(after int64) ([]core.AgentMessage, error) {
			h.mu.Lock()
			defer h.mu.Unlock()
			return slices.DeleteFunc(slices.Clone(h.queued), func(m core.AgentMessage) bool { return m.QueuedID <= after }), nil
		},
		Take: func(queuedID int64, _ bool) error {
			h.mu.Lock()
			defer h.mu.Unlock()
			h.taken = append(h.taken, queuedID)
			h.queued = slices.DeleteFunc(h.queued, func(m core.AgentMessage) bool { return m.QueuedID == queuedID })
			return nil
		},
	}
}

// kinds lists the kinds of the stream items, with the tool's name for the
// calls and the text of the messages.
func (h *heard) kinds() []string {
	h.mu.Lock()
	defer h.mu.Unlock()
	var kinds []string
	for _, item := range h.items {
		switch item.Kind {
		case core.StreamKindAssistantDelta:
			if len(kinds) == 0 || kinds[len(kinds)-1] != "delta" {
				kinds = append(kinds, "delta")
			}
		case core.StreamKindAssistantMessage:
			kinds = append(kinds, "message:"+item.Payload["message"].(*core.StreamMessage).Content)
		default:
			kinds = append(kinds, string(item.Kind)+":"+item.Payload["tool_name"].(string))
		}
	}
	return kinds
}

// replay plays what Claude Code wrote in a recording into a turn, but for
// the answers to the client's requests, which no turn reads, and returns
// how the turn ended.
func replay(t *testing.T, name string, h *heard) (*turn, *written, error) {
	t.Helper()
	p := newProcess(config.AgentConfig{Name: "claude", Command: []string{"claude"}}, core.AgentThread{SessionID: "thread", Agent: "claude", WorkDir: t.TempDir()})
	w := &written{}
	p.stdin = w
	tn := newTurn(context.Background(), p, core.AgentTurn{RunID: "run", SessionID: "thread", Agent: "claude"}, h.hooks())
	for _, line := range recording(t, name) {
		if line.Dir != "out" {
			continue
		}
		f, err := decodeFrame(line.Msg)
		if err != nil {
			t.Fatal(err)
		}
		if f.Type == "control_response" {
			continue
		}
		tn.handle(item{frame: f})
	}
	return tn, w, tn.finish("claude")
}

// Every line of the recordings of real Claude Code decodes.
func TestRecordedFramesDecode(t *testing.T) {
	names, err := filepath.Glob(filepath.Join("testdata", "*.ndjson"))
	if err != nil || len(names) == 0 {
		t.Fatalf("recordings %v, %v", names, err)
	}
	for _, path := range names {
		for _, line := range recording(t, strings.TrimSuffix(filepath.Base(path), ".ndjson")) {
			if _, err := decodeFrame(line.Msg); err != nil {
				t.Fatalf("%s: %v", path, err)
			}
		}
	}
}

// A reply streams as deltas and becomes one message; how full the session
// is, what the reply used and the owner's limits are recorded, and the session Claude Code opened is the
// thread's once it answered.
func TestARecordedReplyStreamsAndOpensTheSession(t *testing.T) {
	h := &heard{}
	_, _, err := replay(t, "handshake", h)
	if err != nil {
		t.Fatal(err)
	}
	if kinds := h.kinds(); !slices.Equal(kinds, []string{"delta", "message:ok"}) {
		t.Fatalf("the turn reported %q", kinds)
	}
	if len(h.usage) != 1 || h.usage[0].CostUSD <= 0 || h.usage[0].ModelUsage["claude-haiku-5-5"] == nil {
		t.Fatalf("usage = %+v", h.usage)
	}
	if want := []core.AgentContext{{Used: 24004, Model: "claude-haiku-5-5"}, {Used: 24004, Window: 1_000_000, Model: "claude-haiku-5-5"}}; !slices.Equal(h.contexts, want) {
		t.Fatalf("contexts = %+v, want %+v", h.contexts, want)
	}
	if len(h.limits) != 1 || h.limits[0].Status != "allowed" || len(h.limits[0].Windows) != 2 || h.limits[0].Windows[0].Name != "five_hour" || h.limits[0].Windows[0].Utilization != 0.57 {
		t.Fatalf("limits = %+v", h.limits)
	}
	if len(h.opened) != 1 || h.opened[0] != "00000000-0000-4000-8000-000000000001" {
		t.Fatalf("sessions opened = %v", h.opened)
	}
}

// A recorded Write that Claude Code asks about becomes the owner's question
// with the change it makes, and the answer goes back as Claude Code reads
// it: a refusal with the reason, an approval with the call's input.
func TestRecordedPermissionRequestsReachTheOwner(t *testing.T) {
	for _, answer := range []core.AgentAnswer{core.AgentRefused, core.AgentAllowed} {
		h := &heard{answer: answer}
		_, w, err := replay(t, "permission", h)
		if err != nil {
			t.Fatal(err)
		}
		if len(h.asked) != 3 || h.asked[0].Kind != "edit" || h.asked[0].Title != "/work/repo/probe1.txt" || len(h.asked[0].Diffs) != 1 || h.asked[0].Diffs[0].New != "one" {
			t.Fatalf("the owner was asked %+v", h.asked)
		}
		responses := w.responses(t)
		if len(responses) != 3 {
			t.Fatalf("the driver answered %+v", responses)
		}
		switch answer {
		case core.AgentRefused:
			if responses[0]["behavior"] != "deny" || responses[0]["message"] != "The owner refused this call." {
				t.Fatalf("a refusal answers %+v", responses[0])
			}
		case core.AgentAllowed:
			input, _ := responses[0]["updatedInput"].(map[string]any)
			if responses[0]["behavior"] != "allow" || input["content"] != "one" {
				t.Fatalf("an approval answers %+v", responses[0])
			}
		}
		kinds := h.kinds()
		if !slices.Contains(kinds, "tool_call_started:edit") || !slices.Contains(kinds, "tool_call_failed:edit") || !slices.Contains(kinds, "tool_call_succeeded:edit") {
			t.Fatalf("the turn reported %q", kinds)
		}
	}
}

// A recorded AskUserQuestion becomes the owner's question with its options,
// answered by question.
func TestARecordedQuestionReachesTheOwner(t *testing.T) {
	h := &heard{reply: "Blue"}
	_, w, err := replay(t, "question", h)
	if err != nil {
		t.Fatal(err)
	}
	if len(h.questions) != 1 || h.questions[0].Question != "Pick a color" || h.questions[0].Header != "Color" || len(h.questions[0].Options) != 2 || h.questions[0].Options[1].Label != "Blue" {
		t.Fatalf("the owner was asked %+v", h.questions)
	}
	responses := w.responses(t)
	input, _ := responses[0]["updatedInput"].(map[string]any)
	answers, _ := input["answers"].(map[string]any)
	if len(responses) != 1 || responses[0]["behavior"] != "allow" || answers["Pick a color"] != "Blue" || input["questions"] == nil {
		t.Fatalf("the driver answered %+v", responses)
	}
}

// A recorded ExitPlanMode becomes the owner's approval of the whole plan,
// and the permission mode Claude Code reports once it left plan mode is the
// process's.
func TestARecordedPlanReachesTheOwner(t *testing.T) {
	h := &heard{answer: core.AgentAllowed}
	tn, _, err := replay(t, "plan", h)
	if err != nil {
		t.Fatal(err)
	}
	var plans []core.AgentPermission
	for _, asked := range h.asked {
		if asked.Kind == "switch_mode" {
			plans = append(plans, asked)
		}
	}
	if len(plans) != 2 || !strings.HasPrefix(plans[1].Plan, "# Context\nAdd a file named plan.txt") || plans[1].Title != "Carry out this plan" {
		t.Fatalf("the plans asked about = %+v", plans)
	}
	if tn.p.mode != "acceptEdits" {
		t.Fatalf("the process's mode = %q", tn.p.mode)
	}
}

// A recorded turn the owner stopped reports the cut call failing with why
// the kernel stopped it, not what Claude Code says of it.
func TestARecordedInterruptFailsTheCutCall(t *testing.T) {
	h := &heard{}
	p := newProcess(config.AgentConfig{Name: "claude", Command: []string{"claude"}}, core.AgentThread{SessionID: "thread", WorkDir: t.TempDir()})
	p.stdin = &written{}
	tn := newTurn(context.Background(), p, core.AgentTurn{RunID: "run"}, h.hooks())
	tn.cause = core.ErrRunStopped
	for _, line := range recording(t, "interrupt") {
		f, err := decodeFrame(line.Msg)
		if err != nil {
			t.Fatal(err)
		}
		if line.Dir == "out" && f.Type != "control_response" {
			tn.handle(item{frame: f})
		}
	}
	if err := tn.finish("claude"); err != core.ErrRunStopped {
		t.Fatalf("the stopped turn ended with %v", err)
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	var failed []string
	for _, item := range h.items {
		if item.Kind == core.StreamKindToolCallFailed {
			failed = append(failed, item.Payload["error"].(string))
		}
	}
	if len(failed) != 1 || failed[0] != core.ErrRunStopped.Error() {
		t.Fatalf("the cut call failed with %q", failed)
	}
}

// Claude Code that is not signed in fails the turn with what to do.
func TestARecordedMissingLoginSaysWhatToDo(t *testing.T) {
	_, _, err := replay(t, "login", &heard{})
	if err == nil || !strings.Contains(err.Error(), "agent claude needs a login") {
		t.Fatalf("a turn without a login ended with %v", err)
	}
}

// The turn that answers a message ends once Claude Code is idle after it
// reported the message completed, and the MCP call in it is a step of the
// server's tool.
func TestARecordedTurnEndsAfterItsMessageCompletes(t *testing.T) {
	h := &heard{answer: core.AgentAllowed}
	p := newProcess(config.AgentConfig{Name: "claude", Command: []string{"claude"}}, core.AgentThread{SessionID: "thread", WorkDir: t.TempDir()})
	p.stdin = &written{}
	tn := newTurn(context.Background(), p, core.AgentTurn{RunID: "run"}, h.hooks())
	for _, line := range recording(t, "lifecycle") {
		var message struct {
			Type string `json:"type"`
			UUID string `json:"uuid"`
		}
		if err := json.Unmarshal(line.Msg, &message); err != nil {
			t.Fatal(err)
		}
		if line.Dir == "in" && message.Type == "user" {
			tn.sent = message.UUID
			continue
		}
		f, err := decodeFrame(line.Msg)
		if err != nil {
			t.Fatal(err)
		}
		if line.Dir == "out" && f.Type != "control_response" && !tn.finished {
			if state, _ := f.stateChange(); state == "idle" && !tn.completed {
				t.Fatal("Claude Code was idle before it completed the message")
			}
			tn.handle(item{frame: f})
		}
	}
	if !tn.finished {
		t.Fatal("the turn did not end")
	}
	if err := tn.finish("claude"); err != nil {
		t.Fatal(err)
	}
	if kinds := h.kinds(); !slices.Contains(kinds, "tool_call_started:other") || len(h.asked) != 1 || h.asked[0].Title != "oak_probe2: echo" {
		t.Fatalf("the turn reported %q and asked %+v", kinds, h.asked)
	}
}

// A turn Claude Code starts on its own once a background task ends waits in
// the queue, and the kernel is asked for a run with the task's summary.
func TestARecordedOwnTurnAsksForARun(t *testing.T) {
	opened := make(chan string, 1)
	d := New(nil, os.Environ, nil, openerFunc(func(_ context.Context, sessionID, input string) (bool, error) {
		opened <- input
		return true, nil
	}))
	p := newProcess(config.AgentConfig{Name: "claude", Command: []string{"claude"}}, core.AgentThread{SessionID: "thread"})
	p.state = idle
	lines := recording(t, "background")
	idles := 0
	for _, line := range lines {
		f, err := decodeFrame(line.Msg)
		if err != nil {
			t.Fatal(err)
		}
		if line.Dir != "out" || f.Type == "control_response" {
			continue
		}
		if state, _ := f.stateChange(); state == "idle" {
			idles++
			if idles == 1 {
				// The owner's turn ends here; what follows Claude Code
				// starts on its own.
				p.queue = nil
				continue
			}
		}
		if idles >= 1 {
			d.handle(p, f)
		}
	}
	if input := <-opened; input != `Background command "Run sleep 20 then echo done in background" completed (exit code 0)` {
		t.Fatalf("the run's input = %q", input)
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.state != unattached || !p.turnEnded || len(p.queue) == 0 {
		t.Fatalf("the process is %v, ended %v, with %d frames waiting", p.state, p.turnEnded, len(p.queue))
	}
	if state, _ := p.queue[0].frame.stateChange(); state != "running" {
		t.Fatalf("the waiting turn starts with %+v", p.queue[0].frame)
	}
}

type openerFunc func(ctx context.Context, sessionID, input string) (bool, error)

func (f openerFunc) OpenAgentTurn(ctx context.Context, sessionID, input string) (bool, error) {
	return f(ctx, sessionID, input)
}

// A permission request names the server its call goes to, as the tool's name
// alone does not: a server's name can begin another's. The call is proven to
// go to a mounted server only when the request names that one, as mounted by
// the driver.
func TestACallIsProvenByTheServerItsRequestNames(t *testing.T) {
	for name, tc := range map[string]struct {
		tool, server string
		want         *core.AgentMCPTool
	}{
		"named":                {tool: "mcp__oak__delete", server: `{"name":"oak","source":"dynamic"}`, want: &core.AgentMCPTool{Server: "oak", Tool: "delete"}},
		"named beyond another": {tool: "mcp__oak__admin__delete", server: `{"name":"oak__admin","source":"dynamic"}`, want: &core.AgentMCPTool{Server: "oak__admin", Tool: "delete"}},
		"not mounted":          {tool: "mcp__oak__other__delete", server: `{"name":"oak__other","source":"dynamic"}`},
		"from the owner":       {tool: "mcp__oak__delete", server: `{"name":"oak","source":"user"}`},
		"unnamed":              {tool: "mcp__oak__delete", server: `null`},
		"named otherwise":      {tool: "mcp__other__delete", server: `{"name":"oak","source":"dynamic"}`},
	} {
		t.Run(name, func(t *testing.T) {
			h := &heard{}
			p := newProcess(config.AgentConfig{Name: "claude", Command: []string{"claude"}}, core.AgentThread{SessionID: "thread", WorkDir: t.TempDir()})
			p.stdin, p.proven = &written{}, []string{"oak", "oak__admin"}
			tn := newTurn(context.Background(), p, core.AgentTurn{RunID: "run"}, h.hooks())
			f, err := decodeFrame([]byte(`{"type":"control_request","request_id":"1","request":{"subtype":"can_use_tool","tool_name":"` + tc.tool + `","mcp_server":` + tc.server + `,"input":{},"tool_use_id":"toolu_1"}}`))
			if err != nil {
				t.Fatal(err)
			}
			tn.handle(item{frame: f})
			tn.asking.Wait()
			if len(h.asked) != 1 || !reflect.DeepEqual(h.asked[0].MCP, tc.want) {
				t.Fatalf("the owner was asked about %+v, want %+v", h.asked[0].MCP, tc.want)
			}
		})
	}
}

// A recorded call to a mounted server's tool is proven by its request.
func TestARecordedMCPCallIsProven(t *testing.T) {
	h := &heard{answer: core.AgentAllowed}
	p := newProcess(config.AgentConfig{Name: "claude", Command: []string{"claude"}}, core.AgentThread{SessionID: "thread", WorkDir: t.TempDir()})
	p.stdin, p.proven = &written{}, []string{"oak_probe2"}
	tn := newTurn(context.Background(), p, core.AgentTurn{RunID: "run"}, h.hooks())
	for _, line := range recording(t, "lifecycle") {
		f, err := decodeFrame(line.Msg)
		if err != nil {
			t.Fatal(err)
		}
		if line.Dir == "out" && f.Type != "control_response" {
			tn.handle(item{frame: f})
		}
	}
	tn.asking.Wait()
	if !slices.ContainsFunc(h.asked, func(p core.AgentPermission) bool {
		return p.MCP != nil && *p.MCP == core.AgentMCPTool{Server: "oak_probe2", Tool: "echo"}
	}) {
		t.Fatalf("the owner was asked %+v", h.asked)
	}
}
