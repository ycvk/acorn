package acorntest

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// CodexScript configures the scripted Codex app-server subprocess. Each
// session plays Turns in order across process restarts.
type CodexScript struct {
	Turns []CodexTurn `json:"turns"`
	// Version is the Codex version reported in initialize.userAgent; empty is 0.180.0.
	Version string `json:"version,omitempty"`
	// Models are the model IDs returned by model/list; empty offers gpt-6-luna and gpt-5.6-luna.
	Models []string `json:"models,omitempty"`
	// Efforts maps model ID to supported reasoning efforts; omitted models support low, medium, high.
	Efforts map[string][]string `json:"efforts,omitempty"`
	// MCPURL, MCPPluginID and MCPStatus override mcpServerStatus/list for mounted servers.
	MCPURL      string `json:"mcp_url,omitempty"`
	MCPPluginID string `json:"mcp_plugin_id,omitempty"`
	MCPStatus   string `json:"mcp_status,omitempty"`
	MCPPending  int    `json:"mcp_pending,omitempty"`
	// UnknownRequest sends an unsupported server request at the start of the first turn.
	UnknownRequest string `json:"unknown_request,omitempty"`
}

// CodexTurn is one scripted turn.
type CodexTurn struct {
	Steps      []CodexStep `json:"steps"`
	Fail       string      `json:"fail,omitempty"`
	ErrorCode  string      `json:"error_code,omitempty"`
	HTTPStatus int         `json:"http_status,omitempty"`
}

// CodexStep is one action inside a scripted Codex turn.
type CodexStep struct {
	Say         string            `json:"say,omitempty"`
	Think       string            `json:"think,omitempty"`
	Command     *CodexCommand     `json:"command,omitempty"`
	FileChange  *CodexFileChange  `json:"file_change,omitempty"`
	Permissions *CodexPermissions `json:"permissions,omitempty"`
	Questions   []CodexQuestion   `json:"questions,omitempty"`
	Plan        []CodexPlanStep   `json:"plan,omitempty"`
	MCP         *CodexMCPCall     `json:"mcp,omitempty"`
	Hold        bool              `json:"hold,omitempty"`
	HoldForever bool              `json:"hold_forever,omitempty"`
	AwaitSteer  bool              `json:"await_steer,omitempty"`
	Exit        bool              `json:"exit,omitempty"`
	Context     int64             `json:"context,omitempty"`
	Limits      []int             `json:"limits,omitempty"`
}

const CodexContextWindow = 400_000

type CodexCommand struct {
	ID      string   `json:"id"`
	Command string   `json:"command"`
	Exec    []string `json:"exec,omitempty"`
	Output  string   `json:"output,omitempty"`
	Ask     bool     `json:"ask,omitempty"`
	Fail    bool     `json:"fail,omitempty"`
}

type CodexFileChange struct {
	ID      string `json:"id"`
	Path    string `json:"path"`
	Kind    string `json:"kind,omitempty"` // add, update, delete
	Diff    string `json:"diff"`
	Content string `json:"content,omitempty"`
	Ask     bool   `json:"ask,omitempty"`
}

type CodexPermissions struct {
	ID          string         `json:"id"`
	Reason      string         `json:"reason,omitempty"`
	Permissions map[string]any `json:"permissions"`
}

type CodexQuestion struct {
	ID       string   `json:"id"`
	Header   string   `json:"header"`
	Question string   `json:"question"`
	Options  []string `json:"options"`
}

type CodexPlanStep struct {
	Step   string `json:"step"`
	Status string `json:"status"` // pending, inProgress, completed
}

type CodexMCPCall struct {
	Server      string         `json:"server,omitempty"`
	Tool        string         `json:"tool"`
	Args        map[string]any `json:"args,omitempty"`
	Ask         bool           `json:"ask,omitempty"`
	ExpectError bool           `json:"expect_error,omitempty"`
	SayResult   bool           `json:"say_result,omitempty"`
}

type CodexLogEntry struct {
	Method  string            `json:"method"`
	PID     int               `json:"pid,omitempty"`
	Session string            `json:"session,omitempty"`
	Args    []string          `json:"args,omitempty"`
	Cwd     string            `json:"cwd,omitempty"`
	Model   string            `json:"model,omitempty"`
	Effort  string            `json:"effort,omitempty"`
	Policy  string            `json:"policy,omitempty"`
	Sandbox string            `json:"sandbox,omitempty"`
	Text    string            `json:"text,omitempty"`
	Images  []string          `json:"images,omitempty"`
	Answers map[string]string `json:"answers,omitempty"`
}

const (
	codexArg     = "acorntest-codex"
	codexVersion = "0.180.0"
)

// Codex is one test's scripted Codex binary.
type Codex struct {
	Command []string
	dir     string
}

