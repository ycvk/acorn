package codex

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/ycvk/acorn/core"
)

// itemKind maps Codex ThreadItem types into the tool kinds Acorn records.
func itemKind(itemType string) string {
	switch itemType {
	case "commandExecution":
		return "execute"
	case "fileChange":
		return "edit"
	case "webSearch":
		return "fetch"
	case "imageView":
		return "read"
	default:
		return "other"
	}
}

func itemSummary(it threadItem) string {
	switch it.Type {
	case "commandExecution":
		return firstLine(it.Command)
	case "fileChange":
		if len(it.Changes) == 1 {
			return it.Changes[0].Path
		}
		if len(it.Changes) > 1 {
			return fmt.Sprintf("%s (+%d files)", it.Changes[0].Path, len(it.Changes)-1)
		}
		return "fileChange"
	case "mcpToolCall":
		if it.Server != "" && it.Tool != "" {
			return it.Server + ": " + it.Tool
		}
		return firstLine(it.Tool)
	case "webSearch":
		return firstLine(it.Query)
	default:
		return it.Type
	}
}

func marshalJSON(v any) string {
	body, err := json.Marshal(v)
	if err != nil {
		return "{}"
	}
	return string(body)
}

func itemArguments(it threadItem) string {
	switch it.Type {
	case "commandExecution":
		return marshalJSON(map[string]any{"command": it.Command, "cwd": it.Cwd})
	case "fileChange":
		paths := make([]string, 0, len(it.Changes))
		for _, ch := range it.Changes {
			paths = append(paths, ch.Path)
		}
		return marshalJSON(map[string]any{"paths": paths})
	case "mcpToolCall":
		if len(it.Arguments) > 0 && string(it.Arguments) != "null" {
			return string(it.Arguments)
		}
		return "{}"
	case "webSearch":
		return marshalJSON(map[string]any{"query": it.Query})
	default:
		return "{}"
	}
}

func itemOutput(it threadItem) (output string, isError bool) {
	switch it.Type {
	case "commandExecution":
		failed := it.Status == "failed" || it.Status == "declined" || (it.ExitCode != nil && *it.ExitCode != 0)
		if it.AggregatedOutput != "" {
			return it.AggregatedOutput, failed
		}
		if it.ExitCode != nil && *it.ExitCode != 0 {
			return fmt.Sprintf("exit status %d", *it.ExitCode), true
		}
		if failed {
			return it.Status, true
		}
		return "", false
	case "fileChange":
		failed := it.Status == "failed" || it.Status == "declined"
		if failed {
			return it.Status, true
		}
		var lines []string
		for _, ch := range it.Changes {
			lines = append(lines, ch.Path)
		}
		return strings.Join(lines, "\n"), false
	case "mcpToolCall":
		if len(it.Error) > 0 && string(it.Error) != "null" {
			return extractErrorText(it.Error), true
		}
		failed := it.Status == "failed"
		return extractMCPResultText(it.Result), failed
	default:
		return "", it.Status == "failed"
	}
}

func extractErrorText(raw json.RawMessage) string {
	var msg struct {
		Message string `json:"message"`
	}
	if json.Unmarshal(raw, &msg) == nil && msg.Message != "" {
		return msg.Message
	}
	var s string
	if json.Unmarshal(raw, &s) == nil && s != "" {
		return s
	}
	return string(raw)
}

func extractMCPResultText(raw json.RawMessage) string {
	if len(raw) == 0 || string(raw) == "null" {
		return ""
	}
	var res struct {
		Content []struct {
			Type string `json:"type"`
			Text string `json:"text"`
		} `json:"content"`
	}
	if json.Unmarshal(raw, &res) == nil && len(res.Content) > 0 {
		var parts []string
		for _, c := range res.Content {
			if c.Text != "" {
				parts = append(parts, c.Text)
			}
		}
		if len(parts) > 0 {
			return strings.Join(parts, "\n")
		}
	}
	return string(raw)
}

func firstLine(text string) string {
	line, _, _ := strings.Cut(strings.TrimSpace(text), "\n")
	return strings.TrimSpace(line)
}

