package local

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"strings"

	"github.com/ycvk/acorn/internal/skills"
)

// RunTrigger runs a trigger's command from its package directory, as the
// agent's shell runs commands: bounded, and stopped with its whole process
// group.
func (h *Host) RunTrigger(ctx context.Context, run skills.TriggerRun) (skills.TriggerResult, error) {
	switch {
	case !skills.ValidName(run.Skill):
		return skills.TriggerResult{}, fmt.Errorf("invalid skill name %q", run.Skill)
	case strings.TrimSpace(run.Hash) == "" || strings.TrimSpace(run.Trigger) == "":
		return skills.TriggerResult{}, errors.New("hash and trigger are required")
	case run.TimeoutSeconds < 1 || run.TimeoutSeconds > MaxTimeoutSeconds:
		return skills.TriggerResult{}, fmt.Errorf("timeout_seconds must be between 1 and %d", MaxTimeoutSeconds)
	case run.MaxOutputBytes < 2 || run.MaxOutputBytes > MaxOutputBytes:
		return skills.TriggerResult{}, fmt.Errorf("max_output_bytes must be between 2 and %d", MaxOutputBytes)
	}
	dir := filepath.Join(h.home, skillsDir, run.Skill)
	m, err := packageManifest(dir, run.Hash)
	if err != nil {
		return skills.TriggerResult{}, err
	}
	i := -1
	for j, t := range m.Triggers {
		if t.Name == run.Trigger {
			i = j
		}
	}
	if i < 0 {
		return skills.TriggerResult{}, fmt.Errorf("package %s has no trigger %s", run.Skill, run.Trigger)
	}
	out, err := h.run(ctx, ExecRequest{Command: m.Triggers[i].Run, Dir: dir, TimeoutSeconds: run.TimeoutSeconds, MaxOutputBytes: run.MaxOutputBytes}, run.Env)
	if err != nil {
		return skills.TriggerResult{}, err
	}
	return skills.TriggerResult{ExitCode: out.ExitCode, Stdout: out.Stdout, Stderr: out.Stderr, StdoutTruncated: out.StdoutTruncated, TimedOut: out.TimedOut}, nil
}
