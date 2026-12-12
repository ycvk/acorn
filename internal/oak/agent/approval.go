package agent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/ycvk/acorn/internal/core"
	"github.com/ycvk/acorn/internal/runtime"
)

// Why a news call waits for the owner, as the owner reads it on the approval.
const (
	ownerDecidesReason = "新闻源进出早安卡由你决定"
	sectionsReason     = "Acorn 自己提出的早安卡板块改动由你决定"
)

// RunWoken reports whether Acorn woke a run itself.
type RunWoken interface {
	RunWoken(ctx context.Context, runID string) (bool, error)
}

// ownerDecisions are the news tools whose calls wait for the owner unless
// approval.allow names them, with what the call does: news_source changes
// which sources the briefing takes, and news_sections what its sections are
// and want when Acorn changes them in a run it woke itself; in the owner's
// conversation the owner asked for it.
func ownerDecisions(runs RunWoken, news NewsLoader) map[string]runtime.OwnerDecision {
	return map[string]runtime.OwnerDecision{
		"news_source": func(ctx context.Context, args string) (string, string, error) {
			summary, err := NewsSourceApproval(ctx, news, args)
			if err != nil {
				return "", "", fmt.Errorf("describe news_source for approval: %w", err)
			}
			return ownerDecidesReason, summary, nil
		},
		"news_sections": func(ctx context.Context, args string) (string, string, error) {
			if !changesSections(args) {
				return "", "", nil
			}
			runID := core.CurrentRunID(ctx)
			if runID == "" {
				return "", "", errors.New("news_sections approval requires a run id in context")
			}
			woken, err := runs.RunWoken(ctx, runID)
			if err != nil {
				return "", "", fmt.Errorf("news_sections approval: %w", err)
			}
			if !woken {
				return "", "", nil
			}
			summary, err := NewsSectionsApproval(ctx, news, args)
			if err != nil {
				return "", "", fmt.Errorf("describe news_sections for approval: %w", err)
			}
			return sectionsReason, summary, nil
		},
	}
}

// changesSections reports whether a news_sections call would change the
// sections. The tool rejects arguments it cannot read without changing
// anything.
func changesSections(args string) bool {
	var call struct{ Action string }
	return json.Unmarshal([]byte(args), &call) == nil && call.Action != "list"
}
