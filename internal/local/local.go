// Package local runs the agent's commands, background jobs, files, skill
// packages, their MCP servers and triggers on this computer, inside the
// process that runs the agent.
package local

import (
	"errors"
	"time"

	"github.com/ycvk/acorn/internal/textedit"
)

// CommandTimeoutSeconds bounds a trigger run, and CommandOutputBytes the
// output a shell or trigger result carries.
const (
	CommandTimeoutSeconds = 300
	CommandOutputBytes    = 32 << 10
)

const (
	MaxTimeoutSeconds = 3600
	MaxOutputBytes    = 1 << 20
	maxWriteBytes     = 8 << 20
	maxRenderBytes    = 8 << 20
)

// ErrNotText is returned when a file is not UTF-8 text.
var ErrNotText = errors.New("file is not UTF-8 text")

// ErrNoBrowser is returned by RenderHTML when no browser is configured.
var ErrNoBrowser = errors.New("no browser renders pages; set runtime.chromium in the config")

type ExecRequest struct {
	Command        string
	Dir            string
	TimeoutSeconds int
	MaxOutputBytes int
}

// ExecResult reports a finished command. Each stream keeps its head and tail
// when it exceeds the requested size; the omitted middle is marked in place.
type ExecResult struct {
	ExitCode        int
	Stdout          string
	Stderr          string
	StdoutTruncated bool
	StderrTruncated bool
	TimedOut        bool
	DurationMS      int64
}

type ReadRequest struct {
	Path     string
	MaxBytes int
}

type ReadResult struct {
	Path      string
	Content   string
	Size      int64
	Truncated bool
}

// StatResult describes what is at Path, the requested path resolved against
// the home directory.
type StatResult struct {
	Path       string
	Exists     bool
	Dir        bool
	Size       int64
	ModifiedAt time.Time
}

type WriteRequest struct {
	Path    string
	Content string
}

type WriteResult struct {
	Path  string
	Bytes int
}

// EditRequest changes parts of the text file at Path in place.
type EditRequest struct {
	Path  string
	Edits []textedit.Edit
}

// EditResult reports the edited file and the line at which each edit's new
// text starts.
type EditResult struct {
	Path  string
	Bytes int
	Lines []int
}