// NewCodex writes script for a scripted `codex app-server --listen stdio://`
// played by the test binary itself.
func NewCodex(t testing.TB, script CodexScript) *Codex {
	t.Helper()
	self, err := os.Executable()
	if err != nil {
		t.Fatalf("find the test binary: %v", err)
	}
	dir := t.TempDir()
	body, err := json.Marshal(script)
	if err != nil {
		t.Fatalf("encode Codex script: %v", err)
	}
	path := filepath.Join(dir, "script.json")
	if err := os.WriteFile(path, body, 0o600); err != nil {
		t.Fatalf("write Codex script: %v", err)
	}
	return &Codex{Command: []string{self, codexArg, path}, dir: dir}
}

// Config returns an agents YAML section configuring this scripted Codex.
func (c *Codex) Config(name string) string {
	command, err := json.Marshal(c.Command)
	if err != nil {
		panic(err)
	}
	return fmt.Sprintf("agents:\n  - name: %s\n    command: %s\n    protocol: codex\n", name, command)
}

func (c *Codex) Log(t testing.TB) []CodexLogEntry {
	t.Helper()
	file, err := os.Open(filepath.Join(c.dir, "codex.log"))
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		t.Fatalf("open Codex log: %v", err)
	}
	defer file.Close()
	var entries []CodexLogEntry
	scanner := bufio.NewScanner(file)
	scanner.Buffer(make([]byte, 64<<10), 4<<20)
	for scanner.Scan() {
		var entry CodexLogEntry
		if err := json.Unmarshal(scanner.Bytes(), &entry); err != nil {
			t.Fatalf("read Codex log: %v", err)
		}
		entries = append(entries, entry)
	}
	if err := scanner.Err(); err != nil {
		t.Fatalf("read Codex log: %v", err)
	}
	return entries
}

func (c *Codex) Logged(t testing.TB, method string) []CodexLogEntry {
	t.Helper()
	var out []CodexLogEntry
	for _, entry := range c.Log(t) {
		if entry.Method == method {
			out = append(out, entry)
		}
	}
	return out
}

func serveCodexIfAsked() {
	if len(os.Args) < 3 || os.Args[1] != codexArg {
		return
	}
	if err := serveCodex(os.Args[2], os.Args[3:], os.Stdin, os.Stdout); err != nil {
		fmt.Fprintln(os.Stderr, "scripted codex:", err)
		os.Exit(1)
	}
	os.Exit(0)
}

type codexServer struct {
	dir     string
	script  CodexScript
	out     io.Writer
	writeMu sync.Mutex

	mu         sync.Mutex
	threadID   string
	cwd        string
	mcpServers map[string]codexMCPServerConfig
	mcpCalls   int
	nextReqID  int
	pending    map[string]chan json.RawMessage
	turnCancel context.CancelFunc
	turnDone   chan struct{}
	activeTurn string
	steerCh    chan string
	turnSeq    int
}

type codexMCPServerConfig struct {
	URL         string            `json:"url"`
	HTTPHeaders map[string]string `json:"http_headers"`
}

