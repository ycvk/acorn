package codex

import (
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/ycvk/acorn/core"
)

// rpcMessage is a JSON-RPC 2.0 frame exchanged over stdio with codex app-server.
// It may be a client response (ID set, Method empty), a server request (ID and
// Method both set), or a server notification (ID empty, Method set).
type rpcMessage struct {
	JSONRPC string          `json:"jsonrpc,omitempty"`
	ID      json.RawMessage `json:"id,omitempty"`
	Method  string          `json:"method,omitempty"`
	Params  json.RawMessage `json:"params,omitempty"`
	Result  json.RawMessage `json:"result,omitempty"`
	Error   *rpcError       `json:"error,omitempty"`
}

type rpcError struct {
	Code    int             `json:"code"`
	Message string          `json:"message"`
	Data    json.RawMessage `json:"data,omitempty"`
}

func (e *rpcError) Error() string {
	if e == nil {
		return ""
	}
	if e.Message != "" {
		return fmt.Sprintf("json-rpc error %d: %s", e.Code, e.Message)
	}
	return fmt.Sprintf("json-rpc error %d", e.Code)
}

func decodeMessage(line []byte) (rpcMessage, error) {
	var msg rpcMessage
	if err := json.Unmarshal(line, &msg); err != nil {
		return rpcMessage{}, fmt.Errorf("the agent wrote a line the kernel cannot read: %w: %.200s", err, line)
	}
	return msg, nil
}

func idKey(raw json.RawMessage) string {
	return strings.TrimSpace(string(raw))
}

func (m rpcMessage) isResponse() bool {
	return m.Method == "" && len(m.ID) > 0 && string(m.ID) != "null"
}

func (m rpcMessage) isRequest() bool {
	return m.Method != "" && len(m.ID) > 0 && string(m.ID) != "null"
}

func (m rpcMessage) isNotification() bool {
	return m.Method != "" && (len(m.ID) == 0 || string(m.ID) == "null")
}

// initializeResult is the subset of Codex's initialize response the driver
// reads.
type initializeResult struct {
	UserAgent string `json:"userAgent"`
}

// parseUserAgentVersion extracts the Codex version from initialize.userAgent,
// such as "0.180.0" from "acorn/0.180.0 (Mac OS 27.2.1; arm64) ...".
func parseUserAgentVersion(userAgent string) string {
	first, _, _ := strings.Cut(strings.TrimSpace(userAgent), " ")
	_, ver, ok := strings.Cut(first, "/")
	if !ok {
		return ""
	}
	return strings.TrimSpace(ver)
}

// olderThan reports whether version is older than min, comparing their dotted
// numbers; an unparseable version is treated as older.
func olderThan(version, min string) bool {
	parse := func(v string) []int {
		v, _, _ = strings.Cut(strings.TrimSpace(v), " ")
		v, _, _ = strings.Cut(v, "-")
		if v == "" {
			return nil
		}
		parts := strings.Split(v, ".")
		nums := make([]int, 0, len(parts))
		for _, part := range parts {
			n, err := strconv.Atoi(part)
			if err != nil {
				return nil
			}
			nums = append(nums, n)
		}
		return nums
	}
	have, want := parse(version), parse(min)
	if have == nil {
		return true
	}
	for i := 0; i < len(have) || i < len(want); i++ {
		var a, b int
		if i < len(have) {
			a = have[i]
		}
		if i < len(want) {
			b = want[i]
		}
		if a != b {
			return a < b
		}
	}
	return false
}

// modelInfo is one model returned by model/list.
type modelInfo struct {
	ID                        string                `json:"id"`
	Model                     string                `json:"model"`
	DisplayName               string                `json:"displayName"`
	Description               string                `json:"description"`
	Hidden                    bool                  `json:"hidden"`
	IsDefault                 bool                  `json:"isDefault"`
	DefaultReasoningEffort    string                `json:"defaultReasoningEffort"`
	SupportedReasoningEfforts []reasoningEffortSpec `json:"supportedReasoningEfforts"`
}

type reasoningEffortSpec struct {
	ReasoningEffort string `json:"reasoningEffort"`
	Description     string `json:"description"`
}

type modelListResult struct {
	Data       []modelInfo `json:"data"`
	NextCursor string      `json:"nextCursor"`
}

type threadEnvelope struct {
	Thread struct {
		ID string `json:"id"`
	} `json:"thread"`
	Model           string `json:"model"`
	ReasoningEffort string `json:"reasoningEffort"`
}

type turnEnvelope struct {
	Turn turnPayload `json:"turn"`
}

type turnPayload struct {
	ID     string     `json:"id"`
	Status string     `json:"status"`
	Error  *turnError `json:"error"`
}

type turnError struct {
	Message           string          `json:"message"`
	AdditionalDetails string          `json:"additionalDetails"`
	CodexErrorInfo    json.RawMessage `json:"codexErrorInfo"`
}

