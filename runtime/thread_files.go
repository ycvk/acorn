package runtime

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"path"
	"slices"
	"strings"

	"github.com/cloudwego/eino/schema"
	"github.com/ycvk/acorn/core"
)

// UploadHost keeps copies of the files the owner sent where the agent works
// on them, each thread's in a directory of its own. Uploads lists the ids of
// the files copied by thread.
type UploadHost interface {
	UploadDir(sessionID string) (string, error)
	Uploads(ctx context.Context) (map[string][]string, error)
	PutUpload(ctx context.Context, sessionID, id, name string, content io.Reader, size int64) error
	DeleteUpload(ctx context.Context, sessionID, id string) error
}

// ownerFiles are the files the owner sent in a run's thread and where their
// copies are. dir is empty when there are none, with missing saying why.
type ownerFiles struct {
	byMessage map[int64][]core.ThreadFile
	dir       string
	missing   string
	// notes are what the extension tells the model about owner messages, by
	// message id.
	notes []map[int64]string
}

// loadOwnerFiles reads the files the owner sent in the thread and copies
// them where the agent works. Copies of files no thread holds any more are
// removed, so a deleted thread's files go too. When the copies fail, the run
// goes on and the model is told why.
func loadOwnerFiles(ctx context.Context, files core.ThreadFiles, host UploadHost, sessionID string) (ownerFiles, error) {
	all, err := files.ThreadFiles(ctx, sessionID)
	if err != nil {
		return ownerFiles{}, fmt.Errorf("thread files: %w", err)
	}
	out := ownerFiles{byMessage: map[int64][]core.ThreadFile{}}
	var sent []core.ThreadFile
	for _, file := range all {
		if file.Origin == core.ThreadFileFromOwner && file.MessageID > 0 {
			out.byMessage[file.MessageID] = append(out.byMessage[file.MessageID], file)
			sent = append(sent, file)
		}
	}
	out.dir, out.missing = ownerFileCopies(ctx, files, host, sessionID, sent)
	return out, nil
}

// ownerFileCopies copies sent where the agent works and returns the
// directory, or why there is none.
func ownerFileCopies(ctx context.Context, files core.ThreadFiles, host UploadHost, sessionID string, sent []core.ThreadFile) (dir, missing string) {
	dir, err := copyOwnerFiles(ctx, files, host, sessionID, sent)
	if err != nil {
		slog.Warn("owner file copies failed", "thread", sessionID, "error", err)
		return "", err.Error()
	}
	return dir, ""
}

func copyOwnerFiles(ctx context.Context, files core.ThreadFiles, host UploadHost, sessionID string, sent []core.ThreadFile) (string, error) {
	dir, err := host.UploadDir(sessionID)
	if err != nil {
		return "", err
	}
	present, err := sweepOwnerFiles(ctx, files, host)
	if err != nil {
		return "", err
	}
	for _, file := range sent {
		if slices.Contains(present[sessionID], file.ID) {
			continue
		}
		if err := putOwnerFile(ctx, files, host, sessionID, file); err != nil {
			return "", err
		}
	}
	return dir, nil
}

// sweepOwnerFiles removes the copies of files no thread holds any more and
// returns those that were there, by thread.
func sweepOwnerFiles(ctx context.Context, files core.ThreadFiles, host UploadHost) (map[string][]string, error) {
	present, err := host.Uploads(ctx)
	if err != nil {
		return nil, err
	}
	live, err := files.OwnerThreadFileIDs(ctx)
	if err != nil {
		return nil, err
	}
	keep := map[string]bool{}
	for _, id := range live {
		keep[id] = true
	}
	for thread, ids := range present {
		for _, id := range ids {
			if keep[id] {
				continue
			}
			if err := host.DeleteUpload(ctx, thread, id); err != nil {
				return nil, err
			}
		}
	}
	return present, nil
}

func putOwnerFile(ctx context.Context, files core.ThreadFiles, host UploadHost, sessionID string, file core.ThreadFile) error {
	_, content, err := files.OpenThreadFile(ctx, sessionID, file.ID)
	if err != nil {
		return err
	}
	defer content.Close()
	return host.PutUpload(ctx, sessionID, file.ID, file.Name, content, file.Size)
}