// buildTurnInput turns owner text and images into Codex UserInput entries.
func buildTurnInput(text string, images []core.AgentImage) []map[string]any {
	out := make([]map[string]any, 0, 1+len(images))
	if text != "" || len(images) == 0 {
		out = append(out, map[string]any{"type": "text", "text": text})
	}
	for _, img := range images {
		if len(img.Data) == 0 || img.MIME == "" {
			continue
		}
		dataURL := "data:" + img.MIME + ";base64," + base64.StdEncoding.EncodeToString(img.Data)
		out = append(out, map[string]any{"type": "image", "url": dataURL})
	}
	return out
}

// mcpTool returns the proven AgentMCPTool when serverName was mounted by the
// driver and verified via mcpServerStatus/list, and nil otherwise.
func (p *process) mcpTool(serverName, toolName string) *core.AgentMCPTool {
	if serverName == "" || toolName == "" || !slices.Contains(p.proven, serverName) {
		return nil
	}
	return &core.AgentMCPTool{Server: serverName, Tool: toolName}
}

// fileChangeDiffs converts Codex's FileUpdateChange entries into core.AgentDiff
// slices for approval cards. It reconstructs before/after text from the unified
// diff (reading the current file in dir for context when present) so the UI
// renders full line-by-line diffs cleanly.
func fileChangeDiffs(dir string, changes []fileUpdateChange) []core.AgentDiff {
	if len(changes) == 0 {
		return nil
	}
	diffs := make([]core.AgentDiff, 0, len(changes))
	for _, ch := range changes {
		if ch.Path == "" {
			continue
		}
		abs := ch.Path
		if !filepath.IsAbs(abs) && dir != "" {
			abs = filepath.Join(dir, abs)
		}
		oldText, newText := splitUnifiedDiff(abs, ch.kindType(), ch.Diff)
		diffs = append(diffs, core.AgentDiff{Path: abs, Old: oldText, New: newText})
	}
	return diffs
}

// splitUnifiedDiff extracts old and new file views from a unified diff. For a
// new file ("add") or deleted file ("delete") it populates the matching side;
// for an update, it applies diff hunks to the on-disk file when readable and
// falls back to extracting -/+ lines from the patch.
func splitUnifiedDiff(path, kind, patch string) (oldText, newText string) {
	beforeBytes, readErr := os.ReadFile(path)
	var oldLines, newLines []string
	inHunk := false
	for _, line := range strings.Split(strings.ReplaceAll(patch, "\r\n", "\n"), "\n") {
		switch {
		case strings.HasPrefix(line, "@@"):
			inHunk = true
		case strings.HasPrefix(line, "--- ") || strings.HasPrefix(line, "+++ "):
			continue
		case !inHunk && (strings.HasPrefix(line, "diff ") || strings.HasPrefix(line, "index ") || strings.HasPrefix(line, "new file ") || strings.HasPrefix(line, "deleted file ")):
			continue
		case strings.HasPrefix(line, "\\ No newline"):
			continue
		case strings.HasPrefix(line, "-"):
			oldLines = append(oldLines, line[1:])
		case strings.HasPrefix(line, "+"):
			newLines = append(newLines, line[1:])
		case strings.HasPrefix(line, " "):
			oldLines = append(oldLines, line[1:])
			newLines = append(newLines, line[1:])
		case !inHunk && line != "":
			// Plain content without unified headers (e.g. newly added content).
			newLines = append(newLines, line)
		}
	}
	switch kind {
	case "add":
		return "", strings.Join(newLines, "\n")
	case "delete":
		if readErr == nil {
			return string(beforeBytes), ""
		}
		return strings.Join(oldLines, "\n"), ""
	}
	if readErr == nil && len(oldLines) > 0 {
		before := string(beforeBytes)
		oldSnippet := strings.Join(oldLines, "\n")
		newSnippet := strings.Join(newLines, "\n")
		if strings.Contains(before, oldSnippet) {
			return before, strings.Replace(before, oldSnippet, newSnippet, 1)
		}
	}
	return strings.Join(oldLines, "\n"), strings.Join(newLines, "\n")
}
