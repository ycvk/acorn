package local

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
)

// workDir holds the directories the agent works on concerns in, one per
// concern id, under the host's directory.
const workDir = "work"

var concernID = regexp.MustCompile(`^m_[0-9a-f]{32}$`)

// WorkDirs reports the ids of the concerns that have a work directory.
func (h *Host) WorkDirs(context.Context) ([]string, error) {
	entries, err := os.ReadDir(filepath.Join(h.home, workDir))
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return nil, err
	}
	ids := []string{}
	for _, e := range entries {
		if e.IsDir() && concernID.MatchString(e.Name()) {
			ids = append(ids, e.Name())
		}
	}
	return ids, nil
}

// DeleteWorkDir removes a concern's work directory with everything in it.
func (h *Host) DeleteWorkDir(_ context.Context, id string) error {
	if !concernID.MatchString(id) {
		return fmt.Errorf("invalid concern id %q", id)
	}
	return os.RemoveAll(filepath.Join(h.home, workDir, id))
}
