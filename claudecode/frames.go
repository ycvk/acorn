package claudecode

import (
	"encoding/json"
	"fmt"
	"strings"
)

// frame is a line Claude Code writes on its standard output, decoded as far
// as the driver reads it. Kind is the line's type, and Subtype its subtype;
// other fields are set for the kinds that carry them.
type frame struct {
	Type      string `json:"type"`
	Subtype   string `json:"subtype"`
	SessionID string `json:"session_id"`

	// system: session_state_changed has State; init has Model and
	// PermissionMode, and status may have PermissionMode; task_notification
	// has Summary. command_lifecycle has CommandUUID and State.
	State          string `json:"state"`
	Model          string `json:"model"`
	PermissionMode string `json:"permissionMode"`
	Summary        string `json:"summary"`
	CommandUUID    string `json:"command_uuid"`

	// stream_event, assistant and user. ParentToolUseID is set for what a
	// subagent says. Error is set on an assistant message that reports an
	// API error instead of the model's reply.
	Event           *streamEvent    `json:"event"`
	ParentToolUseID *string         `json:"parent_tool_use_id"`
	Message         *message        `json:"message"`
	Error           json.RawMessage `json:"error"`

	// result. Result and Errors are read as text when they are.
	IsError    bool            `json:"is_error"`
	Result     json.RawMessage `json:"result"`
	Errors     json.RawMessage `json:"errors"`
	Usage      map[string]any  `json:"usage"`
	ModelUsage map[string]any  `json:"modelUsage"`
	CostUSD    float64         `json:"total_cost_usd"`

	// rate_limit_event
	RateLimit *rateLimitInfo `json:"rate_limit_info"`

	// control_request, control_cancel_request and control_response.
	RequestID string           `json:"request_id"`
	Request   json.RawMessage  `json:"request"`
	Response  *controlResponse `json:"response"`
}

type streamEvent struct {
	Type string `json:"type"`
	// Message is the message a message_start opens, with the model and what
	// the call read.
	Message *struct {
		Model string `json:"model"`
		Usage struct {
			Input         int64 `json:"input_tokens"`
			CacheCreation int64 `json:"cache_creation_input_tokens"`
			CacheRead     int64 `json:"cache_read_input_tokens"`
		} `json:"usage"`
	} `json:"message"`
	ContentBlock *struct {
		Type string `json:"type"`
	} `json:"content_block"`
	Delta *struct {
		Type     string `json:"type"`
		Text     string `json:"text"`
		Thinking string `json:"thinking"`
	} `json:"delta"`
}

// contextWindows are the context windows of the models a result reports the
// session's usage of, by the model's name as messages give it.
func (f frame) contextWindows() map[string]int64 {
	windows := map[string]int64{}
	for name, usage := range f.ModelUsage {
		fields, ok := usage.(map[string]any)
		if !ok {
			continue
		}
		window, ok := fields["contextWindow"].(float64)
		if !ok || window <= 0 {
			continue
		}
		windows[name] = int64(window)
		if canonical, ok := fields["canonicalModel"].(string); ok && f.ModelUsage[canonical] == nil {
			windows[canonical] = int64(window)
		}
	}
	return windows
}

// message is an assistant or user message. Its content is text for a plain
// user message and blocks otherwise.
type message struct {
	Content json.RawMessage `json:"content"`
}

// block is a block of a message's content.
type block struct {
	Type     string          `json:"type"`
	Text     string          `json:"text"`
	Thinking string          `json:"thinking"`
	ID       string          `json:"id"`
	Name     string          `json:"name"`
	Input    json.RawMessage `json:"input"`
	ToolUse  string          `json:"tool_use_id"`
	Content  json.RawMessage `json:"content"`
	IsError  bool            `json:"is_error"`
}

