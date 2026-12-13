// Package acorntest has what end-to-end tests of the kernel, and of products
// built on it, share: a scripted model, a scripted ACP agent, a config that
// points at them, git repositories and waits on runs. It imports the
// kernel's packages only.
package acorntest

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"
)

// Model is a chat completions server for tests: it replays scripted replies
// in request order, or answers each request from what it carries, and
// records every request body. Streaming requests get an SSE script, the
// others a JSON completion.
type Model struct {
	mu       sync.Mutex
	replies  []string
	respond  func(request map[string]any) string
	requests []map[string]any
	// gates holds a reply until the channel for that request is closed.
	gates   map[int]chan struct{}
	rewrite func(reply string, request map[string]any) (string, error)
}

// NewModel scripts replies for the first requests.
func NewModel(replies ...string) *Model {
	return &Model{replies: replies, gates: map[int]chan struct{}{}}
}

// NewRoutedModel answers each request with respond, for runs whose model
// calls interleave.
func NewRoutedModel(respond func(request map[string]any) string) *Model {
	return &Model{respond: respond, gates: map[int]chan struct{}{}}
}

// WithRewrite has rewrite change each reply before it is sent, given the
// request it answers.
func (m *Model) WithRewrite(rewrite func(reply string, request map[string]any) (string, error)) *Model {
	m.rewrite = rewrite
	return m
}

// Add scripts replies for the requests after those already scripted.
func (m *Model) Add(replies ...string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.replies = append(m.replies, replies...)
}

// Hold keeps the reply to request i until release is called; calling it
// again does nothing.
func (m *Model) Hold(i int) (release func()) {
	gate := make(chan struct{})
	m.mu.Lock()
	m.gates[i] = gate
	m.mu.Unlock()
	var once sync.Once
	return func() { once.Do(func() { close(gate) }) }
}

// Request returns the body of request i, or nil before it came.
func (m *Model) Request(i int) map[string]any {
	m.mu.Lock()
	defer m.mu.Unlock()
	if i >= len(m.requests) {
		return nil
	}
	return m.requests[i]
}

// Requests returns the bodies of the requests so far.
func (m *Model) Requests() []map[string]any {
	m.mu.Lock()
	defer m.mu.Unlock()
	return append([]map[string]any(nil), m.requests...)
}

func (m *Model) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if !strings.HasSuffix(r.URL.Path, "/chat/completions") {
		http.Error(w, "unexpected path "+r.URL.Path, http.StatusNotFound)
		return
	}
	body, err := io.ReadAll(r.Body)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	var request map[string]any
	if err := json.Unmarshal(body, &request); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	m.mu.Lock()
	m.requests = append(m.requests, request)
	index := len(m.requests) - 1
	gate := m.gates[index]
	m.mu.Unlock()
	if gate != nil {
		<-gate
	}
	m.mu.Lock()
	reply, scripted := "", index < len(m.replies) || m.respond != nil
	if index < len(m.replies) {
		reply = m.replies[index]
	}
	respond := m.respond
	m.mu.Unlock()
	if respond != nil {
		reply = respond(request)
	}
	if !scripted {
		http.Error(w, fmt.Sprintf("no scripted reply for request %d", index), http.StatusInternalServerError)
		return
	}
	if m.rewrite != nil {
		if reply, err = m.rewrite(reply, request); err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
	}
	if stream, ok := request["stream"].(bool); ok && stream {
		w.Header().Set("Content-Type", "text/event-stream")
	} else {
		w.Header().Set("Content-Type", "application/json")
	}
	// A client that gave up on the reply, such as a run the test stopped,
	// has nothing left to receive it.
	if _, err := io.WriteString(w, reply); err != nil {
		return
	}
}
