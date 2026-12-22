package claudecode

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/ycvk/acorn/core"
	"github.com/ycvk/acorn/textedit"
)

const (
	// questionTool asks the owner questions with options; todoTool keeps the
	// agent's todo list.
	questionTool = "AskUserQuestion"
	todoTool     = "TodoWrite"
)

// kindOf is the kind of tool a Claude Code tool is, which is the step's tool
// name, in the kinds ACP agents report.
func kindOf(tool string) string {
	switch tool {
	case "Bash", "BashOutput", "KillShell":
		return "execute"
	case "Read":
		return "read"
	case "Edit", "MultiEdit", "Write", "NotebookEdit":
		return "edit"
	case "Grep", "Glob":
		return "search"
	case "WebFetch", "WebSearch":
		return "fetch"
	case "EnterPlanMode", "ExitPlanMode":
		return "switch_mode"
	default:
		return "other"
	}
}

// summary is the line a call is shown by: what it runs, reads, searches or
// fetches, or the server and tool of an MCP call, else the tool's name.
func summary(tool string, input json.RawMessage) string {
	if server, name, ok := mcpName(tool); ok {
		return server + ": " + name
	}
	var fields map[string]any
	if json.Unmarshal(input, &fields) == nil {
		for _, key := range []string{"command", "file_path", "notebook_path", "path", "pattern", "url", "query", "description", "prompt"} {
			if text, ok := fields[key].(string); ok && strings.TrimSpace(text) != "" {
				return firstLine(text)
			}
		}
		if questions, ok := fields["questions"].([]any); ok && len(questions) > 0 {
			if q, ok := questions[0].(map[string]any); ok {
				if text, ok := q["question"].(string); ok && text != "" {
					return firstLine(text)
				}
			}
		}
	}
	return tool
}

func firstLine(text string) string {
	line, _, _ := strings.Cut(strings.TrimSpace(text), "\n")
	return strings.TrimSpace(line)
}

// mcpName splits the name of an MCP tool, mcp__<server>__<tool>.
func mcpName(tool string) (server, name string, ok bool) {
	rest, ok := strings.CutPrefix(tool, "mcp__")
	if !ok {
		return "", "", false
	}
	server, name, ok = strings.Cut(rest, "__")
	return server, name, ok && server != "" && name != ""
}

// mcpTool is the MCP tool a call goes to when its request names a server the
// driver mounted and Claude Code reported as that server, and nil otherwise.
// The tool's name alone does not tell: a server's name can begin another's.
func (p *process) mcpTool(req canUseTool) *core.AgentMCPTool {
	server := req.MCPServer
	if server == nil || server.Source != "dynamic" || !slices.Contains(p.proven, server.Name) {
		return nil
	}
	name, ok := strings.CutPrefix(req.ToolName, "mcp__"+server.Name+"__")
	if !ok || name == "" {
		return nil
	}
	return &core.AgentMCPTool{Server: server.Name, Tool: name}
}

// todoPlan is the run's plan as a call to the todo list writes it.
func todoPlan(input json.RawMessage) (core.PlanUpdate, error) {
	var list struct {
		Todos []struct {
			Content string `json:"content"`
			Status  string `json:"status"`
		} `json:"todos"`
	}
	if err := json.Unmarshal(input, &list); err != nil {
		return core.PlanUpdate{}, fmt.Errorf("the todo list: %w", err)
	}
	steps := make([]core.PlanStep, 0, len(list.Todos))
	for _, todo := range list.Todos {
		status := core.PlanStepPending
		switch todo.Status {
		case "in_progress":
			status = core.PlanStepRunning
		case "completed":
			status = core.PlanStepDone
		}
		steps = append(steps, core.PlanStep{Label: strings.Join(strings.Fields(todo.Content), " "), Status: status})
	}
	return core.PlanUpdate{Steps: steps}, nil
}

// diffs are the changes a call that writes or edits a file would make, read
// from the file in the thread's directory. A file that cannot be read, or
// old text the file does not hold, shows no change: Claude Code reports the
// edit failing when it runs it.
func diffs(dir, tool string, input json.RawMessage) []core.AgentDiff {
	var edit struct {
		Path       string `json:"file_path"`
		Content    string `json:"content"`
		Old        string `json:"old_string"`
		New        string `json:"new_string"`
		ReplaceAll bool   `json:"replace_all"`
		Edits      []struct {
			Old        string `json:"old_string"`
			New        string `json:"new_string"`
			ReplaceAll bool   `json:"replace_all"`
		} `json:"edits"`
	}
	if json.Unmarshal(input, &edit) != nil || edit.Path == "" {
		return nil
	}
	path := edit.Path
	if !filepath.IsAbs(path) {
		path = filepath.Join(dir, path)
	}
	before, err := os.ReadFile(path)
	switch {
	case tool == "Write" && os.IsNotExist(err):
		return []core.AgentDiff{{Path: path, New: edit.Content}}
	case tool == "Write" && err == nil:
		return []core.AgentDiff{{Path: path, Old: string(before), New: edit.Content}}
	case err != nil:
		return nil
	}
	type replace struct {
		old, new string
		all      bool
	}
	var replaces []replace
	switch tool {
	case "Edit":
		replaces = []replace{{edit.Old, edit.New, edit.ReplaceAll}}
	case "MultiEdit":
		for _, e := range edit.Edits {
			replaces = append(replaces, replace{e.Old, e.New, e.ReplaceAll})
		}
	default:
		return nil
	}
	after := string(before)
	for _, r := range replaces {
		if r.all {
			if r.old == "" || !strings.Contains(after, r.old) {
				return nil
			}
			after = strings.ReplaceAll(after, r.old, r.new)
			continue
		}
		edited, _, err := textedit.Apply(after, []textedit.Edit{{Old: r.old, New: r.new}})
		if err != nil {
			return nil
		}
		after = edited
	}
	return []core.AgentDiff{{Path: path, Old: string(before), New: after}}
}
