package acorn

import (
	"bytes"
	"context"
	"encoding/base64"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/ycvk/acorn/acorntest"
	"github.com/ycvk/acorn/api"
	"github.com/ycvk/acorn/config"
	"github.com/ycvk/acorn/core"
)

// localDir is where the kernel's host keeps its files, made so a test can
// put files there before the kernel opens.
func localDir(t *testing.T, cfg *config.Config) string {
	t.Helper()
	dir := filepath.Join(cfg.Runtime.StorageDir, localDirName)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	return dir
}

// agentHome is the agent's own directory, where its relative paths resolve,
// made so a test can put files there before the kernel opens.
func agentHome(t *testing.T, cfg *config.Config) string {
	t.Helper()
	dir := filepath.Join(localDir(t, cfg), "home")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	return dir
}

// upload sends a file to a thread the way the owner does.
func upload(c *Kernel, threadID, name string, content []byte) (api.ThreadFileInfo, error) {
	return c.Services().Threads.UploadFile(context.Background(), threadID, name, bytes.NewReader(content))
}

func mustUpload(t *testing.T, c *Kernel, threadID, name string, content []byte) api.ThreadFileInfo {
	t.Helper()
	file, err := upload(c, threadID, name, content)
	if err != nil {
		t.Fatalf("upload %s: %v", name, err)
	}
	return file
}

