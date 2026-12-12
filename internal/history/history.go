// Package history loads a thread's history for a run: the complete recent
// messages, and a summary of the older ones that it keeps up to date.
package history

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/ycvk/acorn/internal/core"
)

// Token limits of thread history.
const (
	// BatchTokens bounds the input of one model call over thread text.
	BatchTokens = 8192
	// HistoryTokens bounds the recent thread text and summaries a run loads.
	HistoryTokens = 65536
)

// Summarize asks the model for a thread summary of input, following
// instruction, in at most maxOutput tokens, and returns its reply trimmed.
type Summarize func(ctx context.Context, instruction, input string, maxOutput int) (string, error)

type Config struct {
	Store     core.SourceStore
	Count     func(context.Context, string) (int, error)
	Clock     func() time.Time
	Summarize Summarize
}

// Threads loads thread history and keeps thread summaries.
type Threads struct{ cfg Config }

func New(cfg Config) (*Threads, error) {
	if cfg.Store == nil || cfg.Count == nil || cfg.Clock == nil || cfg.Summarize == nil {
		return nil, errors.New("history requires store, token counter, clock and summarize")
	}
	return &Threads{cfg: cfg}, nil
}

type History struct {
	Messages  []core.SessionMessageRecord
	Summary   *core.ThreadSummary
	SourceIDs []string
	Epoch     int64
	Tokens    int
}

// History selects complete recent messages and incrementally summarizes the
// older prefix. through binds a run to its input even when another turn
// arrives; after, when positive, leaves out the messages up to it and the
// summary, so a run sees only its own input. The sources a summary is
// written from for the history are recorded against runID.
func (t *Threads) History(ctx context.Context, runID, session string, after, through int64, budget int) (History, error) {
	out := History{}
	epoch, err := t.cfg.Store.MemoryEpoch(ctx)
	if err != nil {
		return out, err
	}
	out.Epoch = epoch
	if budget <= 0 {
		return out, errors.New("history budget must be positive")
	}
	summaryBudget := threadSummaryBudget(budget)
	recentBudget := budget - summaryBudget
	end := through
	for {
		page, cursor, err := t.cfg.Store.MemoryMessages(ctx, session, after, end, true, 128)
		if err != nil {
			return out, err
		}
		stop := false
		for _, m := range page {
			n, err := t.cfg.Count(ctx, m.Content)
			if err != nil {
				return out, err
			}
			n += 64
			if len(out.Messages) == 0 && n <= budget {
				summaryBudget = min(summaryBudget, budget-n)
				recentBudget = budget - summaryBudget
			}
			if out.Tokens+n > recentBudget {
				if len(out.Messages) == 0 {
					return out, fmt.Errorf("current input requires %d tokens; history budget is %d", n, recentBudget)
				}
				stop = true
				break
			}
			out.Messages = append(out.Messages, m)
			out.Tokens += n
		}
		if stop || cursor <= after+1 {
			break
		}
		end = cursor - 1
	}
	slices.Reverse(out.Messages)
	if after == 0 && len(out.Messages) > 0 && summaryBudget >= minThreadSummaryTokens {
		cutoff := out.Messages[0].ID - 1
		out.Summary, err = t.summarizeThrough(ctx, runID, session, cutoff, epoch, summaryBudget)
		if err != nil {
			return out, err
		}
	}
	if out.Summary != nil {
		out.SourceIDs = append(out.SourceIDs, out.Summary.SourceIDs...)
		n, err := t.cfg.Count(ctx, out.Summary.Content)
		if err != nil {
			return out, err
		}
		out.Tokens += n + 64
	}
	for _, m := range out.Messages {
		out.SourceIDs = append(out.SourceIDs, core.MessageSourceID(m.ID))
	}
	latest, err := t.cfg.Store.MemoryEpoch(ctx)
	if err != nil {
		return out, err
	}
	if latest != out.Epoch {
		return out, core.ErrMemoryExcluded
	}
	return out, nil
}

// threadSummaryBudget is the share of a history budget reserved for the
// thread summary: an eighth of the budget within [1024, 8192], so a larger
// history budget carries a fuller summary of decisions, conditions and
// speakers. Below 8192 the summary takes at most a quarter, capped at 1024.
func threadSummaryBudget(budget int) int {
	if budget < 8192 {
		return min(1024, budget/4)
	}
	return min(8192, max(1024, budget/8))
}

