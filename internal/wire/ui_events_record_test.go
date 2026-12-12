package wire

import (
	"context"
	"encoding/json"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/ycvk/acorn/internal/api"
	"github.com/ycvk/acorn/internal/core"
	oakapi "github.com/ycvk/acorn/internal/oak/api"
	oakconfig "github.com/ycvk/acorn/internal/oak/config"
)

// uiRecordingDir holds the runs the window's tests replay.
var uiRecordingDir = filepath.Join("..", "oak", "ui", "testdata", "runs")

// uiRecording is a thread as the window reads it: its messages once its
// runs ended, and each run's events clients are shown, as recorded.
type uiRecording struct {
	Messages []api.Message `json:"messages"`
	Runs     []uiRun       `json:"runs"`
}

type uiRun struct {
	RunID  string             `json:"run_id"`
	Events []core.EventRecord `json:"events"`
}

// recordThread reads the thread's messages and the live events of runs.
func recordThread(t *testing.T, c *Container, threadID string, runs ...string) uiRecording {
	t.Helper()
	ctx := context.Background()
	messages, err := c.threads.ListMessages(ctx, threadID, 100)
	if err != nil {
		t.Fatal(err)
	}
	recording := uiRecording{Messages: messages}
	for _, runID := range runs {
		records, err := c.store.LoadEvents(ctx, runID)
		if err != nil {
			t.Fatal(err)
		}
		run := uiRun{RunID: runID}
		for _, record := range records {
			payload, _ := record.Payload.(map[string]any)
			if !(oakapi.Events{}).Live(record.Kind) || strings.HasPrefix(record.Kind, "tool.call.") && payload["tool_name"] == core.PlanToolName {
				continue
			}
			run.Events = append(run.Events, record)
		}
		recording.Runs = append(recording.Runs, run)
	}
	return recording
}

// kindsOf lists the kinds of events a recording has, each once, sorted.
func kindsOf(recording uiRecording) []string {
	var kinds []string
	for _, run := range recording.Runs {
		for _, event := range run.Events {
			if !slices.Contains(kinds, event.Kind) {
				kinds = append(kinds, event.Kind)
			}
		}
	}
	slices.Sort(kinds)
	return kinds
}

// streamedReply is a reply that streams in parts.
func streamedReply(parts ...string) string {
	chunks := make([]string, 0, len(parts)+1)
	for _, part := range parts {
		chunk, err := json.Marshal(map[string]any{
			"id": "c", "object": "chat.completion.chunk", "created": 1, "model": "fake",
			"choices": []any{map[string]any{"index": 0, "delta": map[string]any{"role": "assistant", "content": part}, "finish_reason": nil}},
		})
		if err != nil {
			panic(err)
		}
		chunks = append(chunks, string(chunk))
	}
	return sseChunks(append(chunks, stopFinish)...)
}

