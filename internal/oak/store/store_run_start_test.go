package store

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/ycvk/acorn/internal/core"
	"github.com/ycvk/acorn/internal/oak/domain"
)

// An owner message and a goal need their conversation.
func TestOwnerMessagesAndGoalsNeedTheirConversation(t *testing.T) {
	ctx := context.Background()
	s := openTestStore(t)

	_, err := s.SendOwnerMessage(ctx, core.OwnerMessage{SessionID: "gone", Content: "在吗", RunID: "run_1", ClientID: core.NewActionID()})
	if !errors.Is(err, core.ErrSessionNotFound) || err.Error() != "send owner message to gone: session not found: gone" {
		t.Errorf("owner message to a missing conversation = %v", err)
	}
	_, err = s.StartGoal(ctx, domain.Goal{SessionID: "gone", Objective: "读完四大名著", MaxRuns: 3, CreatedAt: time.Date(2026, 11, 3, 8, 0, 0, 0, time.UTC)})
	if !errors.Is(err, core.ErrSessionNotFound) || err.Error() != "start goal: session not found: gone" {
		t.Errorf("goal in a missing conversation = %v", err)
	}
}