// minThreadSummaryTokens is the smallest summary budget that holds the
// summary's sections; with less, no summary is written.
const minThreadSummaryTokens = 512

// threadSummaryAttempts is how many times a thread summary is asked for
// before a reply that misses its sections fails history.
const threadSummaryAttempts = 2

func (t *Threads) summarizeThrough(ctx context.Context, runID, session string, through, epoch int64, budget int) (*core.ThreadSummary, error) {
	if through <= 0 {
		return nil, nil
	}
	summary, err := t.cfg.Store.LoadThreadSummary(ctx, session)
	if err != nil {
		return nil, err
	}
	if summary != nil && summary.ThroughMessageID > through {
		return nil, fmt.Errorf("thread summary cursor %d is newer than run history %d", summary.ThroughMessageID, through)
	}
	var cursor int64
	if summary != nil {
		cursor = summary.ThroughMessageID
	}
	instruction := threadSummaryInstruction(budget - 64)
pages:
	for cursor < through {
		page, next, err := t.cfg.Store.MemoryMessages(ctx, session, cursor, through, false, 64)
		if err != nil {
			return nil, err
		}
		if next == 0 {
			break
		}
		if len(page) == 0 {
			cursor = next
			continue
		}
		previous := ""
		var sources []string
		if summary != nil {
			previous = summary.Content
			sources = append(sources, summary.SourceIDs...)
		}
		prefix := previousSummary(previous)
		var texts []string
		processed := cursor
		for _, m := range page {
			line := fmt.Sprintf("source=message:%d speaker=%s\n%s", m.ID, m.Role, m.Content)
			candidate := prefix + "\n" + strings.Join(append(append([]string(nil), texts...), line), "\n")
			n, err := t.cfg.Count(ctx, instruction+candidate)
			if err != nil {
				return nil, err
			}
			if n > BatchTokens-128 {
				if len(texts) == 0 {
					sources = append(sources, core.MessageSourceID(m.ID))
					summary, err = t.summarizeStep(ctx, session, m.ID, sources, epoch, budget, func(sources []string, budget int) (string, error) {
						return t.summarizeLargeMessage(ctx, runID, previous, m, sources, epoch, budget)
					})
					if err != nil {
						return nil, err
					}
					cursor = m.ID
					continue pages
				}
				break
			}
			texts = append(texts, line)
			sources = append(sources, core.MessageSourceID(m.ID))
			processed = m.ID
		}
		input := prefix + "\n" + strings.Join(texts, "\n")
		summary, err = t.summarizeStep(ctx, session, processed, sources, epoch, budget, func(sources []string, budget int) (string, error) {
			return t.summarizeInput(ctx, runID, input, sources, epoch, budget)
		})
		if err != nil {
			return nil, err
		}
		cursor = processed
	}
	return summary, nil
}

// summarizeStep saves the thread summary through a message: the model's
// summary within what the files sections leave of budget, then the files
// sections, whose call sources join the summary's sources.
func (t *Threads) summarizeStep(ctx context.Context, session string, through int64, sources []string, epoch int64, budget int, summarize func(sources []string, budget int) (string, error)) (*core.ThreadSummary, error) {
	files, fileSources, tokens, err := t.summaryFiles(ctx, session, through, budget)
	if err != nil {
		return nil, err
	}
	sources = slices.Clone(sources)
	for _, id := range fileSources {
		if !slices.Contains(sources, id) {
			sources = append(sources, id)
		}
	}
	content, err := summarize(sources, budget-tokens)
	if err != nil {
		return nil, err
	}
	summary := &core.ThreadSummary{SessionID: session, ThroughMessageID: through, Content: content + files, SourceIDs: sources, Epoch: epoch, UpdatedAt: t.cfg.Clock()}
	if err := t.cfg.Store.SaveThreadSummary(ctx, *summary); err != nil {
		return nil, err
	}
	return summary, nil
}

