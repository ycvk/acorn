package acorn

import (
	"bytes"
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"io/fs"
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
// file with a message, has the agent send back a book from the host,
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

	// The model sees the photo and where both files are on the host.
	dataURL := "data:image/png;base64," + base64.StdEncoding.EncodeToString(png)
	if got := requestImageURLs(provider.Request(0)); !slices.Equal(got, []string{dataURL}) {
		t.Fatalf("request images = %d, want the photo", len(got))
	}
	input := lastOwnerInput(provider.Request(0))
	notesPath := filepath.Join(uploadsOf(t, c, thread), text.ID, "读书笔记.txt")
	if !strings.Contains(input, "找一本红楼梦给我") || !strings.Contains(input, fmt.Sprintf("- 读书笔记.txt (text/plain, %d B): %s", len(notes), notesPath)) || !strings.Contains(input, fmt.Sprintf("- photo.png (image/png, %d B), shown with this message: ", len(png))) {
		t.Fatalf("model input = %q", input)
	}
	if copied, err := os.ReadFile(notesPath); err != nil || !bytes.Equal(copied, notes) {
		t.Fatalf("host copy = %q, %v", copied, err)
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

	// Deleting the thread deletes its files; the next run anywhere removes their copies on the host.
	deleteThread(t, c, thread)
	if entries, err := os.ReadDir(filepath.Join(cfg.Runtime.StorageDir, "files")); err != nil || len(entries) != 0 {
		t.Fatalf("stored files after delete = %v, %v", entries, err)
	}
	other := newThread(t, c, "别的", "")
	sendOwner(t, c, other, "在吗")
	waitNewRun(t, c, other, "")
	if entries, err := os.ReadDir(filepath.Join(localDir(t, cfg), "uploads")); err != nil || len(entries) != 0 {
		t.Fatalf("host uploads after delete = %v, %v", entries, err)
	}
	if ids, err := c.store.OwnerThreadFileIDs(ctx); err != nil || len(ids) != 0 {
		t.Fatalf("owner files after delete = %v, %v", ids, err)
	}
}

// uploadsOf is where the copies of the files the owner sent in a thread are.
func uploadsOf(t *testing.T, k *Kernel, threadID string) string {
	t.Helper()
	dir, err := k.local.UploadDir(threadID)
	if err != nil {
		t.Fatal(err)
	}
	return dir
}

var testPNG = []byte("\x89PNG\r\n\x1a\n\x00\x00\x00\rIHDR fake image")

// Claude Code gets the files of the owner's message: the images shown, and
// every file by the path of its copy, which it may read, in this thread
// alone, without asking. Files of a message sent while it works come with
// the message.
func TestClaudeCodeGetsTheFilesTheOwnerSends(t *testing.T) {
	claude := acorntest.NewClaude(t, acorntest.ClaudeScript{Turns: []acorntest.ClaudeTurn{
		{Steps: []acorntest.ClaudeStep{
			{Tool: &acorntest.ClaudeTool{ID: "toolu_1", Name: "Bash", Input: map[string]any{"command": "look"}, Output: "ok", Await: true}},
			{Say: "看完了"},
		}},
		{Steps: []acorntest.ClaudeStep{{Say: "收到"}}},
	}})
	k, thread, _ := openClaude(t, claude, Hooks{})
	defer closeKernel(t, k)
	photo, table := mustUpload(t, k, thread, "photo.png", testPNG), mustUpload(t, k, thread, "表 1.csv", []byte("a,b\n"))
	run := sendMessageAs(t, k, thread, core.NewActionID(), "看看这两个", []string{photo.ID, table.ID}, sendStarted).Run
	startedCall(t, k, thread)
	late := mustUpload(t, k, thread, "late.png", testPNG)
	sendMessageAs(t, k, thread, core.NewActionID(), "还有这张", []string{late.ID}, sendQueued)
	waitRun(t, k, run.ID, "completed")

	dir := uploadsOf(t, k, thread)
	want := fmt.Sprintf("看看这两个\n\n[Files the owner sent with this message]\n- photo.png (image/png, %d B): %s\n- 表 1.csv (text/csv, 4 B): %s",
		len(testPNG), filepath.Join(dir, photo.ID, "photo.png"), filepath.Join(dir, table.ID, "表 1.csv"))
	if got := claude.Logged(t, "message"); len(got) != 1 || got[0].Text != want || !slices.Equal(got[0].Images, []string{"image/png"}) {
		t.Fatalf("Claude Code was sent %+v, want %q", got, want)
	}
	want = fmt.Sprintf("还有这张\n\n[Files the owner sent with this message]\n- late.png (image/png, %d B): %s", len(testPNG), filepath.Join(dir, late.ID, "late.png"))
	if got := claude.Logged(t, "read"); len(got) != 1 || got[0].Text != want || !slices.Equal(got[0].Images, []string{"image/png"}) {
		t.Fatalf("Claude Code read %+v, want %q", got, want)
	}
	if copied, err := os.ReadFile(filepath.Join(dir, table.ID, "表 1.csv")); err != nil || string(copied) != "a,b\n" {
		t.Fatalf("copy = %q, %v", copied, err)
	}
	args := claude.Logged(t, "start")[0].Args
	if i := slices.Index(args, "--allowedTools"); i < 0 || args[i+1] != "Read(/"+dir+"/**)" || filepath.Base(dir) != thread {
		t.Fatalf("Claude Code was started with %q", args)
	}
	listed := listMessages(t, k, thread)
	if len(listed.Items) != 3 || listed.Items[0].Content.Text != "看看这两个" || len(listed.Items[0].Files) != 2 || len(listed.Items[1].Files) != 1 || listed.Items[1].RunID != run.ID {
		t.Fatalf("messages = %+v", listed.Items)
	}

	events := runEvents(t, k, run.ID)
	taken := slices.IndexFunc(events, func(e api.RunEvent) bool { return e.Type == "run.input" })
	if taken < 0 {
		t.Fatal("the run does not record the message it took")
	}
	if data := events[taken].Data.(api.RunInputData); len(data.Files) != 1 || data.Files[0].ID != late.ID || data.Files[0].Name != "late.png" || data.Files[0].MIMEType != "image/png" || data.Files[0].SizeBytes != int64(len(testPNG)) {
		t.Fatalf("run.input = %+v", data)
	}

	// Files alone are a message too.
	alone := mustUpload(t, k, thread, "alone.txt", []byte("x"))
	next := sendMessageAs(t, k, thread, core.NewActionID(), "", []string{alone.ID}, sendStarted).Run
	waitRun(t, k, next.ID, "completed")
	if got := claude.Logged(t, "message"); len(got) != 2 || !strings.HasPrefix(got[1].Text, "[Files the owner sent with this message]\n- alone.txt") || got[1].Images != nil {
		t.Fatalf("Claude Code was sent %+v", got)
	}

	// The copies go with the thread, at the next turn of any other.
	deleteThread(t, k, thread)
	other, err := k.Services().Threads.CreateThread(context.Background(), "other", t.TempDir(), "claude")
	if err != nil {
		t.Fatal(err)
	}
	last := sendOwner(t, k, other.ID, "在吗")
	sendMessage(t, k, other.ID, "好", sendQueued)
	waitRun(t, k, last.ID, "completed")
	if _, err := os.Stat(dir); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("the copies of a deleted thread's files stayed: %v", err)
	}
}