// uiScenarios are the runs the window's tests replay, each in a thread of
// its own with the scripted model.
var uiScenarios = []struct {
	name string
	run  func(t *testing.T) uiRecording
}{
	{"reply", func(t *testing.T) uiRecording {
		c, _, thread := openScenario(t, streamedReply("改好了，", "登录页的按钮", "现在居中。"))
		run, err := startOwnerRun(context.Background(), c, thread, "把登录按钮居中")
		if err != nil {
			t.Fatal(err)
		}
		waitRunStatus(t, c, run.ID, "completed")
		return recordThread(t, c, thread, run.ID)
	}},
	{"tools", func(t *testing.T) uiRecording {
		c, _, thread := openScenario(t,
			toolCallChunk("plan", "plan", map[string]any{"steps": []map[string]string{{"label": "看看文件", "status": "running"}, {"label": "改样式", "status": "pending"}}}),
			toolCallChunk("look", "shell", map[string]any{"command": "printf 'a.css\\n'"}),
			toolCallChunk("broken", "files", map[string]any{"action": "read", "path": "missing.css"}),
			toolCallChunk("write", "files", map[string]any{"action": "write", "path": "a.css", "content": "button { margin: auto; }\n"}),
			textReply("样式改好了。"),
		)
		run, err := startOwnerRun(context.Background(), c, thread, "改一下样式")
		if err != nil {
			t.Fatal(err)
		}
		waitRunStatus(t, c, run.ID, "completed")
		return recordThread(t, c, thread, run.ID)
	}},
	{"approval", func(t *testing.T) uiRecording {
		c, _, thread := openScenarioWith(t, func(t *testing.T, url string) *oakconfig.Config { return writeApprovalTestConfig(t, url) },
			sseChunks(recallCallStream, toolCallsFinish), textReply("查过了。"))
		ctx := context.Background()
		run, err := startOwnerRun(ctx, c, thread, "查一下 probe")
		if err != nil {
			t.Fatal(err)
		}
		waitRunStatus(t, c, run.ID, "interrupted")
		actions, err := c.pendingAction.List(ctx, 10)
		if err != nil || len(actions) != 1 {
			t.Fatalf("pending actions = %+v, %v", actions, err)
		}
		decide(t, c, actions[0].ActionID, "accept")
		waitRunStatus(t, c, run.ID, "completed")
		return recordThread(t, c, thread, run.ID)
	}},
	{"interjection", func(t *testing.T) uiRecording {
		gate := make(chan struct{})
		var once sync.Once
		t.Cleanup(func() { once.Do(func() { close(gate) }) })
		c, provider, thread := openScenario(t, toolCallChunk("look", "shell", map[string]any{"command": "true"}), textReply("好，也改了颜色。"))
		provider.mu.Lock()
		provider.gates = map[int]chan struct{}{0: gate}
		provider.mu.Unlock()
		ctx := context.Background()
		run, err := startOwnerRun(ctx, c, thread, "改按钮")
		if err != nil {
			t.Fatal(err)
		}
		for provider.requestCount() == 0 {
			time.Sleep(5 * time.Millisecond)
		}
		sendMessage(t, c, thread, "顺便把颜色也改了", sendQueued)
		once.Do(func() { close(gate) })
		waitRunStatus(t, c, run.ID, "completed")
		return recordThread(t, c, thread, run.ID)
	}},
	{"sub_run", func(t *testing.T) uiRecording {
		provider := &routedOpenAI{respond: func(request map[string]any) string {
			if isSubRunRequest(request) {
				if slices.ContainsFunc(requestMessages(request), func(m map[string]any) bool { return m["role"] == "tool" }) {
					return textReply("交回了")
				}
				return toolCallChunk("submit", "submit", map[string]any{"summary": "三处用了旧按钮"})
			}
			calls := modelCalls(request)
			switch {
			case countCalls(calls, "delegate", "start", 0) == 0:
				return toolCallChunk("start", "delegate", map[string]any{"action": "start", "objective": "找出用旧按钮的页面"})
			case strings.Contains(userTexts(request), "[sub_run task 1, attempt 1: succeeded]") && countCalls(calls, "delegate", "accept", 1) == 0:
				return toolCallChunk("accept", "delegate", map[string]any{"action": "accept", "task": 1})
			case countCalls(calls, "delegate", "accept", 1) == 1:
				return textReply("三处页面用了旧按钮。")
			default:
				return textReply("等它回来。")
			}
		}}
		server := httptest.NewServer(provider)
		t.Cleanup(server.Close)
		c, err := NewContainer(context.Background(), writeTestConfig(t, server.URL, "", briefingOff), Options{})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = c.Close() })
		thread, err := c.threads.CreateThread(context.Background(), "旧按钮", "")
		if err != nil {
			t.Fatal(err)
		}
		run, err := startOwnerRun(context.Background(), c, thread.ID, "找找哪里还用旧按钮")
		if err != nil {
			t.Fatal(err)
		}
		waitRunStatusWithin(t, c, run.ID, "completed", 30*time.Second)
		return recordThread(t, c, thread.ID, run.ID)
	}},
	{"failure", func(t *testing.T) uiRecording {
		c, _, thread := openScenario(t)
		run, err := startOwnerRun(context.Background(), c, thread, "改一下样式")
		if err != nil {
			t.Fatal(err)
		}
		waitRunStatusWithin(t, c, run.ID, "failed", 60*time.Second)
		return recordThread(t, c, thread, run.ID)
	}},
	{"stopped", func(t *testing.T) uiRecording {
		c, provider, thread := openScenario(t, sleepCall("build"))
		ctx := context.Background()
		stopped, err := startOwnerRun(ctx, c, thread, "跑一下构建")
		if err != nil {
			t.Fatal(err)
		}
		waitInShell(t, c, thread)
		if err := c.runs.InterruptRun(ctx, stopped.ID); err != nil {
			t.Fatal(err)
		}
		waitRunStatus(t, c, stopped.ID, "failed")
		provider.add(textReply("好，不跑了。"))
		next, err := startOwnerRun(ctx, c, thread, "先不跑了")
		if err != nil {
			t.Fatal(err)
		}
		waitRunStatus(t, c, next.ID, "completed")
		return recordThread(t, c, thread, stopped.ID, next.ID)
	}},
	{"question", func(t *testing.T) uiRecording {
		c, _, thread := openScenario(t,
			toolCallChunk("ask", "ask_operator", map[string]any{
				"title": "按钮的位置", "question": "登录按钮放在哪一边？",
				"options": []map[string]string{{"id": "center", "label": "居中"}, {"id": "right", "label": "靠右"}},
			}),
			textReply("好，放右边。"))
		ctx := context.Background()
		run, err := startOwnerRun(ctx, c, thread, "调一下登录按钮")
		if err != nil {
			t.Fatal(err)
		}
		waitRunStatus(t, c, run.ID, "interrupted")
		actions, err := c.pendingAction.List(ctx, 10)
		if err != nil || len(actions) != 1 {
			t.Fatalf("pending actions = %+v, %v", actions, err)
		}
		answer := api.PendingActionDecisionInput{Decision: core.OperatorQuestionDecisionAnswer, SelectedOptionID: "right"}
		if _, err := c.pendingAction.Decide(ctx, actions[0].ActionID, answer); err != nil {
			t.Fatal(err)
		}
		waitRunStatus(t, c, run.ID, "completed")
		return recordThread(t, c, thread, run.ID)
	}},
	{"resume", func(t *testing.T) uiRecording {
		provider := &fakeOpenAI{replies: []string{sleepCall("build")}}
		server := httptest.NewServer(provider)
		t.Cleanup(server.Close)
		cfg := writeTestConfig(t, server.URL, "", briefingOff)
		first, err := NewContainer(context.Background(), cfg, Options{})
		if err != nil {
			t.Fatal(err)
		}
		thread, err := first.threads.CreateThread(context.Background(), "构建", "")
		if err != nil {
			t.Fatal(err)
		}
		cut, err := startOwnerRun(context.Background(), first, thread.ID, "跑一下构建")
		if err != nil {
			t.Fatal(err)
		}
		cutWhileInShell(t, first, thread.ID)
		provider.add(toolCallChunk("jobs", "job", map[string]any{"action": "list"}), textReply("构建被打断了，重新跑完了。"))
		second := reopen(t, cfg)
		t.Cleanup(func() { _ = second.Close() })
		resumed := waitNewRun(t, second, thread.ID, cut.ID)
		return recordThread(t, second, thread.ID, cut.ID, resumed.RunID)
	}},
}