// blocks is the content of a message as blocks; plain text has none.
func (m *message) blocks() ([]block, error) {
	if m == nil || len(m.Content) == 0 || m.Content[0] != '[' {
		return nil, nil
	}
	var blocks []block
	if err := json.Unmarshal(m.Content, &blocks); err != nil {
		return nil, fmt.Errorf("message content: %w", err)
	}
	return blocks, nil
}

// text is what a tool result says: its text, or the text of its blocks.
func (b block) text() string {
	if len(b.Content) == 0 {
		return ""
	}
	var text string
	if json.Unmarshal(b.Content, &text) == nil {
		return text
	}
	var parts []struct {
		Type string `json:"type"`
		Text string `json:"text"`
	}
	if json.Unmarshal(b.Content, &parts) != nil {
		return string(b.Content)
	}
	var texts []string
	for _, part := range parts {
		if part.Type == "text" && part.Text != "" {
			texts = append(texts, part.Text)
		}
	}
	return strings.Join(texts, "\n")
}

type rateLimitInfo struct {
	Status  string                     `json:"status"`
	Windows map[string]rateLimitWindow `json:"unifiedWindows"`
}

type rateLimitWindow struct {
	Utilization float64 `json:"utilization"`
	ResetsAt    int64   `json:"resetsAt"`
	Status      string  `json:"status"`
}

// controlResponse answers a control request: success with its response, or
// error with the reason.
type controlResponse struct {
	Subtype   string          `json:"subtype"`
	RequestID string          `json:"request_id"`
	Response  json.RawMessage `json:"response"`
	Error     string          `json:"error"`
}

// canUseTool is Claude Code's request to allow a tool call. MCPServer is the
// server of an MCP tool, by its name and where Claude Code got it from.
type canUseTool struct {
	Subtype     string          `json:"subtype"`
	ToolName    string          `json:"tool_name"`
	Input       json.RawMessage `json:"input"`
	ToolUseID   string          `json:"tool_use_id"`
	Description string          `json:"description"`
	MCPServer   *struct {
		Name   string `json:"name"`
		Source string `json:"source"`
	} `json:"mcp_server"`
}

// decodeFrame decodes a line Claude Code wrote. A line that is not a JSON
// object fails: Claude Code writes nothing else on its standard output.
func decodeFrame(line []byte) (frame, error) {
	var f frame
	if err := json.Unmarshal(line, &f); err != nil {
		return frame{}, fmt.Errorf("the agent wrote a line the kernel cannot read: %w: %.200s", err, line)
	}
	return f, nil
}

// apiError is the code of the API error an assistant message reports, empty
// for the model's reply.
func (f frame) apiError() string {
	var code string
	if json.Unmarshal(f.Error, &code) != nil {
		return ""
	}
	return code
}

// failure is what a result that ended in error says: its result text, or
// its errors.
func (f frame) failure() string {
	var text string
	if json.Unmarshal(f.Result, &text) == nil && strings.TrimSpace(text) != "" {
		return strings.TrimSpace(text)
	}
	var errs []string
	if json.Unmarshal(f.Errors, &errs) == nil && len(errs) > 0 {
		return strings.Join(errs, "\n")
	}
	if f.Subtype != "" && f.Subtype != "success" {
		return f.Subtype
	}
	return "Claude Code ended the turn with an error"
}

func (f frame) is(kind, subtype string) bool {
	return f.Type == kind && f.Subtype == subtype
}

// stateChange reports the session state a session_state_changed frame
// reports, and false for other frames.
func (f frame) stateChange() (string, bool) {
	if !f.is("system", "session_state_changed") {
		return "", false
	}
	return f.State, true
}

// topLevel reports whether the frame is the main agent's, not a subagent's.
func (f frame) topLevel() bool {
	return f.ParentToolUseID == nil || *f.ParentToolUseID == ""
}

// requestSubtype is the subtype of a control request Claude Code sends.
func (f frame) requestSubtype() string {
	var r struct {
		Subtype string `json:"subtype"`
	}
	if json.Unmarshal(f.Request, &r) != nil {
		return ""
	}
	return r.Subtype
}