func serveCodex(scriptPath string, args []string, in io.Reader, out io.Writer) error {
	body, err := os.ReadFile(scriptPath)
	if err != nil {
		return err
	}
	s := &codexServer{
		dir:     filepath.Dir(scriptPath),
		out:     out,
		pending: map[string]chan json.RawMessage{},
		steerCh: make(chan string, 8),
	}
	if err := json.Unmarshal(body, &s.script); err != nil {
		return err
	}
	cwd, err := os.Getwd()
	if err != nil {
		return err
	}
	s.cwd = cwd
	s.record(CodexLogEntry{Method: "start", PID: os.Getpid(), Args: args, Cwd: cwd})

	scanner := bufio.NewScanner(in)
	scanner.Buffer(make([]byte, 64<<10), 16<<20)
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" {
			continue
		}
		var msg struct {
			ID     json.RawMessage `json:"id"`
			Method string          `json:"method"`
			Params json.RawMessage `json:"params"`
			Result json.RawMessage `json:"result"`
			Error  json.RawMessage `json:"error"`
		}
		if err := json.Unmarshal([]byte(line), &msg); err != nil {
			return err
		}
		if msg.Method == "" && len(msg.ID) > 0 {
			key := strings.TrimSpace(string(msg.ID))
			s.mu.Lock()
			ch, ok := s.pending[key]
			delete(s.pending, key)
			s.mu.Unlock()
			if ok {
				if len(msg.Error) > 0 && string(msg.Error) != "null" {
					ch <- msg.Error
				} else {
					ch <- msg.Result
				}
			}
			continue
		}
		switch msg.Method {
		case "initialize":
			ver := s.script.Version
			if ver == "" {
				ver = codexVersion
			}
			s.record(CodexLogEntry{Method: "initialize", PID: os.Getpid()})
			s.reply(msg.ID, map[string]any{
				"userAgent": fmt.Sprintf("acorn/%s (Mac OS; arm64)", ver),
				"codexHome": s.dir,
			})
		case "initialized":
		case "model/list":
			s.reply(msg.ID, map[string]any{"data": s.models()})
		case "thread/start":
			var p struct {
				Cwd               string `json:"cwd"`
				Model             string `json:"model"`
				ApprovalPolicy    string `json:"approvalPolicy"`
				ApprovalsReviewer string `json:"approvalsReviewer"`
				Sandbox           string `json:"sandbox"`
				Config            struct {
					MCPServers map[string]codexMCPServerConfig `json:"mcp_servers"`
				} `json:"config"`
			}
			if err := json.Unmarshal(msg.Params, &p); err != nil {
				s.replyErr(msg.ID, -32602, err.Error())
				continue
			}
			tid := fmt.Sprintf("codex-thread-%d", time.Now().UnixNano())
			s.mu.Lock()
			s.threadID = tid
			if p.Cwd != "" {
				s.cwd = p.Cwd
			}
			s.mcpServers = p.Config.MCPServers
			s.mu.Unlock()
			s.record(CodexLogEntry{Method: "thread/start", PID: os.Getpid(), Session: tid, Cwd: p.Cwd, Model: p.Model, Policy: p.ApprovalPolicy, Sandbox: p.Sandbox})
			s.reply(msg.ID, map[string]any{"thread": map[string]any{"id": tid}, "model": p.Model})
		case "thread/resume":
			var p struct {
				ThreadID          string `json:"threadId"`
				Cwd               string `json:"cwd"`
				Model             string `json:"model"`
				ApprovalPolicy    string `json:"approvalPolicy"`
				ApprovalsReviewer string `json:"approvalsReviewer"`
				Sandbox           string `json:"sandbox"`
				Config            struct {
					MCPServers map[string]codexMCPServerConfig `json:"mcp_servers"`
				} `json:"config"`
			}
			if err := json.Unmarshal(msg.Params, &p); err != nil {
				s.replyErr(msg.ID, -32602, err.Error())
				continue
			}
			s.mu.Lock()
			s.threadID = p.ThreadID
			if p.Cwd != "" {
				s.cwd = p.Cwd
			}
			s.mcpServers = p.Config.MCPServers
			s.mu.Unlock()
			s.record(CodexLogEntry{Method: "thread/resume", PID: os.Getpid(), Session: p.ThreadID, Cwd: p.Cwd, Model: p.Model, Policy: p.ApprovalPolicy, Sandbox: p.Sandbox})
			s.reply(msg.ID, map[string]any{"thread": map[string]any{"id": p.ThreadID}, "model": p.Model})
		case "mcpServerStatus/list":
			s.mu.Lock()
			s.mcpCalls++
			callNum := s.mcpCalls
			servers := s.mcpServers
			tid := s.threadID
			s.mu.Unlock()
			s.record(CodexLogEntry{Method: "mcpServerStatus/list", PID: os.Getpid(), Session: tid})
			data := make([]map[string]any, 0, len(servers))
			for name, cfg := range servers {
				url := cfg.URL
				if s.script.MCPURL != "" {
					url = s.script.MCPURL
				}
				status := "connected"
				if callNum <= s.script.MCPPending {
					status = "starting"
				} else if s.script.MCPStatus != "" {
					status = s.script.MCPStatus
				}
				var plugin any
				if s.script.MCPPluginID != "" {
					plugin = s.script.MCPPluginID
				}
				data = append(data, map[string]any{
					"name":          name,
					"httpUrl":       url,
					"pluginId":      plugin,
					"runtimeStatus": status,
				})
			}
			s.reply(msg.ID, map[string]any{"data": data})
		case "turn/start":
			var p struct {
				ThreadID          string `json:"threadId"`
				Model             string `json:"model"`
				Effort            string `json:"effort"`
				ApprovalPolicy    string `json:"approvalPolicy"`
				ApprovalsReviewer string `json:"approvalsReviewer"`
				SandboxPolicy     struct {
					Type string `json:"type"`
				} `json:"sandboxPolicy"`
				Input []struct {
					Type string `json:"type"`
					Text string `json:"text"`
					URL  string `json:"url"`
				} `json:"input"`
			}
			if err := json.Unmarshal(msg.Params, &p); err != nil {
				s.replyErr(msg.ID, -32602, err.Error())
				continue
			}
			var text string
			var images []string
			for _, inItem := range p.Input {
				switch inItem.Type {
				case "text":
					text += inItem.Text
				case "image":
					if rest, ok := strings.CutPrefix(inItem.URL, "data:"); ok {
						mime, _, _ := strings.Cut(rest, ";")
						images = append(images, mime)
					} else {
						images = append(images, inItem.URL)
					}
				}
			}
			s.mu.Lock()
			s.turnSeq++
			turnID := fmt.Sprintf("turn-%d", s.turnSeq)
			ctx, cancel := context.WithCancel(context.Background())
			done := make(chan struct{})
			s.turnCancel = cancel
			s.turnDone = done
			s.activeTurn = turnID
			s.mu.Unlock()

			s.record(CodexLogEntry{
				Method:  "turn/start",
				PID:     os.Getpid(),
				Session: p.ThreadID,
				Model:   p.Model,
				Effort:  p.Effort,
				Policy:  p.ApprovalPolicy,
				Sandbox: p.SandboxPolicy.Type,
				Text:    text,
				Images:  images,
			})
			s.reply(msg.ID, map[string]any{"turn": map[string]any{"id": turnID, "status": "inProgress"}})
			go func() {
				defer close(done)
				s.playTurn(ctx, p.ThreadID, turnID)
			}()
		case "turn/steer":
			var p struct {
				ThreadID       string `json:"threadId"`
				ExpectedTurnID string `json:"expectedTurnId"`
				Input          []struct {
					Type string `json:"type"`
					Text string `json:"text"`
				} `json:"input"`
			}
			if err := json.Unmarshal(msg.Params, &p); err != nil {
				s.replyErr(msg.ID, -32602, err.Error())
				continue
			}
			var text string
			for _, it := range p.Input {
				if it.Type == "text" {
					text += it.Text
				}
			}
			s.mu.Lock()
			active := s.activeTurn
			s.mu.Unlock()
			if active == "" || active != p.ExpectedTurnID {
				s.replyErr(msg.ID, -32000, "no active matching turn")
				continue
			}
			s.record(CodexLogEntry{Method: "turn/steer", PID: os.Getpid(), Session: p.ThreadID, Text: text})
			s.reply(msg.ID, map[string]any{"turnId": active})
			select {
			case s.steerCh <- text:
			default:
			}
		case "turn/interrupt":
			s.record(CodexLogEntry{Method: "turn/interrupt", PID: os.Getpid(), Session: s.threadID})
			s.mu.Lock()
			cancel := s.turnCancel
			s.mu.Unlock()
			if cancel != nil {
				cancel()
			}
			s.reply(msg.ID, map[string]any{})
		default:
			if len(msg.ID) > 0 {
				s.replyErr(msg.ID, -32601, "unknown method "+msg.Method)
			}
		}
	}
	s.mu.Lock()
	done := s.turnDone
	cancel := s.turnCancel
	s.mu.Unlock()
	if cancel != nil {
		cancel()
	}
	if done != nil {
		select {
		case <-done:
		case <-time.After(time.Second):
		}
	}
	return scanner.Err()
}

