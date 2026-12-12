package wire

import (
	"encoding/json"
	"strings"

	"github.com/ycvk/acorn/acorntest"
)

// newModel is the scripted model with the product's placeholders filled in
// from the request each reply answers: __item:<title>__ with the id of a news
// item or issue, __input_source__ with the source of the run's input message,
// __notify_source__ with the source of its notify_owner result and
// __source:TOOL__ with the source of its TOOL call.
func newModel(replies ...string) *acorntest.Model {
	return acorntest.NewModel(replies...).WithRewrite(fillPlaceholders)
}

func fillPlaceholders(reply string, request map[string]any) (string, error) {
	if strings.Contains(reply, "__item:") {
		reply = newsItemIDs(reply, acorntest.Messages(request))
	}
	if !strings.Contains(reply, "__notify_source__") && !strings.Contains(reply, "__input_source__") && !strings.Contains(reply, "__source:") {
		return reply, nil
	}
	for _, msg := range acorntest.Messages(request) {
		if msg["role"] != "system" {
			continue
		}
		content := acorntest.ContentText(msg["content"])
		if !strings.HasPrefix(content, "<memory_context>") {
			continue
		}
		var memoryContext struct {
			Current []struct {
				ID   string `json:"id"`
				Tool string `json:"tool"`
			} `json:"current_run_sources"`
		}
		if err := json.Unmarshal([]byte(strings.TrimSpace(strings.TrimSuffix(strings.TrimPrefix(content, "<memory_context>"), "</memory_context>"))), &memoryContext); err != nil {
			return "", err
		}
		for _, source := range memoryContext.Current {
			if source.Tool != "" {
				reply = strings.ReplaceAll(reply, "__source:"+source.Tool+"__", source.ID)
			}
			switch source.Tool {
			case "notify_owner":
				reply = strings.ReplaceAll(reply, "__notify_source__", source.ID)
			case "":
				reply = strings.ReplaceAll(reply, "__input_source__", source.ID)
			}
		}
	}
	return reply, nil
}
