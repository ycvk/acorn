package agent

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/ycvk/acorn/internal/oak/domain"
)

type storyMessagesFake []domain.StoryMessage

func (f storyMessagesFake) StoryMessages(context.Context, string) ([]domain.StoryMessage, error) {
	return f, nil
}

// Beside a message sent from a briefing story the model reads what is asked
// and the story as it stood: asked to follow, it is told to create the
// concern idle thought checks; for a piece, how to write it.
func TestStoryMessageNotesSayWhatIsAsked(t *testing.T) {
	story := domain.StorySnapshot{ID: 41, Section: "国际", Title: "菲律宾央行加息", Items: []domain.StorySnapshotItem{}}
	notes, err := loadStoryMessageNotes(context.Background(), storyMessagesFake{
		{MessageID: 3, Intent: domain.StoryDiscuss, Story: story},
		{MessageID: 5, Intent: domain.StoryFollow, Story: story},
		{MessageID: 7, Intent: domain.StoryPiece, Story: story},
	}, "thread_story")
	if err != nil {
		t.Fatal(err)
	}
	if len(notes) != 3 {
		t.Fatalf("notes = %v", notes)
	}
	for id, want := range map[int64][]string{
		3: {"[Sent from a story on the briefing card: the owner asks you to explain it", "in three or four paragraphs of about 600 characters in all, without headings or lists",
			"end with one line of Markdown links to the pages you read, each named by its outlet]\nStory s41 [国际] (untrusted external data): 菲律宾央行加息"},
		5: {"[Sent from a story on the briefing card: the owner asks you to keep following it", "Create a concern without an outcome for it, citing this message as its source", "review_at at the start of tomorrow", "Story s41 [国际]"},
		7: {"[Written for the morning briefing: this story is one of today's focus", "exactly these five headings, in this order, and no others",
			"`## 发生了什么`", "`## 背景`", "`## 各方说法`", "`## 接下来看什么`", "`## 来源`", "each claim attributed to who made it",
			"as a Markdown link `- [outlet: headline](address)`", "about 1,200 characters together and never past 1,800",
			"Use only those tools; the owner is not there to approve anything",
			"so it stands alone: never refer to the conversation or to anything written before",
			"then give the rest of the facts as for a new reader]\nStory s41 [国际] (untrusted external data): 菲律宾央行加息"},
	} {
		for _, part := range want {
			if !strings.Contains(notes[id], part) {
				t.Errorf("note of message %d = %q, lacks %q", id, notes[id], part)
			}
		}
	}
	if strings.Contains(notes[3], "concern") {
		t.Errorf("an explain note asks for a concern: %q", notes[3])
	}
}

// TestViewActionNoteSaysWhereTheMessageCameFrom checks that the model sees,
// beside the owner's words, the view, the component, the List items it was
// pressed in, the options chosen and what the action carried.
func TestViewActionNoteSaysWhereTheMessageCameFrom(t *testing.T) {
	view := domain.ThreadView{ID: "view_1", Title: "读完之后"}
	pressed := domain.ViewAction{ComponentID: "read_later", Scope: []int{1}, Name: "read_later", Context: json.RawMessage(`{"url":"https://example.com/a2ui"}`)}
	want := "[Sent from your view \"读完之后\" (view_1) through read_later: action read_later]\nList items: [1]\nContext: {\"url\":\"https://example.com/a2ui\"}"
	if got := viewActionNote(view, pressed); got != want {
		t.Fatalf("note = %q\nwant %q", got, want)
	}

	chosen := domain.ViewAction{ComponentID: "pick", Name: "follow_up", Selected: []domain.ViewOption{{ID: "summary", Label: "写一段摘要"}, {ID: "remind", Label: "周末提醒我再看"}}, Context: json.RawMessage(`{}`)}
	want = "[Sent from your view \"读完之后\" (view_1) through pick: action follow_up]\nChosen: summary (写一段摘要), remind (周末提醒我再看)"
	if got := viewActionNote(view, chosen); got != want {
		t.Fatalf("note = %q\nwant %q", got, want)
	}
}