func (s *codexServer) models() []map[string]any {
	names := s.script.Models
	if len(names) == 0 {
		names = []string{"gpt-6-luna", "gpt-5.6-luna"}
	}
	out := make([]map[string]any, 0, len(names))
	for i, name := range names {
		effs := s.script.Efforts[name]
		if effs == nil {
			effs = []string{"low", "medium", "high"}
		}
		specs := make([]map[string]any, 0, len(effs))
		for _, e := range effs {
			specs = append(specs, map[string]any{"reasoningEffort": e, "description": e})
		}
		defEff := ""
		if len(effs) > 0 {
			defEff = effs[0]
			if slices.Contains(effs, "medium") {
				defEff = "medium"
			}
		}
		out = append(out, map[string]any{
			"id":                        name,
			"model":                     name,
			"displayName":               name,
			"description":               "Codex model " + name,
			"hidden":                    false,
			"isDefault":                 i == 0,
			"defaultReasoningEffort":    defEff,
			"supportedReasoningEfforts": specs,
		})
	}
	return out
}

func (s *codexServer) nextTurnIndex(session string) int {
	path := filepath.Join(s.dir, "turn_"+session+".txt")
	var n int
	if data, err := os.ReadFile(path); err == nil {
		if parsed, err := strconv.Atoi(strings.TrimSpace(string(data))); err == nil {
			n = parsed
		}
	}
	if err := os.WriteFile(path, []byte(strconv.Itoa(n+1)), 0o600); err != nil {
		fmt.Fprintln(os.Stderr, "write turn index:", err)
	}
	return n
}

