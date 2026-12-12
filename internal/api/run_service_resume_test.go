package api

import (
	"testing"

	"github.com/ycvk/acorn/internal/core"
)

func TestOnlyCutRunsFromTheOwnerOrAResumeAreResumed(t *testing.T) {
	owner := func(status core.RunStatus, errText string) core.StartedRun {
		return core.StartedRun{Status: status, Error: errText, Role: core.MessageRoleUser, Input: "整理下载目录"}
	}
	resume := func(errText string) core.StartedRun {
		return core.StartedRun{Status: core.RunStatusFailed, Error: errText, Role: core.MessageRoleWake, Input: ResumeInput}
	}
	quit, abandoned := core.ErrShuttingDown.Error(), core.AbandonedRunError
	for _, tc := range []struct {
		name string
		runs []core.StartedRun
		want bool
	}{
		{"no runs", nil, false},
		{"the owner's run cut off", []core.StartedRun{owner(core.RunStatusFailed, quit)}, true},
		{"the owner's run left running", []core.StartedRun{owner(core.RunStatusFailed, abandoned), owner(core.RunStatusSucceeded, "")}, true},
		{"one resume cut off", []core.StartedRun{resume(quit), owner(core.RunStatusFailed, quit)}, true},
		{"two resumes cut off", []core.StartedRun{resume(abandoned), resume(quit)}, false},
		{"a resume cut off after one that failed otherwise", []core.StartedRun{resume(quit), resume("model timed out")}, true},
		{"a goal's run cut off", []core.StartedRun{{Status: core.RunStatusFailed, Error: quit, Role: core.MessageRoleWake, Input: "[goal #1, run 1 of 3] Objective: 写周报"}}, false},
		{"a run with no message", []core.StartedRun{{Status: core.RunStatusFailed, Error: quit}}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := resumable(tc.runs); got != tc.want {
				t.Fatalf("resumable = %v, want %v", got, tc.want)
			}
		})
	}
}
