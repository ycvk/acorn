package core

import "testing"

func TestOnlyCutRunsFromTheOwnerOrAResumeAreResumed(t *testing.T) {
	owner := func(status RunStatus, errText string) StartedRun {
		return StartedRun{Status: status, Error: errText, Role: MessageRoleUser, Input: "整理下载目录"}
	}
	resume := func(errText string) StartedRun {
		return StartedRun{Status: RunStatusFailed, Error: errText, Role: MessageRoleWake, Input: ResumeMark + " 接着做"}
	}
	quit, abandoned := ErrShuttingDown.Error(), AbandonedRunError
	for _, tc := range []struct {
		name string
		runs []StartedRun
		want bool
	}{
		{"no runs", nil, false},
		{"the owner's run cut off", []StartedRun{owner(RunStatusFailed, quit)}, true},
		{"the owner's run left running", []StartedRun{owner(RunStatusFailed, abandoned), owner(RunStatusSucceeded, "")}, true},
		{"one resume cut off", []StartedRun{resume(quit), owner(RunStatusFailed, quit)}, true},
		{"two resumes cut off", []StartedRun{resume(abandoned), resume(quit)}, false},
		{"a resume cut off after one that failed otherwise", []StartedRun{resume(quit), resume("model timed out")}, true},
		{"a goal's run cut off", []StartedRun{{Status: RunStatusFailed, Error: quit, Role: MessageRoleWake, Input: "[goal #1, run 1 of 3] Objective: 写周报"}}, false},
		{"a run with no message", []StartedRun{{Status: RunStatusFailed, Error: quit}}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := ResumesCutRun(tc.runs); got != tc.want {
				t.Fatalf("ResumesCutRun = %v, want %v", got, tc.want)
			}
		})
	}
}