func (s *codexServer) playTurn(ctx context.Context, threadID, turnID string) {
	defer func() {
		s.mu.Lock()
		if s.activeTurn == turnID {
			s.activeTurn = ""
		}
		s.mu.Unlock()
	}()
	s.notify("turn/started", map[string]any{"threadId": threadID, "turn": map[string]any{"id": turnID, "status": "inProgress"}})

	if s.script.UnknownRequest != "" && s.turnSeq == 1 {
		if _, err := s.ask(ctx, s.script.UnknownRequest, map[string]any{"threadId": threadID, "turnId": turnID}); err != nil {
			fmt.Fprintln(os.Stderr, "unknown request:", err)
		}
		s.notify("turn/completed", map[string]any{"threadId": threadID, "turn": map[string]any{"id": turnID, "status": "interrupted"}})
		return
	}

	idx := s.nextTurnIndex(threadID)
	if idx >= len(s.script.Turns) {
		s.notify("turn/completed", map[string]any{"threadId": threadID, "turn": map[string]any{"id": turnID, "status": "completed"}})
		return
	}
	turn := s.script.Turns[idx]

	var totalTokens int64 = 120
	for i, step := range turn.Steps {
		if ctx.Err() != nil {
			s.notify("turn/completed", map[string]any{"threadId": threadID, "turn": map[string]any{"id": turnID, "status": "interrupted"}})
			return
		}
		switch {
		case step.Exit:
			os.Exit(2)
		case step.HoldForever:
			select {}
		case step.Hold:
			s.notify("item/started", map[string]any{"threadId": threadID, "turnId": turnID, "item": map[string]any{"id": fmt.Sprintf("hold-%d", i), "type": "commandExecution", "command": "sleep 60", "cwd": s.cwd, "status": "inProgress"}})
			<-ctx.Done()
			s.notify("item/completed", map[string]any{"threadId": threadID, "turnId": turnID, "item": map[string]any{"id": fmt.Sprintf("hold-%d", i), "type": "commandExecution", "command": "sleep 60", "cwd": s.cwd, "status": "failed", "exitCode": 130}})
			s.notify("turn/completed", map[string]any{"threadId": threadID, "turn": map[string]any{"id": turnID, "status": "interrupted"}})
			return
		case step.AwaitSteer:
			select {
			case steered := <-s.steerCh:
				itemID := fmt.Sprintf("msg-steer-%d", i)
				s.emitMessage(threadID, turnID, itemID, "Steered: "+steered)
			case <-ctx.Done():
				s.notify("turn/completed", map[string]any{"threadId": threadID, "turn": map[string]any{"id": turnID, "status": "interrupted"}})
				return
			}
		case step.Context > 0:
			totalTokens = step.Context
			s.notify("thread/tokenUsage/updated", map[string]any{
				"threadId": threadID,
				"turnId":   turnID,
				"tokenUsage": map[string]any{
					"modelContextWindow": CodexContextWindow,
					"last":               map[string]any{"totalTokens": step.Context, "inputTokens": step.Context, "cachedInputTokens": 0, "outputTokens": 0, "reasoningOutputTokens": 0},
					"total":              map[string]any{"totalTokens": totalTokens, "inputTokens": totalTokens, "cachedInputTokens": 0, "outputTokens": 0, "reasoningOutputTokens": 0},
				},
			})
		case len(step.Limits) > 0:
			now := time.Now().UTC()
			snap := map[string]any{
				"limitId": "codex",
				"primary": map[string]any{"usedPercent": step.Limits[0], "windowDurationMins": 300, "resetsAt": now.Add(2 * time.Hour).Unix()},
			}
			if len(step.Limits) > 1 {
				snap["secondary"] = map[string]any{"usedPercent": step.Limits[1], "windowDurationMins": 10080, "resetsAt": now.Add(48 * time.Hour).Unix()}
			}
			s.notify("account/rateLimits/updated", map[string]any{"rateLimits": snap})
		case len(step.Plan) > 0:
			plan := make([]map[string]any, 0, len(step.Plan))
			for _, st := range step.Plan {
				plan = append(plan, map[string]any{"step": st.Step, "status": st.Status})
			}
			s.notify("turn/plan/updated", map[string]any{"threadId": threadID, "turnId": turnID, "plan": plan})
		case step.Think != "":
			s.notify("item/reasoning/summaryTextDelta", map[string]any{"threadId": threadID, "turnId": turnID, "itemId": fmt.Sprintf("reason-%d", i), "delta": step.Think})
		case step.Say != "":
			s.emitMessage(threadID, turnID, fmt.Sprintf("msg-%d", i), step.Say)
		case step.Command != nil:
			s.runCommandStep(ctx, threadID, turnID, step.Command)
		case step.FileChange != nil:
			s.runFileChangeStep(ctx, threadID, turnID, step.FileChange)
		case step.Permissions != nil:
			s.runPermissionsStep(ctx, threadID, turnID, step.Permissions)
		case len(step.Questions) > 0:
			s.runQuestionsStep(ctx, threadID, turnID, fmt.Sprintf("q-%d", i), step.Questions)
		case step.MCP != nil:
			if err := s.runMCPStep(ctx, threadID, turnID, fmt.Sprintf("mcp-%d", i), step.MCP); err != nil {
				s.notify("turn/completed", map[string]any{"threadId": threadID, "turn": map[string]any{
					"id": turnID, "status": "failed", "error": map[string]any{"message": err.Error()},
				}})
				return
			}
		}
	}

	s.notify("thread/tokenUsage/updated", map[string]any{
		"threadId": threadID,
		"turnId":   turnID,
		"tokenUsage": map[string]any{
			"modelContextWindow": CodexContextWindow,
			"last":               map[string]any{"totalTokens": totalTokens, "inputTokens": totalTokens, "cachedInputTokens": 0, "outputTokens": 10, "reasoningOutputTokens": 0},
			"total":              map[string]any{"totalTokens": totalTokens + 10, "inputTokens": totalTokens, "cachedInputTokens": 0, "outputTokens": 10, "reasoningOutputTokens": 0},
		},
	})

	if turn.Fail != "" || turn.ErrorCode != "" || turn.HTTPStatus > 0 {
		errObj := map[string]any{"message": turn.Fail}
		if turn.ErrorCode != "" && turn.HTTPStatus > 0 {
			errObj["codexErrorInfo"] = map[string]any{turn.ErrorCode: map[string]any{"httpStatusCode": turn.HTTPStatus}}
		} else if turn.ErrorCode != "" {
			errObj["codexErrorInfo"] = turn.ErrorCode
		}
		s.notify("turn/completed", map[string]any{"threadId": threadID, "turn": map[string]any{"id": turnID, "status": "failed", "error": errObj}})
		return
	}
	s.notify("turn/completed", map[string]any{"threadId": threadID, "turn": map[string]any{"id": turnID, "status": "completed"}})
}

