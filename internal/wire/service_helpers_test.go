package wire

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/ycvk/acorn/acorntest"
	oakapi "github.com/ycvk/acorn/internal/oak/api"
	oakconfig "github.com/ycvk/acorn/internal/oak/config"

	"github.com/ycvk/acorn/api"
	"github.com/ycvk/acorn/core"
)

// sendOutcome is where an owner message went: a run started on it, it waits
// for the thread's run, or it was sent before under its client id and went
// to a run then.
type sendOutcome string

const (
	sendStarted  sendOutcome = "started"
	sendQueued   sendOutcome = "queued"
	sendRepeated sendOutcome = "repeated"
)

func outcomeOf(sent *api.SentMessage) sendOutcome {
	switch {
	case sent.Queued != nil:
		return sendQueued
	case sent.Repeat:
		return sendRepeated
	default:
		return sendStarted
	}
}

// sendMessage sends the owner's message in a thread under a new client id
// and checks where it went.
func sendMessage(t *testing.T, c *Container, threadID, input string, want sendOutcome) *api.SentMessage {
	t.Helper()
	return sendMessageAs(t, c, threadID, core.NewActionID(), input, nil, want)
}

// sendMessageAs sends the owner's message with files under clientID and
// checks where it went.
func sendMessageAs(t *testing.T, c *Container, threadID, clientID, input string, fileIDs []string, want sendOutcome) *api.SentMessage {
	t.Helper()
	sent, err := c.Services().Runs.SendMessage(context.Background(), threadID, input, fileIDs, clientID)
	if err != nil {
		t.Fatalf("send %q in %s: %v", input, threadID, err)
	}
	if got := outcomeOf(sent); got != want {
		t.Fatalf("send %q in %s: %s, want %s (%+v)", input, threadID, got, want, sent)
	}
	return sent
}

// threadMessages is a thread's messages and the owner messages that wait
// for its run.
type threadMessages struct {
	Items  []oakapi.Message
	Queued []api.QueuedMessage
}

// listMessages reads a thread the way the conversation shows it.
func listMessages(t *testing.T, c *Container, threadID string) threadMessages {
	t.Helper()
	ctx := context.Background()
	items, err := c.Services().Views.ListMessages(ctx, threadID, 100)
	if err != nil {
		t.Fatalf("messages of %s: %v", threadID, err)
	}
	queued, err := c.Services().Threads.QueuedMessages(ctx, threadID)
	if err != nil {
		t.Fatalf("queued messages of %s: %v", threadID, err)
	}
	return threadMessages{Items: items, Queued: queued}
}

// deleteThread deletes a thread the way the owner does.
func deleteThread(t *testing.T, c *Container, threadID string) {
	t.Helper()
	if err := c.Services().Threads.DeleteThread(context.Background(), threadID); err != nil {
		t.Fatalf("delete thread %s: %v", threadID, err)
	}
}

// runDetail reads the events of a run its detail shows.
func runDetail(t *testing.T, c *Container, runID string) *api.RunEventDetail {
	t.Helper()
	detail, err := c.Services().Events.LoadRunEventsForDetail(context.Background(), runID)
	if err != nil {
		t.Fatalf("events of run %s: %v", runID, err)
	}
	return detail
}

// wantMemoryGone fails unless reading the memory answers it is not there:
// unknown, or drawn from a source the owner had forgotten.
func wantMemoryGone(t *testing.T, c *Container, id string) {
	t.Helper()
	_, err := c.Services().Memories.Get(context.Background(), id)
	if !errors.Is(err, core.ErrMemoryNotFound) && !errors.Is(err, core.ErrMemoryExcluded) {
		t.Fatalf("memory %s: err = %v, want it gone", id, err)
	}
}

// wantErr fails unless err is target.
func wantErr(t *testing.T, what string, err, target error) {
	t.Helper()
	if !errors.Is(err, target) {
		t.Fatalf("%s: err = %v, want %v", what, err, target)
	}
}

