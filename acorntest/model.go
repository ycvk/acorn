// Package acorntest has what end-to-end tests of the kernel, and of products
// built on it, share: a scripted model, a config that points at it, git
// repositories and waits on runs. It imports the kernel's packages only.
package acorntest

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"
)

// Model replays scripted chat completions in request order and records every
// request body. Streaming requests get an SSE script, the others a JSON
// completion.
type Model struct {
	mu       sync.Mutex
	replies  []string
	requests []map[string]any
	// gates holds a reply until the channel for that request is closed.
	gates   map[int]chan struct{}
	rewrite func(reply string, request map[string]any) (string, error)
}

// NewModel scripts replies for the first requests.
func NewModel(replies ...string) *Model {
	return &Model{replies: replies, gates: map[int]chan struct{}{}}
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

// Hold keeps the reply to request i until the returned function is called.
func (m *Model) Hold(i int) (release func()) {
	gate := make(chan struct{})
	m.mu.Lock()
	m.gates[i] = gate
	m.mu.Unlock()
	return func() { close(gate) }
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
	reply, scripted := "", index < len(m.replies)
	if scripted {
		reply = m.replies[index]
	}
	m.mu.Unlock()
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

// Messages returns the messages of a request body.
func Messages(request map[string]any) []map[string]any {
	raw, ok := request["messages"].([]any)
	if !ok {
		return nil
	}
	out := make([]map[string]any, 0, len(raw))
	for _, item := range raw {
		if msg, ok := item.(map[string]any); ok {
			out = append(out, msg)
		}
	}
	return out
}

// ContentText returns the text of a message's content, a string or a list
// of blocks.
func ContentText(content any) string {
	if text, ok := content.(string); ok {
		return text
	}
	blocks, ok := content.([]any)
	if !ok {
		return ""
	}
	var text strings.Builder
	for _, raw := range blocks {
		block, ok := raw.(map[string]any)
		if !ok || block["type"] != "text" {
			continue
		}
		if s, ok := block["text"].(string); ok {
			text.WriteString(s)
		}
	}
	return text.String()
}