func (s *codexServer) emitMessage(threadID, turnID, itemID, text string) {
	s.notify("item/started", map[string]any{"threadId": threadID, "turnId": turnID, "item": map[string]any{"id": itemID, "type": "agentMessage", "text": ""}})
	first, second := splitUTF8(text)
	if first != "" {
		s.notify("item/agentMessage/delta", map[string]any{"threadId": threadID, "turnId": turnID, "itemId": itemID, "delta": first})
	}
	if second != "" {
		s.notify("item/agentMessage/delta", map[string]any{"threadId": threadID, "turnId": turnID, "itemId": itemID, "delta": second})
	}
	s.notify("item/completed", map[string]any{"threadId": threadID, "turnId": turnID, "item": map[string]any{"id": itemID, "type": "agentMessage", "text": text}})
}

func splitUTF8(s string) (string, string) {
	if len(s) < 2 {
		return s, ""
	}
	mid := len(s) / 2
	for mid > 0 && !utf8.RuneStart(s[mid]) {
		mid--
	}
	return s[:mid], s[mid:]
}

func (s *codexServer) runCommandStep(ctx context.Context, threadID, turnID string, c *CodexCommand) {
	s.notify("item/started", map[string]any{"threadId": threadID, "turnId": turnID, "item": map[string]any{
		"id": c.ID, "type": "commandExecution", "command": c.Command, "cwd": s.cwd, "status": "inProgress",
	}})
	if c.Ask {
		raw, err := s.ask(ctx, "item/commandExecution/requestApproval", map[string]any{
			"threadId": threadID, "turnId": turnID, "itemId": c.ID, "command": c.Command, "cwd": s.cwd, "startedAtMs": time.Now().UnixMilli(),
		})
		var res struct {
			Decision string `json:"decision"`
		}
		if err == nil {
			if unmarshalErr := json.Unmarshal(raw, &res); unmarshalErr != nil {
				err = unmarshalErr
			}
		}
		s.record(CodexLogEntry{Method: "permission", PID: os.Getpid(), Session: threadID, Text: c.ID + ":" + res.Decision})
		if err != nil || res.Decision != "accept" {
			s.notify("item/completed", map[string]any{"threadId": threadID, "turnId": turnID, "item": map[string]any{
				"id": c.ID, "type": "commandExecution", "command": c.Command, "cwd": s.cwd, "status": "declined", "aggregatedOutput": "declined",
			}})
			return
		}
	}
	out := c.Output
	exitCode := 0
	status := "completed"
	if len(c.Exec) > 0 {
		cmd := exec.CommandContext(ctx, c.Exec[0], c.Exec[1:]...)
		cmd.Dir = s.cwd
		rawOut, err := cmd.CombinedOutput()
		if out == "" {
			out = string(rawOut)
		}
		if err != nil {
			exitCode = 1
			status = "failed"
		}
	}
	if c.Fail {
		exitCode = 1
		status = "failed"
	}
	s.notify("item/completed", map[string]any{"threadId": threadID, "turnId": turnID, "item": map[string]any{
		"id": c.ID, "type": "commandExecution", "command": c.Command, "cwd": s.cwd, "status": status, "aggregatedOutput": out, "exitCode": exitCode,
	}})
}

func (s *codexServer) runFileChangeStep(ctx context.Context, threadID, turnID string, f *CodexFileChange) {
	kind := f.Kind
	if kind == "" {
		kind = "update"
	}
	changes := []map[string]any{{"path": f.Path, "kind": map[string]any{"type": kind}, "diff": f.Diff}}
	s.notify("item/started", map[string]any{"threadId": threadID, "turnId": turnID, "item": map[string]any{
		"id": f.ID, "type": "fileChange", "changes": changes, "status": "inProgress",
	}})
	if f.Ask {
		raw, err := s.ask(ctx, "item/fileChange/requestApproval", map[string]any{
			"threadId": threadID, "turnId": turnID, "itemId": f.ID, "startedAtMs": time.Now().UnixMilli(),
		})
		var res struct {
			Decision string `json:"decision"`
		}
		if err == nil {
			if unmarshalErr := json.Unmarshal(raw, &res); unmarshalErr != nil {
				err = unmarshalErr
			}
		}
		s.record(CodexLogEntry{Method: "permission", PID: os.Getpid(), Session: threadID, Text: f.ID + ":" + res.Decision})
		if err != nil || res.Decision != "accept" {
			s.notify("item/completed", map[string]any{"threadId": threadID, "turnId": turnID, "item": map[string]any{
				"id": f.ID, "type": "fileChange", "changes": changes, "status": "declined",
			}})
			return
		}
	}
	if f.Content != "" {
		target := f.Path
		if !filepath.IsAbs(target) {
			target = filepath.Join(s.cwd, target)
		}
		if err := os.WriteFile(target, []byte(f.Content), 0o600); err != nil {
			fmt.Fprintln(os.Stderr, "write file change:", err)
		}
	}
	s.notify("item/completed", map[string]any{"threadId": threadID, "turnId": turnID, "item": map[string]any{
		"id": f.ID, "type": "fileChange", "changes": changes, "status": "completed",
	}})
}

