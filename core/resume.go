package core

import "strings"

// ResumeMark starts the input of a run that continues work the app cut off.
const ResumeMark = "[resume]"

// MaxResumes is how many runs in a row continue work the app cut off; past
// them the thread waits for the owner.
const MaxResumes = 2

// ResumesCutRun reports whether a thread whose newest run the app cut off is
// resumed, given its newest runs, newest first, at most MaxResumes: the newest
// came from the owner's message or continued cut-off work, and the runs before
// it did not already continue it MaxResumes times.
func ResumesCutRun(runs []StartedRun) bool {
	if len(runs) == 0 {
		return false
	}
	newest := runs[0]
	if newest.Role != MessageRoleUser && !resumed(newest) {
		return false
	}
	if len(runs) < MaxResumes {
		return true
	}
	for _, run := range runs {
		if !resumed(run) || !cutOff(run) {
			return true
		}
	}
	return false
}

// resumed reports a run that continued cut-off work.
func resumed(run StartedRun) bool {
	return run.Role == MessageRoleWake && strings.HasPrefix(run.Input, ResumeMark)
}

// cutOff reports a run that failed because the app quit.
func cutOff(run StartedRun) bool {
	return run.Status == RunStatusFailed && (run.Error == AbandonedRunError || run.Error == ErrShuttingDown.Error())
}