// codexErrorCode extracts the error tag and optional HTTP status code from
// TurnError.codexErrorInfo.
func (e *turnError) codexErrorCode() (code string, status int) {
	if e == nil || len(e.CodexErrorInfo) == 0 || string(e.CodexErrorInfo) == "null" {
		return "", 0
	}
	if json.Unmarshal(e.CodexErrorInfo, &code) == nil && code != "" {
		return code, 0
	}
	var obj map[string]struct {
		HTTPStatusCode int `json:"httpStatusCode"`
	}
	if json.Unmarshal(e.CodexErrorInfo, &obj) == nil {
		for k, v := range obj {
			return k, v.HTTPStatusCode
		}
	}
	return "", 0
}

func (e *turnError) isAuth() bool {
	if e == nil {
		return false
	}
	code, status := e.codexErrorCode()
	return code == "unauthorized" || status == 401
}

// formatTurnError formats a Codex TurnError preserving its structured
// codexErrorInfo tag and HTTP status code so downstream classifiers can tell
// auth, quota and rate-limit failures apart.
func formatTurnError(e *turnError) string {
	if e == nil {
		return "Codex ended the turn with an error"
	}
	code, status := e.codexErrorCode()
	var parts []string
	if code != "" {
		if status > 0 {
			parts = append(parts, fmt.Sprintf("%s (HTTP %d)", code, status))
		} else {
			parts = append(parts, code)
		}
	} else if status > 0 {
		parts = append(parts, fmt.Sprintf("HTTP %d", status))
	}
	if msg := strings.TrimSpace(e.Message); msg != "" {
		parts = append(parts, msg)
	}
	if extra := strings.TrimSpace(e.AdditionalDetails); extra != "" && !strings.Contains(e.Message, extra) {
		parts = append(parts, extra)
	}
	if len(parts) == 0 {
		return "Codex ended the turn with an error"
	}
	return strings.Join(parts, ": ")
}

type turnNotification struct {
	ThreadID string      `json:"threadId"`
	Turn     turnPayload `json:"turn"`
}

type errorNotification struct {
	ThreadID  string     `json:"threadId"`
	TurnID    string     `json:"turnId"`
	WillRetry bool       `json:"willRetry"`
	Error     *turnError `json:"error"`
}

type itemNotification struct {
	ThreadID string     `json:"threadId"`
	TurnID   string     `json:"turnId"`
	Item     threadItem `json:"item"`
}

type threadItem struct {
	ID               string             `json:"id"`
	Type             string             `json:"type"`
	Text             string             `json:"text"`
	Status           string             `json:"status"`
	Command          string             `json:"command"`
	Cwd              string             `json:"cwd"`
	AggregatedOutput string             `json:"aggregatedOutput"`
	ExitCode         *int               `json:"exitCode"`
	Changes          []fileUpdateChange `json:"changes"`
	Server           string             `json:"server"`
	Tool             string             `json:"tool"`
	Arguments        json.RawMessage    `json:"arguments"`
	Result           json.RawMessage    `json:"result"`
	Error            json.RawMessage    `json:"error"`
	Query            string             `json:"query"`
}

type fileUpdateChange struct {
	Path string          `json:"path"`
	Kind json.RawMessage `json:"kind"`
	Diff string          `json:"diff"`
}

func (c fileUpdateChange) kindType() string {
	var obj struct {
		Type string `json:"type"`
	}
	if json.Unmarshal(c.Kind, &obj) == nil && obj.Type != "" {
		return obj.Type
	}
	var s string
	if json.Unmarshal(c.Kind, &s) == nil {
		return s
	}
	return ""
}

type deltaNotification struct {
	ThreadID string `json:"threadId"`
	TurnID   string `json:"turnId"`
	ItemID   string `json:"itemId"`
	Delta    string `json:"delta"`
}

type fileChangePatchUpdatedNotification struct {
	ThreadID string             `json:"threadId"`
	TurnID   string             `json:"turnId"`
	ItemID   string             `json:"itemId"`
	Changes  []fileUpdateChange `json:"changes"`
}

type turnPlanNotification struct {
	ThreadID    string `json:"threadId"`
	TurnID      string `json:"turnId"`
	Explanation string `json:"explanation"`
	Plan        []struct {
		Step   string `json:"step"`
		Status string `json:"status"`
	} `json:"plan"`
}

type tokenUsageNotification struct {
	ThreadID   string `json:"threadId"`
	TurnID     string `json:"turnId"`
	TokenUsage struct {
		ModelContextWindow int64               `json:"modelContextWindow"`
		Last               tokenUsageBreakdown `json:"last"`
		Total              tokenUsageBreakdown `json:"total"`
	} `json:"tokenUsage"`
}

type tokenUsageBreakdown struct {
	TotalTokens           int64 `json:"totalTokens"`
	InputTokens           int64 `json:"inputTokens"`
	CachedInputTokens     int64 `json:"cachedInputTokens"`
	CacheWriteInputTokens int64 `json:"cacheWriteInputTokens"`
	OutputTokens          int64 `json:"outputTokens"`
	ReasoningOutputTokens int64 `json:"reasoningOutputTokens"`
}