func (s *codexServer) runPermissionsStep(ctx context.Context, threadID, turnID string, perm *CodexPermissions) {
	raw, err := s.ask(ctx, "item/permissions/requestApproval", map[string]any{
		"threadId": threadID, "turnId": turnID, "itemId": perm.ID, "cwd": s.cwd, "reason": perm.Reason, "permissions": perm.Permissions, "startedAtMs": time.Now().UnixMilli(),
	})
	var res struct {
		Permissions map[string]any `json:"permissions"`
	}
	if err == nil {
		if unmarshalErr := json.Unmarshal(raw, &res); unmarshalErr != nil {
			fmt.Fprintln(os.Stderr, "decode permissions response:", unmarshalErr)
		}
	}
	decision := "declined"
	if len(res.Permissions) > 0 {
		decision = "granted"
	}
	s.record(CodexLogEntry{Method: "permission", PID: os.Getpid(), Session: threadID, Text: perm.ID + ":" + decision})
}

func (s *codexServer) runQuestionsStep(ctx context.Context, threadID, turnID, itemID string, qs []CodexQuestion) {
	wire := make([]map[string]any, 0, len(qs))
	for _, q := range qs {
		opts := make([]map[string]any, 0, len(q.Options))
		for _, label := range q.Options {
			opts = append(opts, map[string]any{"label": label, "description": label})
		}
		wire = append(wire, map[string]any{"id": q.ID, "header": q.Header, "question": q.Question, "options": opts})
	}
	raw, err := s.ask(ctx, "item/tool/requestUserInput", map[string]any{
		"threadId": threadID, "turnId": turnID, "itemId": itemID, "isBlocking": true, "questions": wire,
	})
	var res struct {
		Answers map[string]struct {
			Answers []string `json:"answers"`
		} `json:"answers"`
	}
	if err == nil {
		if unmarshalErr := json.Unmarshal(raw, &res); unmarshalErr != nil {
			fmt.Fprintln(os.Stderr, "decode user input response:", unmarshalErr)
		}
	}
	flat := map[string]string{}
	for id, ans := range res.Answers {
		flat[id] = strings.Join(ans.Answers, ", ")
	}
	s.record(CodexLogEntry{Method: "questions", PID: os.Getpid(), Session: threadID, Answers: flat})
}