// newPrivateNetworkServer serves handler on this machine's first private
// IPv4 address. web_fetch never reaches loopback, so a page it fetches must
// not live on 127.0.0.1.
func newPrivateNetworkServer(t *testing.T, handler http.Handler) *httptest.Server {
	t.Helper()
	addrs, err := net.InterfaceAddrs()
	if err != nil {
		t.Fatalf("interface addresses: %v", err)
	}
	for _, addr := range addrs {
		ipNet, ok := addr.(*net.IPNet)
		if !ok || ipNet.IP.To4() == nil || !ipNet.IP.IsPrivate() {
			continue
		}
		listener, err := net.Listen("tcp", net.JoinHostPort(ipNet.IP.String(), "0"))
		if err != nil {
			continue
		}
		server := httptest.NewUnstartedServer(handler)
		server.Listener = listener
		server.Start()
		return server
	}
	t.Fatal("this test needs a private IPv4 address to serve a page on")
	return nil
}

// toolResult finds the tool message answering callID in a model request.
func toolResult(t *testing.T, request map[string]any, callID string) string {
	t.Helper()
	for _, msg := range acorntest.Messages(request) {
		if msg["role"] == "tool" && msg["tool_call_id"] == callID {
			return acorntest.ContentText(msg["content"])
		}
	}
	t.Fatalf("no tool result for %s in request", callID)
	return ""
}

func decodeJSON(t *testing.T, text string, into any) {
	t.Helper()
	if err := json.Unmarshal([]byte(text), into); err != nil {
		t.Fatalf("decode %s: %v", text, err)
	}
}

// sameDir reports whether got names dir, through its symbolic links or not.
func sameDir(t *testing.T, got, dir string) bool {
	t.Helper()
	real, err := filepath.EvalSymlinks(dir)
	if err != nil {
		t.Fatal(err)
	}
	return got == dir || got == real
}

// localDir is <storage_dir>/local, where the kernel's host keeps its files,
// made so a test can put files there before the container opens.
func localDir(t *testing.T, cfg *oakconfig.Config) string {
	t.Helper()
	dir := filepath.Join(cfg.Runtime.StorageDir, "local")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	return dir
}

// agentHome is the agent's own directory, where its relative paths resolve,
// made so a test can put files there before the container opens.
func agentHome(t *testing.T, cfg *oakconfig.Config) string {
	t.Helper()
	dir := filepath.Join(localDir(t, cfg), "home")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	return dir
}

// lastOwnerInput is the text of the last user message a request sends.
func lastOwnerInput(request map[string]any) string {
	messages := acorntest.Messages(request)
	for i := len(messages) - 1; i >= 0; i-- {
		if messages[i]["role"] == "user" {
			return acorntest.ContentText(messages[i]["content"])
		}
	}
	return ""
}

// countCalls counts the calls of a tool with action, on task when it is set.
func countCalls(calls []acorntest.ToolCall, name, action string, task float64) int {
	n := 0
	for _, call := range calls {
		if call.Name == name && call.Args["action"] == action && (task == 0 || call.Args["task"] == task) {
			n++
		}
	}
	return n
}

func messageLines(listed threadMessages) []string {
	lines := make([]string, len(listed.Items))
	for i, item := range listed.Items {
		lines[i] = item.Role + ":" + item.Content.Text
	}
	return lines
}

func waitRunStatusWithin(t *testing.T, c *Container, runID, want string, within time.Duration) {
	t.Helper()
	deadline := time.Now().Add(within)
	for {
		run, err := c.runs.GetRun(context.Background(), runID)
		if err != nil {
			t.Fatalf("get run: %v", err)
		}
		if run.Status == want {
			return
		}
		if (run.Status == "failed" && want != "failed") || time.Now().After(deadline) {
			events, err := c.store.LoadEvents(context.Background(), runID)
			t.Fatalf("run %s status = %s, want %s; events: %s (%v)", runID, run.Status, want, acorntest.EventKinds(events), err)
		}
		time.Sleep(20 * time.Millisecond)
	}
}
