package provider

import (
	"context"
	"encoding/json"
	"strings"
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

	// Native is the provider's own representation of an assistant turn, exactly
	// as it came back from the API. The provider that produced it replays it
	// verbatim, which keeps reasoning state (thinking blocks, encrypted reasoning
	// items) intact across tool calls. Other providers ignore it and fall back
	// to Content.
	Native any
}

type ContentBlock struct {
	Type string // "text", "progress", "file", "tool_use", "tool_result"

	// For file blocks: a file shown to the model. Images and PDFs go in their
	// native form; MediaType says which.
	MediaType string
	FileName  string
	FileData  []byte

	// For text blocks, and for progress blocks: the model's short notes on what
	// it is doing between tool calls. Progress is for display only.
	Text string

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
	Content []ContentBlock
	// StopReason is normalized across providers: "end_turn", "tool_use" or
	// "max_tokens". Tool calls are complete, and safe to run, only on "tool_use".
	StopReason string
	// Native is the provider's own form of this turn; see Message.Native.
	Native any
	// Usage is what this call consumed.
	Usage Usage
}

// Usage counts the tokens of one call. InputTokens includes cached input.
type Usage struct {
	InputTokens  int64
	OutputTokens int64
}

// Total is the number of tokens that count against a budget.
func (u Usage) Total() int64 { return u.InputTokens + u.OutputTokens }

// AssistantMessage turns the response into the message to append to history.
func (r *ChatResponse) AssistantMessage() Message {
	return Message{Role: "assistant", Content: r.Content, Native: r.Native}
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

// NewProgressBlock builds a display-only note from the model about its progress.
func NewProgressBlock(text string) ContentBlock {
	return ContentBlock{Type: "progress", Text: text}
}

// NewFileBlock builds a block that shows a file to the model.
func NewFileBlock(name, mediaType string, data []byte) ContentBlock {
	return ContentBlock{Type: "file", FileName: name, MediaType: mediaType, FileData: data}
}

// FileKind sorts a media type into how a model can take it: "image", "pdf",
// "text", or "" when no model input form exists for it.
func FileKind(mediaType string) string {
	switch {
	case mediaType == "image/png", mediaType == "image/jpeg", mediaType == "image/gif", mediaType == "image/webp":
		return "image"
	case mediaType == "application/pdf":
		return "pdf"
	case strings.HasPrefix(mediaType, "text/"):
		return "text"
	}
	return ""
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

// fileAsText renders a text file as a labelled text block.
func fileAsText(block ContentBlock) string {
	return "File " + block.FileName + ":\n\n" + string(block.FileData)
}
