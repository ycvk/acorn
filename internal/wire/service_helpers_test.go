package wire

import (
	"context"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"testing"

	oakapi "github.com/ycvk/acorn/internal/oak/api"

	"github.com/ycvk/acorn/internal/api"
	"github.com/ycvk/acorn/internal/core"
	"github.com/ycvk/acorn/internal/oak/domain"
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

// runEvents reads the events of a run its detail shows.
func runEvents(t *testing.T, c *Container, runID string) []api.RunEvent {
	t.Helper()
	return runDetail(t, c, runID).Events
}

// wantMemoryGone fails unless reading the memory answers it is not there:
// unknown, or drawn from a source the owner had forgotten.
func wantMemoryGone(t *testing.T, c *Container, id string) {
	t.Helper()
	_, err := c.Services().Memories.Get(context.Background(), id)
	if !errors.Is(err, domain.ErrMemoryNotFound) && !errors.Is(err, core.ErrMemoryExcluded) {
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

// requestImageURLs lists the image URLs a chat completions request sends.
func requestImageURLs(request map[string]any) []string {
	var urls []string
	for _, msg := range requestMessages(request) {
		parts, _ := msg["content"].([]any)
		for _, raw := range parts {
			part, _ := raw.(map[string]any)
			if image, ok := part["image_url"].(map[string]any); ok {
				urls = append(urls, image["url"].(string))
			}
		}
	}
	return urls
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
	for _, msg := range requestMessages(request) {
		if msg["role"] == "tool" && msg["tool_call_id"] == callID {
			return chatContentText(msg["content"])
		}
	}
	t.Fatalf("no tool result for %s in request", callID)
	return ""
}