// TestFilesTravelBetweenOwnerAndAgent sends the agent an image and a text
// file with a message, has the agent send back a book from its workstation,
// and deletes the thread.
func TestFilesTravelBetweenOwnerAndAgent(t *testing.T) {
	book := []byte("PK\x03\x04 the story of the stone")
	provider := acorntest.NewModel(
		acorntest.Call("call_send", "send_file", map[string]string{"path": "books/hlm.epub", "name": "红楼梦.epub"}),
		acorntest.Answer("发给你了：红楼梦.epub"),
		acorntest.Answer("看到了"),
		acorntest.Answer("收到"),
	)
	cfg := serveModel(t, provider, "files:\n  max_upload_mib: 1\n")
	home := agentHome(t, cfg)
	if err := os.MkdirAll(filepath.Join(home, "books"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(home, "books", "hlm.epub"), book, 0o644); err != nil {
		t.Fatal(err)
	}
	c := openKernel(t, cfg, core.ApprovalRules{})
	defer closeKernel(t, c)
	ctx := context.Background()
	thread := newThread(t, c, "书", "")

	png := []byte("\x89PNG\r\n\x1a\n\x00\x00\x00\rIHDR fake image")
	notes := []byte("第一回 甄士隐梦幻识通灵")
	photo := mustUpload(t, c, thread, "photo.png", png)
	text := mustUpload(t, c, thread, "读书笔记.txt", notes)
	if photo.MIMEType != "image/png" || text.Name != "读书笔记.txt" || text.MIMEType != "text/plain" || text.Origin != "owner" {
		t.Fatalf("uploaded = %+v %+v", photo, text)
	}
	_, err := upload(c, thread, "big.bin", bytes.Repeat([]byte{1}, 1<<20+1))
	wantErr(t, "upload a file over the limit", err, core.ErrThreadFileTooLarge)
	_, err = c.Services().Runs.SendMessage(ctx, thread, "x", []string{"file_00000000000000000000000000000000"}, core.NewActionID())
	wantErr(t, "send a file the thread does not have", err, core.ErrInvalidThreadFile)

	sendMessageAs(t, c, thread, core.NewActionID(), "找一本红楼梦给我，顺便看看这两个", []string{photo.ID, text.ID}, sendStarted)
	first := waitNewRun(t, c, thread, "")

	// The model sees the photo and where both files are on the workstation.
	dataURL := "data:image/png;base64," + base64.StdEncoding.EncodeToString(png)
	if got := requestImageURLs(provider.Request(0)); !slices.Equal(got, []string{dataURL}) {
		t.Fatalf("request images = %d, want the photo", len(got))
	}
	input := lastOwnerInput(provider.Request(0))
	notesPath := filepath.Join(localDir(t, cfg), "uploads", text.ID, "读书笔记.txt")
	if !strings.Contains(input, "找一本红楼梦给我") || !strings.Contains(input, fmt.Sprintf("- 读书笔记.txt (text/plain, %d B): %s", len(notes), notesPath)) || !strings.Contains(input, fmt.Sprintf("- photo.png (image/png, %d B), shown with this message: ", len(png))) {
		t.Fatalf("model input = %q", input)
	}
	if copied, err := os.ReadFile(notesPath); err != nil || !bytes.Equal(copied, notes) {
		t.Fatalf("workstation copy = %q, %v", copied, err)
	}

	// The thread shows the owner's files on their message and the book under the reply.
	listed := listMessages(t, c, thread)
	if len(listed.Items) != 2 || len(listed.Items[0].Files) != 2 || len(listed.Items[1].Files) != 1 {
		t.Fatalf("messages = %+v", listed.Items)
	}
	sent := listed.Items[1].Files[0]
	if sent.Name != "红楼梦.epub" || sent.MIMEType != "application/epub+zip" || sent.Origin != "agent" || listed.Items[1].RunID != first.RunID {
		t.Fatalf("sent file = %+v", sent)
	}
	stored, content, err := c.Services().Threads.OpenFile(ctx, thread, sent.ID)
	if err != nil {
		t.Fatalf("open the sent file: %v", err)
	}
	downloaded, err := io.ReadAll(content)
	_ = content.Close()
	if err != nil || !bytes.Equal(downloaded, book) || stored.Name != "红楼梦.epub" {
		t.Fatalf("download: %q (%d bytes), %v", stored.Name, len(downloaded), err)
	}
	_, _, err = c.Services().Threads.OpenFile(ctx, "other", sent.ID)
	wantErr(t, "open the file in another thread", err, core.ErrThreadFileNotFound)

	// A message can send files without text, and the photo stays in view on later turns.
	again := mustUpload(t, c, thread, "page.txt", []byte("第二回"))
	sendMessageAs(t, c, thread, core.NewActionID(), "", []string{again.ID}, sendStarted)
	waitNewRun(t, c, thread, first.RunID)
	if input := lastOwnerInput(provider.Request(len(provider.Requests()) - 1)); !strings.HasPrefix(input, "[Files the owner sent with this message]\n- page.txt") {
		t.Fatalf("files-only input = %q", input)
	}
	if got := requestImageURLs(provider.Request(len(provider.Requests()) - 1)); !slices.Equal(got, []string{dataURL}) {
		t.Fatalf("later request images = %d, want the photo", len(got))
	}

	// Deleting the thread deletes its files; the next run anywhere removes their workstation copies.
	deleteThread(t, c, thread)
	if entries, err := os.ReadDir(filepath.Join(cfg.Runtime.StorageDir, "files")); err != nil || len(entries) != 0 {
		t.Fatalf("stored files after delete = %v, %v", entries, err)
	}
	other := newThread(t, c, "别的", "")
	sendOwner(t, c, other, "在吗")
	waitNewRun(t, c, other, "")
	if entries, err := os.ReadDir(filepath.Join(localDir(t, cfg), "uploads")); err != nil || len(entries) != 0 {
		t.Fatalf("workstation uploads after delete = %v, %v", entries, err)
	}
	if ids, err := c.store.OwnerThreadFileIDs(ctx); err != nil || len(ids) != 0 {
		t.Fatalf("owner files after delete = %v, %v", ids, err)
	}
}

// TestFilesOfARunWithoutAReplyStayInTheThread has the agent send a file and
// then fail before it replies; the thread still shows the file after the
// owner's message, with the call that sent it and why the run failed, dated
// by the last thing the run did.
func TestFilesOfARunWithoutAReplyStayInTheThread(t *testing.T) {
	// The model has nothing scripted after the tool call, so the run fails before replying.
	provider := acorntest.NewModel(
		acorntest.Call("call_send", "send_file", map[string]string{"path": "report.txt"}),
	)
	cfg := serveModel(t, provider, "")
	if err := os.WriteFile(filepath.Join(agentHome(t, cfg), "report.txt"), []byte("周报"), 0o644); err != nil {
		t.Fatal(err)
	}
	c := openKernel(t, cfg, core.ApprovalRules{})
	defer closeKernel(t, c)
	thread := newThread(t, c, "周报", "")

	run := sendMessage(t, c, thread, "把周报发我", sendStarted)
	waitRun(t, c, run.Run.ID, "failed")

	listed := listMessages(t, c, thread)
	if len(listed.Items) != 2 || listed.Items[0].Role != "user" {
		t.Fatalf("messages = %+v", listed.Items)
	}
	reply := listed.Items[1]
	if reply.Role != "assistant" || reply.ID != run.Run.ID || reply.RunID != run.Run.ID || reply.Content.Text != "" || len(reply.Files) != 1 {
		t.Fatalf("message after the owner's = %+v", reply)
	}
	if sent := reply.Files[0]; sent.Name != "report.txt" || sent.Origin != "agent" || reply.CreatedAt.Before(sent.CreatedAt) {
		t.Fatalf("sent file = %+v, message of %s", sent, reply.CreatedAt)
	}
	if len(reply.Steps) != 1 || reply.Steps[0].ToolName != "send_file" || reply.Steps[0].Outcome != api.ToolStepSucceeded || reply.RunError == "" {
		t.Fatalf("steps = %+v, run error %q", reply.Steps, reply.RunError)
	}
}
