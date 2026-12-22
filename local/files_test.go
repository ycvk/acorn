package local

import (
	"bytes"
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestOpenFileStreamsBinaryContent(t *testing.T) {
	client, home := newTestHost(t)
	data := []byte("PK\x03\x04\x00\xff binary")
	if err := os.WriteFile(filepath.Join(home, "book.epub"), data, 0o644); err != nil {
		t.Fatal(err)
	}
	body, size, err := client.OpenFile(t.Context(), "book.epub")
	if err != nil {
		t.Fatal(err)
	}
	got, err := io.ReadAll(body)
	_ = body.Close()
	if err != nil || size != int64(len(data)) || !bytes.Equal(got, data) {
		t.Fatalf("open = %q size %d err %v", got, size, err)
	}
	if _, _, err := client.OpenFile(t.Context(), "missing.pdf"); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("missing file err = %v", err)
	}
	if _, _, err := client.OpenFile(t.Context(), home); err == nil || !strings.Contains(err.Error(), "not a regular file") {
		t.Fatalf("directory err = %v", err)
	}
}

func TestUploadsArePutListedAndDeleted(t *testing.T) {
	client, _ := newTestHost(t)
	const thread, id = "session_1", "file_0123456789abcdef0123456789abcdef"
	if err := client.PutUpload(t.Context(), thread, id, "读书笔记.txt", strings.NewReader("第一回"), int64(len("第一回"))); err != nil {
		t.Fatal(err)
	}
	dir, err := client.UploadDir(thread)
	if err != nil {
		t.Fatal(err)
	}
	if got, err := os.ReadFile(filepath.Join(client.Dir(), "uploads", thread, id, "读书笔记.txt")); err != nil || string(got) != "第一回" {
		t.Fatalf("copy = %q, %v", got, err)
	}
	// A repeated put replaces the copy.
	if err := client.PutUpload(t.Context(), thread, id, "读书笔记.txt", strings.NewReader("第二回"), int64(len("第二回"))); err != nil {
		t.Fatal(err)
	}
	if got, err := os.ReadFile(filepath.Join(dir, id, "读书笔记.txt")); err != nil || string(got) != "第二回" {
		t.Fatalf("copy in %s = %q, %v", dir, got, err)
	}
	const other = "file_fedcba9876543210fedcba9876543210"
	if err := client.PutUpload(t.Context(), "session_2", other, "b.txt", strings.NewReader("b"), 1); err != nil {
		t.Fatal(err)
	}
	if ids, err := client.Uploads(t.Context()); err != nil || len(ids) != 2 || !slices.Equal(ids[thread], []string{id}) || !slices.Equal(ids["session_2"], []string{other}) {
		t.Fatalf("uploads = %v, %v", ids, err)
	}
	for _, bad := range []struct{ thread, id, name string }{{thread, "../etc", "a.txt"}, {thread, id, "../a.txt"}, {thread, id, ".."}, {"..", id, "a.txt"}, {"a/b", id, "a.txt"}, {"", id, "a.txt"}} {
		if err := client.PutUpload(t.Context(), bad.thread, bad.id, bad.name, strings.NewReader("x"), 1); err == nil {
			t.Fatalf("put %q %q %q must fail", bad.thread, bad.id, bad.name)
		}
	}
	if err := client.DeleteUpload(t.Context(), thread, id); err != nil {
		t.Fatal(err)
	}
	if ids, err := client.Uploads(t.Context()); err != nil || len(ids) != 1 {
		t.Fatalf("uploads after delete = %v, %v", ids, err)
	}
	if _, err := os.Stat(dir); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("the directory of a thread without files stayed: %v", err)
	}
}

func TestWorkDirsAreListedAndDeleted(t *testing.T) {
	client, _ := newTestHost(t)
	if ids, err := client.WorkDirs(t.Context()); err != nil || len(ids) != 0 {
		t.Fatalf("work dirs without a work directory = %v, %v", ids, err)
	}
	const gone, kept = "m_0123456789abcdef0123456789abcdef", "m_fedcba9876543210fedcba9876543210"
	for _, dir := range []string{gone + "/drafts", kept, "scratch"} {
		if err := os.MkdirAll(filepath.Join(client.Dir(), "work", dir), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(client.Dir(), "work", gone, "drafts", "changes.md"), []byte("# v1.4"), 0o644); err != nil {
		t.Fatal(err)
	}
	if ids, err := client.WorkDirs(t.Context()); err != nil || !slices.Equal(ids, []string{gone, kept}) {
		t.Fatalf("work dirs = %v, %v", ids, err)
	}
	for _, bad := range []string{"..", "scratch", "m_0123"} {
		if err := client.DeleteWorkDir(t.Context(), bad); err == nil {
			t.Fatalf("delete %q must fail", bad)
		}
	}
	if err := client.DeleteWorkDir(t.Context(), gone); err != nil {
		t.Fatal(err)
	}
	if ids, err := client.WorkDirs(t.Context()); err != nil || !slices.Equal(ids, []string{kept}) {
		t.Fatalf("work dirs after delete = %v, %v", ids, err)
	}
	if _, err := os.Stat(filepath.Join(client.Dir(), "work", "scratch")); err != nil {
		t.Fatalf("scratch after delete: %v", err)
	}
}
