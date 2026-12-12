package coding

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"
)

// Change statuses, counted from the commit a thread began at.
const (
	Added     = "added"
	Modified  = "modified"
	Deleted   = "deleted"
	Untracked = "untracked"
)

// MaxDiffBytes bounds a file whose text a diff shows.
const MaxDiffBytes = 1 << 20

// Change is a file that differs from the commit a thread began at, with the
// lines added and deleted; a binary file counts none.
type Change struct {
	Path    string
	Status  string
	Added   int
	Deleted int
	Binary  bool
}

// Changes lists the files of the working tree in dir that differ from base:
// committed since, changed but not committed, and not tracked, in path
// order.
func Changes(ctx context.Context, dir, base string) ([]Change, error) {
	statuses, err := git(ctx, dir, "diff", "--no-renames", "--name-status", "-z", base, "--")
	if err != nil {
		return nil, err
	}
	counts, err := git(ctx, dir, "diff", "--no-renames", "--numstat", "-z", base, "--")
	if err != nil {
		return nil, err
	}
	byPath := map[string]*Change{}
	var out []Change
	fields := strings.Split(strings.TrimSuffix(statuses, "\x00"), "\x00")
	for i := 0; i+1 < len(fields); i += 2 {
		status := Modified
		switch fields[i] {
		case "A":
			status = Added
		case "D":
			status = Deleted
		}
		out = append(out, Change{Path: fields[i+1], Status: status})
	}
	for i := range out {
		byPath[out[i].Path] = &out[i]
	}
	for _, line := range strings.Split(strings.TrimSuffix(counts, "\x00"), "\x00") {
		added, rest, ok := strings.Cut(line, "\t")
		if !ok {
			continue
		}
		deleted, path, ok := strings.Cut(rest, "\t")
		change := byPath[path]
		if !ok || change == nil {
			continue
		}
		if added == "-" {
			change.Binary = true
			continue
		}
		if change.Added, err = strconv.Atoi(added); err != nil {
			return nil, fmt.Errorf("numstat of %s: %w", path, err)
		}
		if change.Deleted, err = strconv.Atoi(deleted); err != nil {
			return nil, fmt.Errorf("numstat of %s: %w", path, err)
		}
	}
	untracked, err := git(ctx, dir, "ls-files", "--others", "--exclude-standard", "-z")
	if err != nil {
		return nil, err
	}
	for _, path := range strings.Split(strings.TrimSuffix(untracked, "\x00"), "\x00") {
		if path == "" {
			continue
		}
		change := Change{Path: path, Status: Untracked}
		text, binary, err := readText(filepath.Join(dir, path))
		switch {
		case err != nil:
			return nil, err
		case binary:
			change.Binary = true
		default:
			change.Added = lineCount(text)
		}
		out = append(out, change)
	}
	slices.SortFunc(out, func(a, b Change) int { return strings.Compare(a.Path, b.Path) })
	return out, nil
}

// FileDiff is a file at the commit a thread began at and on disk. A side the
// file is missing from is empty and marked; a binary file, or one larger
// than MaxDiffBytes, shows no text.
type FileDiff struct {
	Path       string
	Old, New   string
	OldMissing bool
	NewMissing bool
	Binary     bool
	TooLarge   bool
}

// Diff reads path, relative to the working tree in dir, at base and on disk.
func Diff(ctx context.Context, dir, base, path string) (FileDiff, error) {
	clean := filepath.ToSlash(filepath.Clean(path))
	if path == "" || filepath.IsAbs(path) || clean == ".." || strings.HasPrefix(clean, "../") {
		return FileDiff{}, fmt.Errorf("the path must be inside the working tree: %q", path)
	}
	out := FileDiff{Path: clean}
	listed, err := git(ctx, dir, "ls-tree", "-l", base, "--", clean)
	if err != nil {
		return FileDiff{}, err
	}
	if fields := strings.Fields(listed); len(fields) < 4 || fields[1] != "blob" {
		out.OldMissing = true
	} else if size, err := strconv.ParseInt(fields[3], 10, 64); err != nil {
		return FileDiff{}, fmt.Errorf("size of %s at %s: %w", clean, base, err)
	} else if size > MaxDiffBytes {
		out.TooLarge = true
	} else if out.Old, err = git(ctx, dir, "cat-file", "blob", base+":"+clean); err != nil {
		return FileDiff{}, err
	}
	disk := filepath.Join(dir, filepath.FromSlash(clean))
	info, err := os.Lstat(disk)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		out.NewMissing = true
	case err != nil:
		return FileDiff{}, err
	case info.Size() > MaxDiffBytes:
		out.TooLarge = true
	default:
		text, binary, err := readText(disk)
		if err != nil {
			return FileDiff{}, err
		}
		out.New, out.Binary = text, binary
	}
	if !utf8.ValidString(out.Old) || strings.ContainsRune(out.Old, 0) {
		out.Binary = true
	}
	if out.Binary || out.TooLarge {
		out.Old, out.New = "", ""
	}
	return out, nil
}

// readText reads a file up to MaxDiffBytes, telling a binary one, which
// holds a NUL or is not UTF-8, or one larger than that, as binary.
func readText(path string) (string, bool, error) {
	info, err := os.Lstat(path)
	if err != nil {
		return "", false, err
	}
	if !info.Mode().IsRegular() || info.Size() > MaxDiffBytes {
		return "", true, nil
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return "", false, err
	}
	if bytes.IndexByte(data, 0) >= 0 || !utf8.Valid(data) {
		return "", true, nil
	}
	return string(data), false, nil
}

// lineCount counts lines as git does: a last line without a newline counts.
func lineCount(text string) int {
	n := strings.Count(text, "\n")
	if text != "" && !strings.HasSuffix(text, "\n") {
		n++
	}
	return n
}
