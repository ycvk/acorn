package ui

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/ycvk/acorn/internal/api"
	"github.com/ycvk/acorn/internal/core"
	oakapi "github.com/ycvk/acorn/internal/oak/api"
)

// recording is a thread as internal/wire recorded it from scripted runs:
// its messages after the runs, and the events of each run.
type recording struct {
	Messages []api.Message
	Runs     []struct {
		RunID  string             `json:"run_id"`
		Events []core.EventRecord `json:"events"`
	}
}

func loadRecording(t *testing.T, name string) recording {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("testdata", "runs", name+".json"))
	if err != nil {
		t.Fatal(err)
	}
	var r recording
	if err := json.Unmarshal(data, &r); err != nil {
		t.Fatal(err)
	}
	return r
}

// events are the recording's events as clients receive them.
func (r recording) events(t *testing.T) []api.RunEvent {
	t.Helper()
	var events []api.RunEvent
	for _, run := range r.Runs {
		for _, record := range run.Events {
			event, err := api.ProjectRunEvent(record, oakapi.Events{})
			if err != nil {
				t.Fatalf("project %s: %v", record.Kind, err)
			}
			events = append(events, event)
		}
	}
	return events
}

// replay is the conversation the window shows while it follows the
// recording's last run: its messages without that run's reply, then every
// run's events.
func (r recording) replay(t *testing.T) Conversation {
	t.Helper()
	last := r.Runs[len(r.Runs)-1].RunID
	c := NewConversation(Conversation{}, r.Messages, last)
	for _, event := range r.events(t) {
		var err error
		if c, err = Apply(c, event); err != nil {
			t.Fatal(err)
		}
	}
	return c
}

// describe writes rows as lines a test compares.
func describe(rows []Row) []string {
	lines := make([]string, 0, len(rows))
	for _, row := range rows {
		switch row.Kind {
		case RowOwner:
			lines = append(lines, "owner: "+row.Text)
		case RowWake:
			lines = append(lines, "wake: "+row.Text)
		case RowReply:
			mark := ""
			if row.Streaming {
				mark = "…"
			}
			lines = append(lines, "reply: "+row.Text+mark)
		case RowSteps:
			var steps []string
			for _, step := range row.Steps {
				text := step.Tool + " " + step.Summary + " " + step.Outcome
				if step.Error != "" {
					text += " (error)"
				}
				steps = append(steps, text)
			}
			lines = append(lines, "steps: "+strings.Join(steps, " | "))
		case RowPlan:
			var steps []string
			for _, step := range row.Plan {
				steps = append(steps, step.Label+" "+step.Status)
			}
			lines = append(lines, "plan: "+strings.Join(steps, ", "))
		case RowSubRun:
			lines = append(lines, fmt.Sprintf("task %d: %s %s %s", row.SubRun.Task, row.SubRun.Objective, row.SubRun.State, row.SubRun.Summary))
		case RowNote:
			lines = append(lines, "note: "+row.Text)
		case RowEnd:
			lines = append(lines, "end: "+map[RunEnd]string{EndFailed: "failed", EndStopped: "stopped", EndCut: "cut"}[row.End])
		}
	}
	return lines
}

