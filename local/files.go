package local

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"syscall"
	"time"

	"github.com/ycvk/acorn/core"
)

const (
	// uploadsDir holds copies of the files the owner sent, one directory per
	// thread and in it one per file id, under the host's directory.
	uploadsDir = "uploads"
	// maxFileBytes bounds one file sent either way.
	maxFileBytes = 1 << 30
)

var (
	uploadID     = regexp.MustCompile(`^file_[0-9a-f]{32}$`)
	uploadThread = regexp.MustCompile(`^[A-Za-z0-9_-]+$`)
)

// OpenFile opens a regular file to read and reports its size. The caller
// closes it.
func (h *Host) OpenFile(_ context.Context, path string) (io.ReadCloser, int64, error) {
	path, err := h.requirePath(path)
	if err != nil {
		return nil, 0, err
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, 0, err
	}
	info, err := f.Stat()
	switch {
	case err != nil:
		return nil, 0, errors.Join(err, f.Close())
	case !info.Mode().IsRegular():
		return nil, 0, errors.Join(fmt.Errorf("%s is not a regular file", path), f.Close())
	case info.Size() > maxFileBytes:
		return nil, 0, errors.Join(fmt.Errorf("%s is larger than %d bytes", path, maxFileBytes), f.Close())
	}
	return f, info.Size(), nil
}

// UploadDir is the directory of the copies of the files the owner sent in a
// thread, whether it has any yet. Its path holds no symbolic links, as an
// agent's permission rule for it names the files that are there.
func (h *Host) UploadDir(sessionID string) (string, error) {
	if !uploadThread.MatchString(sessionID) {
		return "", fmt.Errorf("invalid thread id %q", sessionID)
	}
	dir, err := filepath.EvalSymlinks(h.dir)
	if err != nil {
		return "", err
	}
	return filepath.Join(dir, uploadsDir, sessionID), nil
}

// Uploads lists the ids of the files copied, by the thread they were sent
// in.
func (h *Host) Uploads(context.Context) (map[string][]string, error) {
	dir := filepath.Join(h.dir, uploadsDir)
	threads, err := os.ReadDir(dir)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return nil, err
	}
	ids := map[string][]string{}
	for _, thread := range threads {
		if !thread.IsDir() {
			continue
		}
		copies, err := os.ReadDir(filepath.Join(dir, thread.Name()))
		if err != nil && !errors.Is(err, fs.ErrNotExist) {
			return nil, err
		}
		for _, c := range copies {
			if c.IsDir() && uploadID.MatchString(c.Name()) {
				ids[thread.Name()] = append(ids[thread.Name()], c.Name())
			}
		}
	}
	return ids, nil
}

// PutUpload copies a file the owner sent in a thread to
// uploads/<thread>/<id>/<name>. The directory is filled beside its final
// place and moved there, so the agent never sees half a file.
func (h *Host) PutUpload(_ context.Context, sessionID, id, name string, content io.Reader, size int64) error {
	dir, err := h.UploadDir(sessionID)
	if err != nil {
		return err
	}
	if !uploadID.MatchString(id) {
		return fmt.Errorf("invalid upload id %q", id)
	}
	if clean, err := core.ThreadFileName(name); err != nil || clean != name {
		return fmt.Errorf("invalid upload name %q", name)
	}
	if size > maxFileBytes {
		return fmt.Errorf("upload %s is larger than %d bytes", id, maxFileBytes)
	}
	incoming := filepath.Join(dir, ".incoming-"+id+"-"+strconv.FormatInt(time.Now().UnixNano(), 10))
	defer os.RemoveAll(incoming)
	if err := writeUpload(filepath.Join(incoming, name), io.LimitReader(content, maxFileBytes)); err != nil {
		return err
	}
	target := filepath.Join(dir, id)
	if err := os.RemoveAll(target); err != nil {
		return err
	}
	return os.Rename(incoming, target)
}

func writeUpload(path string, content io.Reader) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o644)
	if err != nil {
		return err
	}
	if _, err := io.Copy(f, content); err != nil {
		return errors.Join(err, f.Close())
	}
	return f.Close()
}

// DeleteUpload removes the copy of a file the owner sent in a thread, and
// the thread's directory with its last one.
func (h *Host) DeleteUpload(_ context.Context, sessionID, id string) error {
	dir, err := h.UploadDir(sessionID)
	if err != nil {
		return err
	}
	if !uploadID.MatchString(id) {
		return fmt.Errorf("invalid upload id %q", id)
	}
	if err := os.RemoveAll(filepath.Join(dir, id)); err != nil {
		return err
	}
	if err := os.Remove(dir); err != nil && !errors.Is(err, fs.ErrNotExist) && !errors.Is(err, syscall.ENOTEMPTY) {
		return err
	}
	return nil
}
