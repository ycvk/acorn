package store

import (
	"context"
	"testing"

	"github.com/ycvk/acorn/core"
)

// A turn an agent starts on its own opens a run only while no run of its
// conversation is going, so the conversation never has two runs going: the
// turn belongs to the run that is going, and once that run ended the turn
// opens its own on a wake message after the conversation's messages.
func TestAnAgentsOwnTurnOpensARunOnlyInAnIdleConversation(t *testing.T) {
	ctx := context.Background()
	s := openTestStore(t)
	if _, err := s.CreateSession(ctx, "thread", "thread"); err != nil {
		t.Fatal(err)
	}
	sent, err := s.SendOwnerMessage(ctx, core.OwnerMessage{SessionID: "thread", Content: "Start the build in the background", RunID: "run_owner", ClientID: core.NewActionID()})
	if err != nil || sent.Started == nil {
		t.Fatalf("owner message = %+v, %v", sent, err)
	}
	if opened, err := s.OpenAgentTurn(ctx, "thread", "run_agent_1", "The build finished"); err != nil || opened != nil {
		t.Fatalf("a turn the agent started while a run is going = %+v, %v, want none", opened, err)
	}
	if _, _, err := s.FinishRun(ctx, core.RunEnd{RunID: "run_owner", Status: core.RunStatusSucceeded, Output: "started", Event: "run.completed"}); err != nil {
		t.Fatal(err)
	}
	opened, err := s.OpenAgentTurn(ctx, "thread", "run_agent_2", "  The build finished  ")
	if err != nil || opened == nil {
		t.Fatalf("a turn the agent started in an idle conversation = %+v, %v", opened, err)
	}
	if opened.TurnIndex != 2 || opened.Input != "The build finished" {
		t.Fatalf("the opened run = %+v", opened)
	}
	if active, err := s.ActiveRunInSession(ctx, "thread"); err != nil || active != "run_agent_2" {
		t.Fatalf("the conversation's run going = %q, %v", active, err)
	}
	if again, err := s.OpenAgentTurn(ctx, "thread", "run_agent_3", "The build finished"); err != nil || again != nil {
		t.Fatalf("a second turn while the first runs = %+v, %v, want none", again, err)
	}
	messages, err := s.ListSessionMessages(ctx, "thread", 10)
	if err != nil {
		t.Fatal(err)
	}
	last := messages[len(messages)-1]
	if last.Role != core.MessageRoleWake || last.Content != "The build finished" || last.RunID != "run_agent_2" || last.TurnIndex != 2 {
		t.Fatalf("the conversation ends with %+v", last)
	}
	if _, err := s.OpenAgentTurn(ctx, "missing", "run_agent_4", "x"); err == nil {
		t.Fatal("a turn in a conversation that does not exist opened a run")
	}
}