func (s *codexServer) runMCPStep(ctx context.Context, threadID, turnID, itemID string, call *CodexMCPCall) error {
	s.mu.Lock()
	servers := s.mcpServers
	s.mu.Unlock()
	serverName := call.Server
	var cfg codexMCPServerConfig
	if serverName == "" {
		for k, v := range servers {
			serverName, cfg = k, v
			break
		}
	} else {
		cfg = servers[serverName]
	}
	if serverName == "" || cfg.URL == "" {
		return fmt.Errorf("no mounted MCP server %q", call.Server)
	}
	s.notify("item/started", map[string]any{"threadId": threadID, "turnId": turnID, "item": map[string]any{
		"id": itemID, "type": "mcpToolCall", "server": serverName, "tool": call.Tool, "arguments": call.Args, "status": "inProgress",
	}})
	if call.Ask {
		raw, err := s.ask(ctx, "mcpServer/elicitation/request", map[string]any{
			"threadId":   threadID,
			"turnId":     turnID,
			"serverName": serverName,
			"mode":       "form",
			"message":    fmt.Sprintf("Allow %s to run %s?", serverName, call.Tool),
			"_meta": map[string]any{
				"codex_approval_kind": "mcp_tool_call",
				"tool_name":           call.Tool,
				"tool_params":         call.Args,
			},
			"requestedSchema": map[string]any{"type": "object", "properties": map[string]any{}},
		})
		var res struct {
			Action string `json:"action"`
		}
		if err == nil {
			if unmarshalErr := json.Unmarshal(raw, &res); unmarshalErr != nil {
				err = unmarshalErr
			}
		}
		s.record(CodexLogEntry{Method: "permission", PID: os.Getpid(), Session: threadID, Text: serverName + ":" + call.Tool + ":" + res.Action})
		if err != nil || res.Action != "accept" {
			s.notify("item/completed", map[string]any{"threadId": threadID, "turnId": turnID, "item": map[string]any{
				"id": itemID, "type": "mcpToolCall", "server": serverName, "tool": call.Tool, "status": "failed", "error": map[string]any{"message": "declined"},
			}})
			return nil
		}
	}
	httpClient := &http.Client{Transport: headerRoundTripper{base: http.DefaultTransport, headers: cfg.HTTPHeaders}}
	client := mcp.NewClient(&mcp.Implementation{Name: "scripted-codex", Version: "1"}, nil)
	session, err := client.Connect(ctx, &mcp.StreamableClientTransport{Endpoint: cfg.URL, HTTPClient: httpClient}, nil)
	if err != nil {
		if call.ExpectError {
			s.record(CodexLogEntry{Method: "mcp/error", PID: os.Getpid(), Session: threadID, Text: err.Error()})
			s.notify("item/completed", map[string]any{"threadId": threadID, "turnId": turnID, "item": map[string]any{
				"id": itemID, "type": "mcpToolCall", "server": serverName, "tool": call.Tool, "status": "failed", "error": map[string]any{"message": err.Error()},
			}})
			return nil
		}
		return err
	}
	defer session.Close()
	result, err := session.CallTool(ctx, &mcp.CallToolParams{Name: call.Tool, Arguments: call.Args})
	if err != nil || result.IsError {
		errText := "tool error"
		if err != nil {
			errText = err.Error()
		} else if len(result.Content) > 0 {
			if tc, ok := result.Content[0].(*mcp.TextContent); ok {
				errText = tc.Text
			}
		}
		s.record(CodexLogEntry{Method: "mcp/error", PID: os.Getpid(), Session: threadID, Text: errText})
		s.notify("item/completed", map[string]any{"threadId": threadID, "turnId": turnID, "item": map[string]any{
			"id": itemID, "type": "mcpToolCall", "server": serverName, "tool": call.Tool, "status": "failed", "error": map[string]any{"message": errText},
		}})
		if call.ExpectError {
			return nil
		}
		return errors.New(errText)
	}
	var text string
	if len(result.Content) > 0 {
		if tc, ok := result.Content[0].(*mcp.TextContent); ok {
			text = tc.Text
		}
	}
	s.record(CodexLogEntry{Method: "mcp/call", PID: os.Getpid(), Session: threadID, Text: text})
	s.notify("item/completed", map[string]any{"threadId": threadID, "turnId": turnID, "item": map[string]any{
		"id": itemID, "type": "mcpToolCall", "server": serverName, "tool": call.Tool, "status": "completed",
		"result": map[string]any{"content": []map[string]any{{"type": "text", "text": text}}},
	}})
	if call.SayResult {
		s.emitMessage(threadID, turnID, itemID+"-say", text)
	}
	return nil
}

type headerRoundTripper struct {
	base    http.RoundTripper
	headers map[string]string
}

func (h headerRoundTripper) RoundTrip(req *http.Request) (*http.Response, error) {
	clone := req.Clone(req.Context())
	for k, v := range h.headers {
		clone.Header.Set(k, v)
	}
	return h.base.RoundTrip(clone)
}

func (s *codexServer) ask(ctx context.Context, method string, params any) (json.RawMessage, error) {
	ch := make(chan json.RawMessage, 1)
	s.mu.Lock()
	s.nextReqID++
	id := fmt.Sprintf("srv-%d", s.nextReqID)
	key, err := json.Marshal(id)
	if err != nil {
		s.mu.Unlock()
		return nil, err
	}
	s.pending[string(key)] = ch
	s.mu.Unlock()
	s.send(map[string]any{"jsonrpc": "2.0", "id": id, "method": method, "params": params})
	select {
	case res := <-ch:
		return res, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

func (s *codexServer) reply(id json.RawMessage, result any) {
	s.send(map[string]any{"jsonrpc": "2.0", "id": id, "result": result})
}

func (s *codexServer) replyErr(id json.RawMessage, code int, message string) {
	s.send(map[string]any{"jsonrpc": "2.0", "id": id, "error": map[string]any{"code": code, "message": message}})
}

func (s *codexServer) notify(method string, params any) {
	s.send(map[string]any{"jsonrpc": "2.0", "method": method, "params": params})
}

func (s *codexServer) send(v any) {
	line, err := json.Marshal(v)
	if err != nil {
		return
	}
	s.writeMu.Lock()
	if _, err := s.out.Write(append(line, '\n')); err != nil {
		fmt.Fprintln(os.Stderr, "write scripted codex frame:", err)
	}
	s.writeMu.Unlock()
}

func (s *codexServer) record(entry CodexLogEntry) {
	line, err := json.Marshal(entry)
	if err != nil {
		return
	}
	f, err := os.OpenFile(filepath.Join(s.dir, "codex.log"), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		return
	}
	if _, err := f.Write(append(line, '\n')); err != nil {
		fmt.Fprintln(os.Stderr, "write scripted codex log:", err)
	}
	_ = f.Close()
}