// An ACP agent gets the files by path, and is shown the images when it takes
// images. A message with files sent during its turn is the next turn.
func TestAnACPAgentGetsTheFilesTheOwnerSends(t *testing.T) {
	for _, images := range []bool{true, false} {
		t.Run(fmt.Sprintf("images %t", images), func(t *testing.T) {
			agent := acorntest.NewAgent(t, acorntest.AgentScript{Images: images, Turns: []acorntest.AgentTurn{
				{Steps: []acorntest.AgentStep{{Tool: &acorntest.AgentTool{ID: "call_write", Kind: "edit", Title: "Write notes.txt", Write: "notes.txt", Ask: true}}, {Say: "First done."}}},
				{Steps: []acorntest.AgentStep{{Say: "Second done."}}},
			}})
			k := openKernel(t, serveModel(t, acorntest.NewModel(), agent.Config("fake")), core.ApprovalRules{})
			defer closeKernel(t, k)
			created, err := k.Services().Threads.CreateThread(context.Background(), "agent", t.TempDir(), "fake")
			if err != nil {
				t.Fatal(err)
			}
			thread := created.ID
			first := sendOwner(t, k, thread, "first")
			action := waitPendingAction(t, k, first.ID)
			photo := mustUpload(t, k, thread, "photo.png", testPNG)
			sendMessageAs(t, k, thread, core.NewActionID(), "second", []string{photo.ID}, sendQueued)
			decide(t, k, action.ActionID, "accept")
			waitRun(t, k, first.ID, "completed")
			waitNewRun(t, k, thread, first.ID)
			var shown []string
			if images {
				shown = []string{"image/png"}
			}
			want := fmt.Sprintf("second\n\n[Files the owner sent with this message]\n- photo.png (image/png, %d B): %s", len(testPNG), filepath.Join(uploadsOf(t, k, thread), photo.ID, "photo.png"))
			if prompts := agent.Logged(t, "session/prompt"); len(prompts) != 2 || prompts[1].Text != want || !slices.Equal(prompts[1].Images, shown) {
				t.Fatalf("prompts = %+v, want %q", prompts, want)
			}
		})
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
