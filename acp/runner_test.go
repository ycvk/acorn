package acp

import (
	"encoding/json"
	"strings"
	"testing"

	sdk "github.com/coder/acp-go-sdk"

	"github.com/ycvk/acorn/core"
)

func TestMCPServersEncodingAndValidation(t *testing.T) {
	empty, err := mcpServers(nil)
	if err != nil {
		t.Fatalf("empty servers: %v", err)
	}
	raw, err := json.Marshal(empty)
	if err != nil || string(raw) != "[]" {
		t.Fatalf("empty JSON = %q, %v", raw, err)
	}

	got, err := mcpServers([]core.AgentMCPServer{
		{Name: "oak", URL: "http://127.0.0.1:9999/mcp", Headers: map[string]string{"X-Role": "captain", "Authorization": "Bearer tok"}},
		{Name: "bare", URL: "http://127.0.0.1:9999/bare"},
	})
	if err != nil {
		t.Fatalf("valid servers: %v", err)
	}
	if len(got) != 2 || got[0].Http == nil || got[1].Http == nil {
		t.Fatalf("servers = %+v", got)
	}
	if h := got[0].Http.Headers; len(h) != 2 || h[0].Name != "Authorization" || h[0].Value != "Bearer tok" || h[1].Name != "X-Role" {
		t.Fatalf("headers = %+v", h)
	}
	rawBare, err := json.Marshal(got[1])
	if err != nil {
		t.Fatalf("marshal bare: %v", err)
	}
	if !strings.Contains(string(rawBare), `"type":"http"`) || !strings.Contains(string(rawBare), `"headers":[]`) {
		t.Fatalf("bare JSON = %s", rawBare)
	}

	for name, input := range map[string][]core.AgentMCPServer{
		"empty name":        {{URL: "http://127.0.0.1:1/mcp"}},
		"empty url":         {{Name: "oak"}},
		"duplicate name":    {{Name: "oak", URL: "http://127.0.0.1:1/a"}, {Name: "oak", URL: "http://127.0.0.1:1/b"}},
		"empty header name": {{Name: "oak", URL: "http://127.0.0.1:1/mcp", Headers: map[string]string{"": "v"}}},
	} {
		t.Run(name, func(t *testing.T) {
			if _, err := mcpServers(input); err == nil {
				t.Fatalf("expected error for %s", name)
			}
		})
	}
}

// An agent's error response is told by its reason in words, never as the
// JSON it came in.
func TestARequestErrorIsToldByItsReason(t *testing.T) {
	for _, tc := range []struct {
		err  *sdk.RequestError
		want string
	}{
		{sdk.NewInternalError(map[string]any{"details": "Claude Code process exited with code 1."}), "agent claude failed session/prompt: Claude Code process exited with code 1."},
		{
			sdk.NewInternalError(map[string]any{"details": "Claude Code process exited with code 1. stderr: [debug] step 1\n[debug] step 2\nError: OAuth session expired.\n"}),
			"agent claude failed session/prompt: Error: OAuth session expired.\n\nClaude Code process exited with code 1. stderr: [debug] step 1\n[debug] step 2\nError: OAuth session expired.",
		},
		{sdk.NewInternalError("the session is gone"), "agent claude failed session/prompt: the session is gone"},
		{sdk.NewInternalError(map[string]any{"error": "no scripted turn 2"}), "agent claude failed session/prompt: no scripted turn 2"},
		{sdk.NewInternalError(nil), "agent claude failed session/prompt: Internal error"},
		{sdk.NewRequestError(-32002, "Resource not found", map[string]any{"sessionId": "s1"}), `agent claude failed session/prompt: Resource not found: {"sessionId":"s1"}`},
	} {
		if got := explainRequest("claude", "session/prompt", tc.err).Error(); got != tc.want {
			t.Errorf("%s is told as %q, want %q", tc.err.Error(), got, tc.want)
		}
	}
}
