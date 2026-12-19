package runtime

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"sync"

	"github.com/cloudwego/eino/adk"
	"github.com/cloudwego/eino/schema"
	"github.com/localit-io/tiktoken-go"
	tiktokenloader "github.com/pkoukk/tiktoken-go-loader"
	"github.com/ycvk/acorn/core"
)

// TokenCounter counts tokens for text and messages.
type TokenCounter interface {
	CountText(context.Context, string) (int, error)
	CountMessages(context.Context, []adk.AgenticMessage, []*schema.ToolInfo) (int, error)
}

// tiktokenCounter is the production TokenCounter backed by tiktoken-go.
type tiktokenCounter struct {
	encoder *tiktoken.Tiktoken
	mu      sync.Mutex
	// counted holds the tokens of each message and tool CountMessages has
	// counted, by the hash of its payload: a run's middlewares count the
	// same history and tools at every model call.
	counted map[[sha256.Size]byte]int
}

// o200kBase is the process's one o200k_base encoder. Building it sorts the
// whole vocabulary; once built it is only read, so the counters share it
// across goroutines.
var o200kBase = sync.OnceValues(func() (*tiktoken.Tiktoken, error) {
	tiktoken.SetBpeLoader(tiktokenloader.NewOfflineLoader())
	encoding := "o200k_base"
	encoder, err := tiktoken.GetEncoding(encoding)
	if err != nil {
		return nil, fmt.Errorf("initialize tiktoken encoding %q: %w", encoding, err)
	}
	return encoder, nil
})

// NewTokenCounter creates a tiktoken-backed TokenCounter using o200k_base
// (the encoding used by GPT-4o / o1 and a reasonable approximation for other providers).
func NewTokenCounter() (TokenCounter, error) {
	encoder, err := o200kBase()
	if err != nil {
		return nil, err
	}
	return &tiktokenCounter{encoder: encoder, counted: map[[sha256.Size]byte]int{}}, nil
}

func (c *tiktokenCounter) CountText(_ context.Context, text string) (int, error) {
	return len(c.encoder.Encode(text, nil, nil)), nil
}

func (c *tiktokenCounter) CountMessages(ctx context.Context, messages []adk.AgenticMessage, tools []*schema.ToolInfo) (int, error) {
	total := 0
	for _, msg := range messages {
		normalized, images := normalizeMessage(msg)
		payload, err := json.Marshal(normalized)
		if err != nil {
			return 0, fmt.Errorf("marshal message for token count: %w", err)
		}
		total += c.countPayload(payload) + images*core.ImageInputTokens
	}
	for _, tool := range tools {
		payload, err := json.Marshal(normalizeTool(tool))
		if err != nil {
			return 0, fmt.Errorf("marshal tool for token count: %w", err)
		}
		total += c.countPayload(payload)
	}
	return total, nil
}

func (c *tiktokenCounter) countPayload(payload []byte) int {
	key := sha256.Sum256(payload)
	c.mu.Lock()
	n, ok := c.counted[key]
	c.mu.Unlock()
	if ok {
		return n
	}
	n = len(c.encoder.Encode(string(payload), nil, nil))
	c.mu.Lock()
	c.counted[key] = n
	c.mu.Unlock()
	return n
}

// normalizeMessage keeps what a model reads as text and counts image inputs
// separately; their encoded bytes say nothing about their token cost.
func normalizeMessage(msg adk.AgenticMessage) (*schema.AgenticMessage, int) {
	if msg == nil {
		return &schema.AgenticMessage{}, 0
	}
	blocks := make([]*schema.ContentBlock, 0, len(msg.ContentBlocks))
	images := 0
	for _, block := range msg.ContentBlocks {
		if block != nil && block.Type == schema.ContentBlockTypeUserInputImage {
			images++
			continue
		}
		blocks = append(blocks, block)
	}
	return &schema.AgenticMessage{Role: msg.Role, ContentBlocks: blocks}, images
}

func normalizeTool(tool *schema.ToolInfo) *schema.ToolInfo {
	if tool == nil {
		return &schema.ToolInfo{}
	}
	clone := *tool
	clone.Extra = nil
	return &clone
}
