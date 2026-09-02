package provider

import (
	"context"
	"encoding/json"
)

// Provider is the interface that all LLM providers must implement.
type Provider interface {
	Chat(ctx context.Context, params ChatParams) (*ChatResponse, error)
}

type ChatParams struct {
	Model     string
	System    string
	Messages  []Message
	Tools     []ToolDefinition
	MaxTokens int
	// Effort controls how much thinking and how many tokens the model spends:
	// "low", "medium", "high", "xhigh", or "max". Empty means the provider default.
	Effort string
}

type Message struct {
	Role    string         // "user" or "assistant"
	Content []ContentBlock // For multi-block messages (text + tool_use + tool_result)
}

type ContentBlock struct {
	Type string // "text", "thinking", "redacted_thinking", "tool_use", "tool_result"

	// For text blocks
	Text string

	// For thinking blocks. Signature is opaque and must be echoed back unchanged.
	Thinking  string
	Signature string

	// For redacted_thinking blocks. Opaque, echoed back unchanged.
	Data string

	// For tool_use blocks
	ToolUseID string
	ToolName  string
	Input     json.RawMessage

	// For tool_result blocks
	ToolUseIDRef string
	Content      string
	IsError      bool
}

type ChatResponse struct {
	Content    []ContentBlock
	StopReason string // "end_turn", "tool_use", "max_tokens", "refusal", ...
}

type ToolDefinition struct {
	Name        string
	Description string
	InputSchema ToolInputSchema
}

type ToolInputSchema struct {
	Type       string         `json:"type"`
	Properties map[string]any `json:"properties"`
	Required   []string       `json:"required,omitempty"`
}

// Helper constructors

func NewTextBlock(text string) ContentBlock {
	return ContentBlock{Type: "text", Text: text}
}

// NewThinkingBlock builds a thinking block. Thinking blocks must be replayed to
// the API unchanged when continuing a tool-use conversation.
func NewThinkingBlock(thinking, signature string) ContentBlock {
	return ContentBlock{Type: "thinking", Thinking: thinking, Signature: signature}
}

func NewRedactedThinkingBlock(data string) ContentBlock {
	return ContentBlock{Type: "redacted_thinking", Data: data}
}

func NewToolUseBlock(id, name string, input json.RawMessage) ContentBlock {
	return ContentBlock{Type: "tool_use", ToolUseID: id, ToolName: name, Input: input}
}

func NewToolResultBlock(toolUseID, content string, isError bool) ContentBlock {
	return ContentBlock{Type: "tool_result", ToolUseIDRef: toolUseID, Content: content, IsError: isError}
}

func NewUserMessage(blocks ...ContentBlock) Message {
	return Message{Role: "user", Content: blocks}
}

func NewAssistantMessage(blocks ...ContentBlock) Message {
	return Message{Role: "assistant", Content: blocks}
}