func (b tokenUsageBreakdown) asMap() map[string]any {
	return map[string]any{
		"total_tokens":             b.TotalTokens,
		"input_tokens":             b.InputTokens,
		"cached_input_tokens":      b.CachedInputTokens,
		"cache_write_input_tokens": b.CacheWriteInputTokens,
		"output_tokens":            b.OutputTokens,
		"reasoning_output_tokens":  b.ReasoningOutputTokens,
	}
}

type rateLimitsNotification struct {
	RateLimits *rateLimitSnapshot `json:"rateLimits"`
}

type rateLimitSnapshot struct {
	LimitID              string           `json:"limitId"`
	Primary              *rateLimitWindow `json:"primary"`
	Secondary            *rateLimitWindow `json:"secondary"`
	RateLimitReachedType string           `json:"rateLimitReachedType"`
}

type rateLimitWindow struct {
	UsedPercent        int   `json:"usedPercent"`
	WindowDurationMins int64 `json:"windowDurationMins"`
	ResetsAt           int64 `json:"resetsAt"`
}

func (s rateLimitSnapshot) toAgentLimits() core.AgentLimits {
	status := "allowed"
	if s.RateLimitReachedType != "" {
		status = "rejected"
	}
	var windows []core.AgentLimitWindow
	appendWindow := func(fallback string, w *rateLimitWindow) {
		if w == nil {
			return
		}
		name := windowName(fallback, w.WindowDurationMins)
		winStatus := "allowed"
		if w.UsedPercent >= 100 {
			winStatus = "rejected"
			status = "rejected"
		}
		var resets time.Time
		if w.ResetsAt > 0 {
			resets = time.Unix(w.ResetsAt, 0).UTC()
		}
		windows = append(windows, core.AgentLimitWindow{
			Name:        name,
			Utilization: float64(w.UsedPercent) / 100.0,
			ResetsAt:    resets,
			Status:      winStatus,
		})
	}
	appendWindow("primary", s.Primary)
	appendWindow("secondary", s.Secondary)
	return core.AgentLimits{Status: status, Windows: windows}
}

func windowName(fallback string, mins int64) string {
	switch mins {
	case 300:
		return "five_hour"
	case 10080:
		return "seven_day"
	case 43200:
		return "thirty_day"
	case 0:
		return fallback
	default:
		if mins%1440 == 0 {
			return fmt.Sprintf("%dd", mins/1440)
		}
		if mins%60 == 0 {
			return fmt.Sprintf("%dh", mins/60)
		}
		return fmt.Sprintf("%dm", mins)
	}
}

type mcpServerStatusListResult struct {
	Data       []mcpServerStatus `json:"data"`
	NextCursor string            `json:"nextCursor"`
}

type mcpServerStatus struct {
	Name          string `json:"name"`
	RuntimeStatus string `json:"runtimeStatus"`
	PluginID      string `json:"pluginId"`
	HTTPURL       string `json:"httpUrl"`
	ToolsError    string `json:"toolsError"`
}

// Server request payloads.

type commandApprovalParams struct {
	ThreadID string `json:"threadId"`
	TurnID   string `json:"turnId"`
	ItemID   string `json:"itemId"`
	Command  string `json:"command"`
	Cwd      string `json:"cwd"`
	Reason   string `json:"reason"`
}

type fileChangeApprovalParams struct {
	ThreadID  string `json:"threadId"`
	TurnID    string `json:"turnId"`
	ItemID    string `json:"itemId"`
	Reason    string `json:"reason"`
	GrantRoot string `json:"grantRoot"`
}

type permissionsApprovalParams struct {
	ThreadID    string          `json:"threadId"`
	TurnID      string          `json:"turnId"`
	ItemID      string          `json:"itemId"`
	Cwd         string          `json:"cwd"`
	Reason      string          `json:"reason"`
	Permissions json.RawMessage `json:"permissions"`
}

type userInputParams struct {
	ThreadID  string              `json:"threadId"`
	TurnID    string              `json:"turnId"`
	ItemID    string              `json:"itemId"`
	Questions []userInputQuestion `json:"questions"`
}

type userInputQuestion struct {
	ID       string `json:"id"`
	Header   string `json:"header"`
	Question string `json:"question"`
	Options  []struct {
		Label       string `json:"label"`
		Description string `json:"description"`
	} `json:"options"`
}

type mcpElicitationParams struct {
	ThreadID   string `json:"threadId"`
	TurnID     string `json:"turnId"`
	ServerName string `json:"serverName"`
	Mode       string `json:"mode"`
	Message    string `json:"message"`
	Meta       *struct {
		CodexApprovalKind string          `json:"codex_approval_kind"`
		ToolName          string          `json:"tool_name"`
		ToolDescription   string          `json:"tool_description"`
		ToolParams        json.RawMessage `json:"tool_params"`
	} `json:"_meta"`
}

// Legacy v1 approval payloads accepted defensively if an older sub-path sends them.
type legacyExecApprovalParams struct {
	CallID  string   `json:"callId"`
	Command []string `json:"command"`
	Cwd     string   `json:"cwd"`
	Reason  string   `json:"reason"`
}

type legacyApplyPatchApprovalParams struct {
	CallID      string                     `json:"callId"`
	FileChanges map[string]json.RawMessage `json:"fileChanges"`
	Reason      string                     `json:"reason"`
}
