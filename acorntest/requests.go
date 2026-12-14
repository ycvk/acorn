package acorntest

import (
	"encoding/json"
	"strings"
)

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

// Text joins the text of every message of a request, one per line.
func Text(request map[string]any) string {
	var b strings.Builder
	for _, msg := range Messages(request) {
		if msg["content"] != nil {
			b.WriteString(ContentText(msg["content"]))
			b.WriteString("\n")
		}
	}
	return b.String()
}

// UserText joins the user messages of a request.
func UserText(request map[string]any) string {
	var out []string
	for _, msg := range Messages(request) {
		if msg["role"] == "user" {
			out = append(out, ContentText(msg["content"]))
		}
	}
	return strings.Join(out, "\n")
}

// ToolResult returns the tool message that answers callID in a request.
func ToolResult(request map[string]any, callID string) (string, bool) {
	for _, msg := range Messages(request) {
		if msg["role"] == "tool" && msg["tool_call_id"] == callID {
			return ContentText(msg["content"]), true
		}
	}
	return "", false
}

// ToolCall is a call the model made earlier in a request's messages.
type ToolCall struct {
	Name string
	Args map[string]any
}

// ToolCalls lists the tool calls of a request's assistant messages.
func ToolCalls(request map[string]any) []ToolCall {
	var calls []ToolCall
	for _, msg := range Messages(request) {
		raw, ok := msg["tool_calls"].([]any)
		if !ok {
			continue
		}
		for _, item := range raw {
			call, ok := item.(map[string]any)
			if !ok {
				continue
			}
			function, ok := call["function"].(map[string]any)
			if !ok {
				continue
			}
			name, ok := function["name"].(string)
			if !ok {
				continue
			}
			var args map[string]any
			if encoded, ok := function["arguments"].(string); ok && json.Unmarshal([]byte(encoded), &args) != nil {
				args = nil
			}
			calls = append(calls, ToolCall{Name: name, Args: args})
		}
	}
	return calls
}

// Tools lists the names of the tools a request offers the model.
func Tools(request map[string]any) []string {
	raw, ok := request["tools"].([]any)
	if !ok {
		return nil
	}
	var names []string
	for _, item := range raw {
		tool, ok := item.(map[string]any)
		if !ok {
			continue
		}
		function, ok := tool["function"].(map[string]any)
		if !ok {
			continue
		}
		if name, ok := function["name"].(string); ok {
			names = append(names, name)
		}
	}
	return names
}

// subAgentPrefix opens the instruction of a sub-run.
const subAgentPrefix = "You are a sub-agent of a personal agent"

// IsSubRun reports whether a request is a sub-run's.
func IsSubRun(request map[string]any) bool {
	messages := Messages(request)
	return len(messages) > 0 && messages[0]["role"] == "system" && strings.HasPrefix(ContentText(messages[0]["content"]), subAgentPrefix)
}
