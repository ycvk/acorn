package core

import (
	"context"
	"time"
)

// ApprovalRules are tool-name glob patterns (path.Match syntax). Block
// refuses a call, Require pauses it for the owner's approval, and Allow runs
// it without review; Block wins over Require, and Require over Allow. Calls
// no rule settles go to review.
type ApprovalRules struct {
	Block   []string
	Require []string
	Allow   []string
}

// RunSettings are the owner's settings a run goes by: the time zone and the
// approval rules.
type RunSettings struct {
	Location *time.Location
	Approval ApprovalRules
}

// RunSettingsReader reads the owner's current run settings. Every read sees
// the latest save, including one another process made.
type RunSettingsReader interface {
	RunSettings(ctx context.Context) (RunSettings, error)
}