// openScenario opens a container on the scripted replies with a thread.
func openScenario(t *testing.T, replies ...string) (*Container, *fakeOpenAI, string) {
	t.Helper()
	return openScenarioWith(t, func(t *testing.T, url string) *oakconfig.Config { return writeTestConfig(t, url, "", briefingOff) }, replies...)
}

func openScenarioWith(t *testing.T, configure func(*testing.T, string) *oakconfig.Config, replies ...string) (*Container, *fakeOpenAI, string) {
	t.Helper()
	provider := &fakeOpenAI{replies: replies}
	server := httptest.NewServer(provider)
	t.Cleanup(server.Close)
	c, err := NewContainer(context.Background(), configure(t, server.URL), Options{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = c.Close() })
	thread, err := c.threads.CreateThread(context.Background(), "样式", "")
	if err != nil {
		t.Fatal(err)
	}
	return c, provider, thread.ID
}

// The window's tests replay runs recorded here: ACORN_RECORD_UI_EVENTS=1
// records them again; otherwise each recording must still have the kinds
// of events its run gives now.
func TestTheWindowsRecordedRunsAreCurrent(t *testing.T) {
	record := os.Getenv("ACORN_RECORD_UI_EVENTS") == "1"
	for _, scenario := range uiScenarios {
		t.Run(scenario.name, func(t *testing.T) {
			got := scenario.run(t)
			path := filepath.Join(uiRecordingDir, scenario.name+".json")
			if record {
				data, err := json.MarshalIndent(got, "", "  ")
				if err != nil {
					t.Fatal(err)
				}
				// The runs' directories are temporary; the recording names
				// them from there.
				data = []byte(strings.ReplaceAll(string(data), strings.TrimSuffix(os.TempDir(), "/"), "<tmp>"))
				if err := os.MkdirAll(uiRecordingDir, 0o755); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(path, append(data, '\n'), 0o644); err != nil {
					t.Fatal(err)
				}
				return
			}
			data, err := os.ReadFile(path)
			if err != nil {
				t.Fatalf("read %s (record with ACORN_RECORD_UI_EVENTS=1): %v", path, err)
			}
			var recorded uiRecording
			if err := json.Unmarshal(data, &recorded); err != nil {
				t.Fatal(err)
			}
			if want, have := kindsOf(got), kindsOf(recorded); !slices.Equal(want, have) {
				t.Fatalf("%s records %v, the run now gives %v; record again with ACORN_RECORD_UI_EVENTS=1", path, have, want)
			}
		})
	}
}