// summaryFiles renders the files sections of a thread summary through a
// message, with their token count, from the files and send_file calls of the
// summarized runs that succeeded with a JSON object, and lists those calls'
// sources. The sections take at most a quarter of budget; past it the least
// recently touched files are left out first.
func (t *Threads) summaryFiles(ctx context.Context, session string, through int64, budget int) (string, []string, int, error) {
	calls, err := t.cfg.Store.ThreadToolCalls(ctx, session, through, fileTools)
	if err != nil {
		return "", nil, 0, err
	}
	var touches FileTouches
	var sources []string
	for _, call := range calls {
		touch, ok := TouchedFile(call.Name, call.Arguments)
		if !ok || !call.ObjectResult {
			continue
		}
		touches = touches.Touch(touch)
		sources = append(sources, call.SourceID)
	}
	for omitted := 0; omitted <= len(touches); omitted++ {
		text := "\n\n" + touches.sections(omitted)
		n, err := t.cfg.Count(ctx, text)
		if err != nil {
			return "", nil, 0, err
		}
		if n <= budget/4 {
			return text, sources, n, nil
		}
	}
	return "", nil, 0, fmt.Errorf("thread summary files sections exceed %d tokens", budget/4)
}

// summarizeLargeMessage summarizes a message too large for one call in
// fragments, each updating the summary of the ones before it.
func (t *Threads) summarizeLargeMessage(ctx context.Context, runID, previous string, m core.SessionMessageRecord, sources []string, epoch int64, budget int) (string, error) {
	instruction := threadSummaryInstruction(budget - 64)
	runes := []rune(m.Content)
	for offset := 0; offset < len(runes); {
		header := fmt.Sprintf("%s\nsource=message:%d speaker=%s fragment_at=%d\n", previousSummary(previous), m.ID, m.Role, offset)
		overhead, err := t.cfg.Count(ctx, instruction+header)
		if err != nil {
			return "", err
		}
		chunk, next, err := FitPrefix(ctx, t.cfg.Count, runes, offset, BatchTokens-overhead-128)
		if err != nil {
			return "", err
		}
		if previous, err = t.summarizeInput(ctx, runID, header+chunk, sources, epoch, budget); err != nil {
			return "", err
		}
		offset = next
	}
	return previous, nil
}

// previousSummary marks the summary a thread summary call updates.
func previousSummary(content string) string {
	if content == "" {
		return ""
	}
	return "<previous_summary>\n" + content + "\n</previous_summary>"
}

// summarizeInput asks for a thread summary of input that fits budget,
// recording input's sources against runID first, when there is one. A reply that
// misses the summary's sections is asked for again, up to
// threadSummaryAttempts times.
func (t *Threads) summarizeInput(ctx context.Context, runID, input string, sources []string, epoch int64, budget int) (string, error) {
	if runID != "" {
		sum := sha256.Sum256([]byte(input))
		if err := t.cfg.Store.SaveMemorySnapshotRefs(ctx, hex.EncodeToString(sum[:]), runID, sources, nil, epoch); err != nil {
			return "", err
		}
	}
	limit := budget - 64
	instruction := threadSummaryInstruction(limit)
	var content string
	for attempt := 1; content == ""; attempt++ {
		reply, err := t.cfg.Summarize(ctx, instruction, input, limit)
		if err != nil {
			return "", err
		}
		if err = CheckSummary(reply); err == nil {
			content = reply
		} else if attempt == threadSummaryAttempts {
			return "", fmt.Errorf("thread summary: %w", err)
		}
	}
	n, err := t.cfg.Count(ctx, content)
	if err != nil {
		return "", err
	}
	if n+64 > budget {
		return "", fmt.Errorf("thread summary exceeds %d-token budget", budget)
	}
	return content, nil
}

// FitPrefix is the longest text of runes from start that count fits within
// budget tokens, ending at a sentence or line end in its second half when one
// is there, and the offset after it.
func FitPrefix(ctx context.Context, count func(context.Context, string) (int, error), runes []rune, start, budget int) (string, int, error) {
	if budget <= 0 {
		return "", start, errors.New("memory batch has no space for source text")
	}
	low, high := start, len(runes)
	for low < high {
		mid := low + (high-low+1)/2
		n, err := count(ctx, string(runes[start:mid]))
		if err != nil {
			return "", start, err
		}
		if n <= budget {
			low = mid
		} else {
			high = mid - 1
		}
	}
	if low == start {
		return "", start, errors.New("source token exceeds memory batch budget")
	}
	if low < len(runes) {
		for pos := low - 1; pos > start+(low-start)/2; pos-- {
			if strings.ContainsRune("。！？\n.!?", runes[pos]) {
				low = pos + 1
				break
			}
		}
	}
	return string(runes[start:low]), low, nil
}
