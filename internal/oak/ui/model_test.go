package ui

import (
	"slices"
	"testing"

	"github.com/ycvk/acorn/internal/api"
	"github.com/ycvk/acorn/internal/oak/domain"
)

// The list names each thread's repository and says where it stands: an
// action pending makes a thread wait for the owner whatever its run does,
// and a thread whose run the owner stopped is at rest.
func TestThreadItemsSayWhereEachThreadStands(t *testing.T) {
	threads := []api.Thread{
		{ID: "a", Title: "改登录页", State: "running", LatestRunID: "run_a"},
		{ID: "b", Title: "加导出", State: "running", LatestRunID: "run_b"},
		{ID: "c", Title: "查日志", State: "interrupted"},
		{ID: "d", Title: "", State: "failed"},
		{ID: "e", Title: "闲聊", State: "completed"},
		{ID: "f", Title: "新的", State: "new"},
		{ID: "g", Title: "停掉的", State: "stopped"},
	}
	pending := []api.PendingActionSummary{{ActionID: "x", ThreadID: "b"}}
	coding := []domain.CodingThread{{ThreadID: "a", Repo: "/Users/owner/src/notes-app"}, {ThreadID: "b", Repo: "/Users/owner/src/shop"}}
	want := []ThreadItem{
		{ID: "a", Title: "改登录页", Repo: "notes-app", Status: ThreadRunning, RunID: "run_a"},
		{ID: "b", Title: "加导出", Repo: "shop", Status: ThreadWaiting, RunID: "run_b"},
		{ID: "c", Title: "查日志", Status: ThreadWaiting},
		{ID: "d", Title: "无标题", Status: ThreadFailed},
		{ID: "e", Title: "闲聊", Status: ThreadIdle},
		{ID: "f", Title: "新的", Status: ThreadIdle},
		{ID: "g", Title: "停掉的", Status: ThreadIdle},
	}
	if got := ThreadItems(threads, pending, coding); !slices.Equal(got, want) {
		t.Fatalf("items = %+v\nwant %+v", got, want)
	}
}
