package wire

import (
	"bytes"
	"context"
	"encoding/base64"
	"fmt"
	"io"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/ycvk/acorn/internal/api"
	"github.com/ycvk/acorn/internal/core"
	oakconfig "github.com/ycvk/acorn/internal/oak/config"
)

// localDir is <storage_dir>/local, where the kernel's host keeps its files, made
// so a test can put files there before the container opens.
func localDir(t *testing.T, cfg *oakconfig.Config) string {
	t.Helper()
	dir := filepath.Join(cfg.Runtime.StorageDir, "local")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	return dir
}

// agentHome is the agent's own directory, where its relative paths resolve,
// made so a test can put files there before the container opens.
func agentHome(t *testing.T, cfg *oakconfig.Config) string {
	t.Helper()
	dir := filepath.Join(localDir(t, cfg), "home")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	return dir
}

// upload sends a file to a thread the way the owner does.
func upload(c *Container, threadID, name string, content []byte) (api.ThreadFileInfo, error) {
	return c.Services().Threads.UploadFile(context.Background(), threadID, name, bytes.NewReader(content))
}

func mustUpload(t *testing.T, c *Container, threadID, name string, content []byte) api.ThreadFileInfo {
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
	provider := &fakeOpenAI{replies: []string{
		toolCallChunk("call_send", "send_file", map[string]string{"path": "books/hlm.epub", "name": "红楼梦.epub"}),
		textReply("发给你了：红楼梦.epub"),
		textReply("看到了"),
		textReply("收到"),
	}}
	server := httptest.NewServer(provider)
	defer server.Close()
	cfg := writeTestConfig(t, server.URL, "files:\n  max_upload_mib: 1\n")
	home := agentHome(t, cfg)
	if err := os.MkdirAll(filepath.Join(home, "books"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(home, "books", "hlm.epub"), book, 0o644); err != nil {
		t.Fatal(err)
	}
	c, err := NewContainer(context.Background(), cfg, Options{})
	if err != nil {
		t.Fatalf("container: %v", err)
	}
	defer c.Close()
	ctx := context.Background()
	thread, err := c.threads.CreateThread(ctx, "书", "")
	if err != nil {
		t.Fatal(err)
	}

	png := []byte("\x89PNG\r\n\x1a\n\x00\x00\x00\rIHDR fake image")
	notes := []byte("第一回 甄士隐梦幻识通灵")
	photo := mustUpload(t, c, thread.ID, "photo.png", png)
	text := mustUpload(t, c, thread.ID, "读书笔记.txt", notes)
	if photo.MIMEType != "image/png" || text.Name != "读书笔记.txt" || text.MIMEType != "text/plain" || text.Origin != "owner" {
		t.Fatalf("uploaded = %+v %+v", photo, text)
	}
	_, err = upload(c, thread.ID, "big.bin", bytes.Repeat([]byte{1}, 1<<20+1))
	wantErr(t, "upload a file over the limit", err, core.ErrThreadFileTooLarge)
	_, err = c.Services().Runs.SendMessage(ctx, thread.ID, "x", []string{"file_00000000000000000000000000000000"}, core.NewActionID())
	wantErr(t, "send a file the thread does not have", err, core.ErrInvalidThreadFile)

	sendMessageAs(t, c, thread.ID, core.NewActionID(), "找一本红楼梦给我，顺便看看这两个", []string{photo.ID, text.ID}, sendStarted)
	first := waitNewRun(t, c, thread.ID, "")

	// The model sees the photo and where both files are on the workstation.
	dataURL := "data:image/png;base64," + base64.StdEncoding.EncodeToString(png)
	if got := requestImageURLs(provider.request(0)); !slices.Equal(got, []string{dataURL}) {
		t.Fatalf("request images = %d, want the photo", len(got))
	}
	input := lastOwnerInput(provider.request(0))
	notesPath := filepath.Join(localDir(t, cfg), "uploads", text.ID, "读书笔记.txt")
	if !strings.Contains(input, "找一本红楼梦给我") || !strings.Contains(input, fmt.Sprintf("- 读书笔记.txt (text/plain, %d B): %s", len(notes), notesPath)) || !strings.Contains(input, fmt.Sprintf("- photo.png (image/png, %d B), shown with this message: ", len(png))) {
		t.Fatalf("model input = %q", input)
	}
	if copied, err := os.ReadFile(notesPath); err != nil || !bytes.Equal(copied, notes) {
		t.Fatalf("workstation copy = %q, %v", copied, err)
	}

	// The thread shows the owner's files on their message and the book under the reply.
	listed := listMessages(t, c, thread.ID)
	if len(listed.Items) != 2 || len(listed.Items[0].Files) != 2 || len(listed.Items[1].Files) != 1 {
		t.Fatalf("messages = %+v", listed.Items)
	}
	sent := listed.Items[1].Files[0]
	if sent.Name != "红楼梦.epub" || sent.MIMEType != "application/epub+zip" || sent.Origin != "agent" || listed.Items[1].RunID != first.RunID {
		t.Fatalf("sent file = %+v", sent)
	}
	stored, content, err := c.Services().Threads.OpenFile(ctx, thread.ID, sent.ID)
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
	again := mustUpload(t, c, thread.ID, "page.txt", []byte("第二回"))
	sendMessageAs(t, c, thread.ID, core.NewActionID(), "", []string{again.ID}, sendStarted)
	waitNewRun(t, c, thread.ID, first.RunID)
	if input := lastOwnerInput(provider.request(provider.requestCount() - 1)); !strings.HasPrefix(input, "[Files the owner sent with this message]\n- page.txt") {
		t.Fatalf("files-only input = %q", input)
	}
	if got := requestImageURLs(provider.request(provider.requestCount() - 1)); !slices.Equal(got, []string{dataURL}) {
		t.Fatalf("later request images = %d, want the photo", len(got))
	}

	// Deleting the thread deletes its files; the next run anywhere removes their workstation copies.
	deleteThread(t, c, thread.ID)
	if entries, err := os.ReadDir(filepath.Join(cfg.Runtime.StorageDir, "files")); err != nil || len(entries) != 0 {
		t.Fatalf("stored files after delete = %v, %v", entries, err)
	}
	other, err := c.threads.CreateThread(ctx, "别的", "")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := startOwnerRun(ctx, c, other.ID, "在吗"); err != nil {
		t.Fatal(err)
	}
	waitNewRun(t, c, other.ID, "")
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
	provider := &fakeOpenAI{replies: []string{
		toolCallChunk("call_send", "send_file", map[string]string{"path": "report.txt"}),
	}}
	server := httptest.NewServer(provider)
	defer server.Close()
	cfg := writeTestConfig(t, server.URL, "")
	if err := os.WriteFile(filepath.Join(agentHome(t, cfg), "report.txt"), []byte("周报"), 0o644); err != nil {
		t.Fatal(err)
	}
	c, err := NewContainer(context.Background(), cfg, Options{})
	if err != nil {
		t.Fatalf("container: %v", err)
	}
	defer c.Close()
	thread, err := c.threads.CreateThread(context.Background(), "周报", "")
	if err != nil {
		t.Fatal(err)
	}

	run := sendMessage(t, c, thread.ID, "把周报发我", sendStarted)
	waitRunStatus(t, c, run.Run.ID, "failed")

	listed := listMessages(t, c, thread.ID)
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

// lastOwnerInput is the text of the last user message a request sends.
func lastOwnerInput(request map[string]any) string {
	messages := requestMessages(request)
	for i := len(messages) - 1; i >= 0; i-- {
		if messages[i]["role"] == "user" {
			return chatContentText(messages[i]["content"])
		}
	}
	return ""
}
