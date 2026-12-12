package memory

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/ycvk/acorn/internal/core"
	"github.com/ycvk/acorn/internal/oak/domain"
)

// WithdrawForOwner takes back a memory the owner forgets in the app. Only the
// memory goes: what it was drawn from, and the replies, tool results and
// thoughts of the runs that read it, stay.
func (e *Engine) WithdrawForOwner(ctx context.Context, id string) (domain.MemoryRecord, error) {
	return e.cfg.Store.WithdrawMemory(ctx, id, e.cfg.Clock())
}

// ForgetThreadForOwner forgets the conversation the owner deletes: every
// message and tool result of the thread, on a request recorded as the owner's
// source. A thread with nothing to forget returns an empty exclusion.
func (e *Engine) ForgetThreadForOwner(ctx context.Context, threadID, title string) (core.MemoryForgotten, error) {
	sources, err := e.cfg.Store.ThreadMemorySourceIDs(ctx, threadID)
	if err != nil {
		return core.MemoryForgotten{}, err
	}
	return e.forgetForOwner(ctx, sources, "Delete conversation: "+title, "owner deleted the conversation")
}

// ForgetNoteForOwner forgets the note the owner deletes: every revision of
// it, on a request recorded as the owner's source. A note with nothing to
// forget returns an empty exclusion.
func (e *Engine) ForgetNoteForOwner(ctx context.Context, path, title string) (core.MemoryForgotten, error) {
	sources, err := e.cfg.Store.KnowledgeMemorySourceIDs(ctx, path)
	if err != nil {
		return core.MemoryForgotten{}, err
	}
	return e.forgetForOwner(ctx, sources, "Delete note: "+title, "owner deleted the note")
}

// forgetForOwner forgets sources on a request with body recorded as the
// owner's source. No sources returns an empty exclusion.
func (e *Engine) forgetForOwner(ctx context.Context, sources []string, body, reason string) (core.MemoryForgotten, error) {
	if len(sources) == 0 {
		return core.MemoryForgotten{}, nil
	}
	request, err := e.ownerRequest(ctx, body)
	if err != nil {
		return core.MemoryForgotten{}, err
	}
	return e.cfg.Store.ForgetMemory(ctx, domain.MemoryForget{
		SourceIDs:       sources,
		RequestSourceID: request.ID,
		Reason:          reason,
		Now:             e.cfg.Clock(),
	})
}

// CorrectForOwner supersedes a fact with the owner's own wording from the
// app; the wording is the new fact's evidence. Scope and entities carry over.
func (e *Engine) CorrectForOwner(ctx context.Context, id string, revision int64, content string) (domain.MemoryRecord, error) {
	content = strings.TrimSpace(content)
	if content == "" {
		return domain.MemoryRecord{}, errors.New("correction content is required")
	}
	read, err := e.cfg.Store.ReadMemory(ctx, id)
	if err != nil {
		return domain.MemoryRecord{}, err
	}
	if read.Record.Kind != "fact" {
		return domain.MemoryRecord{}, fmt.Errorf("%w: %s is a %s", domain.ErrMemoryNotFact, id, read.Record.Kind)
	}
	if read.Record.Revision != revision {
		return domain.MemoryRecord{}, core.ErrMemoryConflict
	}
	request, err := e.ownerRequest(ctx, content)
	if err != nil {
		return domain.MemoryRecord{}, err
	}
	return e.correct(ctx, CorrectInput{
		ID:       id,
		Revision: revision,
		Content:  content,
		SourceID: request.ID,
		Quote:    content,
		Scope:    read.Record.Scope,
		Entities: read.Record.Entities,
	})
}

func (e *Engine) ownerRequest(ctx context.Context, body string) (core.MemorySource, error) {
	now := e.cfg.Clock()
	sum := sha256.Sum256([]byte(now.Format(time.RFC3339Nano) + "\x00" + body))
	id := "request:" + hex.EncodeToString(sum[:16])
	return e.cfg.Store.RegisterMemorySource(ctx, core.MemorySource{
		ID: id, Kind: domain.MemoryRequestSource, ObjectID: id, Version: "1", Speaker: "owner", Body: body, RecordedAt: now,
	})
}
