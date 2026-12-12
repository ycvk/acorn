package acorntest

import (
	"encoding/json"
	"strings"
)

const (
	// ToolCallsFinish ends a streamed reply that calls tools.
	ToolCallsFinish = `{"id":"c1","object":"chat.completion.chunk","created":1,"model":"fake","choices":[{"index":0,"delta":{},"finish_reason":"tool_calls"}]}`
	// StopFinish ends a streamed reply that answers.
	StopFinish = `{"id":"c2","object":"chat.completion.chunk","created":2,"model":"fake","choices":[{"index":0,"delta":{},"finish_reason":"stop"}]}`
)

// Stream is the SSE stream of chunks, closed with [DONE].
func Stream(chunks ...string) string {
	var b strings.Builder
	for _, chunk := range chunks {
		b.WriteString("data: ")
		b.WriteString(chunk)
		b.WriteString("\n\n")
	}
	b.WriteString("data: [DONE]\n\n")
	return b.String()
}

// Answer is a streamed reply that says text and stops.
func Answer(text string) string {
	return Stream(TextChunk(text), StopFinish)
}

// Call is a streamed reply that calls one tool with args.
func Call(callID, name string, args any) string {
	return Stream(ToolCallChunk(callID, name, args), ToolCallsFinish)
}

// TextChunk is a stream chunk that says text.
func TextChunk(text string) string {
	return chunk(map[string]any{"role": "assistant", "content": text})
}

// ToolCallChunk is a stream chunk that calls one tool with args.
func ToolCallChunk(callID, name string, args any) string {
	return chunk(map[string]any{"role": "assistant", "tool_calls": []any{map[string]any{
		"index": 0, "id": callID, "type": "function",
		"function": map[string]any{"name": name, "arguments": mustJSON(args)},
	}}})
}

// Completion is a JSON chat completion with text, for calls that do not
// stream.
func Completion(text string) string {
	return mustJSON(map[string]any{
		"id": "c", "object": "chat.completion", "created": 1, "model": "fake",
		"choices": []any{map[string]any{"index": 0, "message": map[string]any{"role": "assistant", "content": text}, "finish_reason": "stop"}},
		"usage":   map[string]any{"prompt_tokens": 900, "completion_tokens": 100, "total_tokens": 1000},
	})
}

func chunk(delta map[string]any) string {
	return mustJSON(map[string]any{
		"id": "c", "object": "chat.completion.chunk", "created": 1, "model": "fake",
		"choices": []any{map[string]any{"index": 0, "delta": delta, "finish_reason": nil}},
	})
}

func mustJSON(value any) string {
	encoded, err := json.Marshal(value)
	if err != nil {
		panic(err)
	}
	return string(encoded)
}