// agentMessage is an owner message as an agent gets it: its text, then the
// files the owner sent with it by the paths of their copies, and the images
// among them.
func agentMessage(ctx context.Context, files core.ThreadFiles, host UploadHost, sessionID, text string, fileIDs []string) (string, []core.AgentImage, error) {
	if len(fileIDs) == 0 {
		return text, nil, nil
	}
	all, err := files.ThreadFiles(ctx, sessionID)
	if err != nil {
		return "", nil, fmt.Errorf("thread files: %w", err)
	}
	var sent []core.ThreadFile
	var images []core.AgentImage
	for _, id := range fileIDs {
		i := slices.IndexFunc(all, func(f core.ThreadFile) bool { return f.ID == id })
		if i < 0 {
			return "", nil, fmt.Errorf("%w: %s", core.ErrThreadFileNotFound, id)
		}
		file := all[i]
		sent = append(sent, file)
		if !file.InlineImage() {
			continue
		}
		data, err := readThreadFile(ctx, files, sessionID, id)
		if err != nil {
			return "", nil, fmt.Errorf("image %s: %w", id, err)
		}
		images = append(images, core.AgentImage{MIME: file.MIME, Data: data})
	}
	var copies ownerFiles
	copies.dir, copies.missing = ownerFileCopies(ctx, files, host, sessionID, sent)
	return strings.TrimSpace(text + "\n\n" + copies.filesNote(sent, false)), images, nil
}

// ownerFileImages loads the images the model is shown for messages in
// history.
func ownerFileImages(ctx context.Context, files core.ThreadFiles, sessionID string, owner ownerFiles, messages []core.SessionMessageRecord) (map[int64][]*schema.UserInputImage, error) {
	images := map[int64][]*schema.UserInputImage{}
	for _, msg := range messages {
		for _, file := range owner.byMessage[msg.ID] {
			if !file.InlineImage() {
				continue
			}
			data, err := readThreadFile(ctx, files, sessionID, file.ID)
			if err != nil {
				return nil, fmt.Errorf("image %s for message %d: %w", file.ID, msg.ID, err)
			}
			images[msg.ID] = append(images[msg.ID], &schema.UserInputImage{Base64Data: base64.StdEncoding.EncodeToString(data), MIMEType: file.MIME})
		}
	}
	return images, nil
}

func readThreadFile(ctx context.Context, files core.ThreadFiles, sessionID, fileID string) ([]byte, error) {
	_, content, err := files.OpenThreadFile(ctx, sessionID, fileID)
	if err != nil {
		return nil, err
	}
	data, readErr := io.ReadAll(content)
	return data, errors.Join(readErr, content.Close())
}

// note tells the model what came with an owner message: the extension's
// notes on it and the files the owner attached.
func (o ownerFiles) note(messageID int64) string {
	parts := make([]string, 0, len(o.notes)+1)
	for _, notes := range o.notes {
		parts = append(parts, notes[messageID])
	}
	return strings.TrimSpace(strings.Join(append(parts, o.filesNote(o.byMessage[messageID], true)), "\n"))
}

// filesNote lists the files the owner sent with a message for the model;
// shown says it is shown the images among them, which an agent may not be.
func (o ownerFiles) filesNote(sent []core.ThreadFile, shown bool) string {
	if len(sent) == 0 {
		return ""
	}
	lines := []string{"[Files the owner sent with this message]"}
	for _, file := range sent {
		line := fmt.Sprintf("- %s (%s, %s)", file.Name, file.MIME, humanBytes(file.Size))
		if shown && file.InlineImage() {
			line += ", shown with this message"
		}
		if o.dir != "" {
			line += ": " + path.Join(o.dir, file.ID, file.Name)
		}
		lines = append(lines, line)
	}
	if o.dir == "" {
		lines = append(lines, "They could not be copied for you: "+o.missing)
	}
	return strings.Join(lines, "\n")
}

func humanBytes(n int64) string {
	switch {
	case n >= 1<<20:
		return fmt.Sprintf("%.1f MiB", float64(n)/(1<<20))
	case n >= 1<<10:
		return fmt.Sprintf("%.1f KiB", float64(n)/(1<<10))
	default:
		return fmt.Sprintf("%d B", n)
	}
}