// The window follows recorded runs as they went, then settles on the
// thread's messages: a run's rows stand in the same order either way, and
// what a run that did not finish did stays, with how it ended.
func TestTheWindowFollowsRecordedRuns(t *testing.T) {
	for _, tc := range []struct {
		name          string
		state         RunState
		live, settled []string
	}{
		{name: "reply", live: []string{"owner: 把登录按钮居中", "reply: 改好了，登录页的按钮现在居中。"}},
		{name: "tools", live: []string{
			"owner: 改一下样式",
			"plan: 看看文件 done, 改样式 pending",
			"steps: shell printf 'a.css\\n' succeeded | files missing.css failed (error) | files a.css succeeded",
			"reply: 样式改好了。",
		}},
		{name: "approval", live: []string{"owner: 查一下 probe", "steps: recall probe failed (error)", "note: 批准了 recall", "reply: 查过了。"}},
		{name: "question", live: []string{
			"owner: 调一下登录按钮",
			"steps: ask_operator 按钮的位置 succeeded",
			"note: 回答「登录按钮放在哪一边？」：靠右",
			"reply: 好，放右边。",
		}},
		{name: "interjection", live: []string{"owner: 改按钮", "owner: 顺便把颜色也改了", "steps: shell true succeeded", "reply: 好，也改了颜色。"}},
		{
			name: "sub_run",
			live: []string{
				"owner: 找找哪里还用旧按钮",
				"steps: delegate 找出用旧按钮的页面 succeeded | delegate  succeeded",
				"task 1: 找出用旧按钮的页面 accepted 三处用了旧按钮",
				"reply: 等它回来。",
				"reply: 三处页面用了旧按钮。",
			},
			settled: []string{
				"owner: 找找哪里还用旧按钮",
				"steps: delegate 找出用旧按钮的页面 succeeded | delegate  succeeded",
				"task 1: 找出用旧按钮的页面 accepted 三处用了旧按钮",
				"reply: 等它回来。\n\n三处页面用了旧按钮。",
			},
		},
		{name: "failure", state: RunFailed, live: []string{"owner: 改一下样式", "end: failed"}},
		{name: "stopped", live: []string{
			"owner: 跑一下构建",
			"steps: shell sleep 30 cut",
			"end: stopped",
			"owner: 先不跑了",
			"reply: 好，不跑了。",
		}},
		{name: "resume", live: []string{
			"owner: 跑一下构建",
			"steps: shell sleep 30 cut",
			"end: cut",
			"wake: Oak 退出时上一个 run 停在半路，这个 run 接着做",
			"steps: job  succeeded",
			"reply: 构建被打断了，重新跑完了。",
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := loadRecording(t, tc.name)
			live := r.replay(t)
			if live.State != tc.state {
				t.Fatalf("state = %d (%s), want %d", live.State, live.Error, tc.state)
			}
			if got := describe(live.Rows); !slices.Equal(got, tc.live) {
				t.Fatalf("live rows:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(tc.live, "\n"))
			}
			want := tc.settled
			if want == nil {
				want = tc.live
			}
			settled := Settle(live, r.Messages)
			if got := describe(settled.Rows); !slices.Equal(got, want) {
				t.Fatalf("settled rows:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
			}
			if settled.State != live.State || settled.RunID != live.RunID {
				t.Fatalf("settling changed the run: %+v", settled)
			}
			// A thread opened later has the same rows from its messages alone.
			if got := describe(NewConversation(Conversation{}, r.Messages, "").Rows); !slices.Equal(got, want) {
				t.Fatalf("rows from messages:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
			}
		})
	}
}

// A run the owner stopped is told apart from one that failed, and the keys
// of a run's rows stay as it settles, so what the owner opened stays open.
func TestAStoppedRunIsNotAFailure(t *testing.T) {
	r := loadRecording(t, "stopped")
	c := NewConversation(Conversation{}, r.Messages[:1], r.Runs[0].RunID)
	var err error
	for _, record := range r.Runs[0].Events {
		event, perr := api.ProjectRunEvent(record, oakapi.Events{})
		if perr != nil {
			t.Fatal(perr)
		}
		if c, err = Apply(c, event); err != nil {
			t.Fatal(err)
		}
	}
	if c.State != RunStopped || c.Error != core.ErrRunStopped.Error() {
		t.Fatalf("stopped run = %d %q", c.State, c.Error)
	}
	keys := func(rows []Row) []string {
		out := make([]string, 0, len(rows))
		for _, row := range rows {
			out = append(out, row.Key)
		}
		return out
	}
	if live, settled := keys(c.Rows), keys(Settle(c, r.Messages[:2]).Rows); !slices.Equal(live, settled) {
		t.Fatalf("keys while live %v, settled %v", live, settled)
	}
}

// A note about a view comes from events alone and stays as the thread's
// messages are read again.
func TestViewNotesStayAsTheConversationIsReadAgain(t *testing.T) {
	r := loadRecording(t, "reply")
	run := r.Runs[0].RunID
	c := r.replay(t)
	c = c.put(Row{Key: viewNote + run + ":7", Kind: RowNote, RunID: run, Text: "这里有一个视图"})
	want := []string{"owner: 把登录按钮居中", "note: 这里有一个视图", "reply: 改好了，登录页的按钮现在居中。"}
	if got := describe(Settle(c, r.Messages).Rows); !slices.Equal(got, want) {
		t.Fatalf("settled rows = %q", got)
	}
	if got := describe(NewConversation(c, r.Messages, "run_next").Rows); !slices.Equal(got, want) {
		t.Fatalf("rows as the next run starts = %q", got)
	}
}

// A message a run Oak woke takes while it goes follows what woke it, as the
// thread's messages list them, and comes before what the run did.
func TestAMessageTakenByAWokenRunFollowsWhatWokeIt(t *testing.T) {
	c := Conversation{RunID: "run_1", Rows: []Row{{Key: "message:1", Kind: RowWake, RunID: "run_1", Text: "早安"}}}
	for seq, event := range []api.RunEvent{
		{Type: "tool.call.started", Data: api.ToolCallData{ToolCallID: "a", ToolName: "shell", Summary: "true"}},
		{Type: "run.input", Data: api.RunInputData{MessageID: "2", Text: "顺便看看天气"}},
	} {
		event.RunID, event.Seq = "run_1", int64(seq+1)
		var err error
		if c, err = Apply(c, event); err != nil {
			t.Fatal(err)
		}
	}
	if got, want := describe(c.Rows), []string{"wake: 早安", "owner: 顺便看看天气", "steps: shell true running"}; !slices.Equal(got, want) {
		t.Fatalf("rows = %q, want %q", got, want)
	}
}

// What a tool was called with and returned reads as lines, with the text of
// its strings as written.
func TestToolTextReadsAsLines(t *testing.T) {
	for text, want := range map[string]string{
		`{"command":"git status \u0026\u0026 ls"}`:                                    "command: git status && ls",
		`{"state":"exited","exit_code":0,"output":"a.css\nb.css\n","tags":["x","y"]}`: "state: exited\nexit_code: 0\noutput:\na.css\nb.css\ntags: [\n  \"x\",\n  \"y\"\n]",
		"plain text": "plain text",
		`{"cut off`:  `{"cut off`,
	} {
		if got := readable(text); got != want {
			t.Errorf("readable(%s) = %q, want %q", text, got, want)
		}
	}
}

// A reply streams into one row, marked until the run ends; a run Oak cut
// off as it quit is told apart from one that failed.
func TestARunIsFollowedAsItGoes(t *testing.T) {
	r := loadRecording(t, "reply")
	events := r.events(t)
	c := NewConversation(Conversation{}, r.Messages, r.Runs[0].RunID)
	var err error
	for _, event := range events[:len(events)-1] {
		if c, err = Apply(c, event); err != nil {
			t.Fatal(err)
		}
	}
	if got := describe(c.Rows); !slices.Equal(got, []string{"owner: 把登录按钮居中", "reply: 改好了，登录页的按钮现在居中。…"}) || c.State != RunRunning {
		t.Fatalf("rows while running = %q, state %d", got, c.State)
	}
	resume := loadRecording(t, "resume")
	c = NewConversation(Conversation{}, nil, "")
	for _, event := range resume.events(t) {
		if c, err = Apply(c, event); err != nil {
			t.Fatal(err)
		}
		if event.Type == "run.failed" {
			break
		}
	}
	if c.State != RunCut || c.Error != core.ErrShuttingDown.Error() {
		t.Fatalf("cut run = %d %q", c.State, c.Error)
	}
}

// Every kind of event the two projections give clients is one the window
// takes in; a kind added to either fails here until the window knows it.
func TestTheWindowKnowsEveryEventKind(t *testing.T) {
	payload := map[string]any{
		"input": "x", "assistant_delta": map[string]any{"delta": "x", "message_id": "m"}, "message": map[string]any{},
		"error": "e", "interrupt": map[string]any{}, "targets": map[string]any{}, "queued_id": "q", "message_id": "m", "text": "t",
		"action_id": "a", "tool_name": "shell", "arguments": "{}", "decision": "accept", "question": "q", "tool_call_id": "c",
		"task": 1.0, "attempt": 1.0, "state": core.SubRunStateRunning, "objective": "o",
		"steps": []any{map[string]any{"label": "l", "status": "pending"}}, "view": map[string]any{"id": "v", "title": "t"},
	}
	kinds := (oakapi.Events{}).Kinds()
	if len(kinds) < 20 {
		t.Fatalf("kinds = %v", kinds)
	}
	for _, kind := range kinds {
		event, err := api.ProjectRunEvent(core.EventRecord{RunID: "run_1", Sequence: 1, Kind: kind, Payload: payload}, oakapi.Events{})
		if err != nil {
			t.Fatalf("project %s: %v", kind, err)
		}
		if _, err := Apply(Conversation{}, event); err != nil {
			t.Errorf("%s: %v", kind, err)
		}
	}
	if _, err := Apply(Conversation{}, api.RunEvent{RunID: "run_1", Seq: 1, Type: "run.new_kind", Data: struct{}{}}); err == nil {
		t.Fatal("an event of an unknown kind was taken in")
	}
}
