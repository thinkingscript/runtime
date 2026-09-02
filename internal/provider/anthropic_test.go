package provider

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/anthropics/anthropic-sdk-go"
	"github.com/anthropics/anthropic-sdk-go/option"
)

// newTestProvider points an AnthropicProvider at a stub server and captures the
// request body it sends.
func newTestProvider(t *testing.T, response string) (*AnthropicProvider, *map[string]any) {
	t.Helper()
	var body map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		if err := json.Unmarshal(raw, &body); err != nil {
			t.Errorf("request body is not JSON: %v", err)
		}
		w.Header().Set("Content-Type", "application/json")
		io.WriteString(w, response)
	}))
	t.Cleanup(srv.Close)

	client := anthropic.NewClient(option.WithAPIKey("test"), option.WithBaseURL(srv.URL))
	return &AnthropicProvider{client: &client}, &body
}

const textResponse = `{
  "id": "msg_1", "type": "message", "role": "assistant", "model": "claude-opus-5",
  "content": [
    {"type": "thinking", "thinking": "hmm", "signature": "sig-abc"},
    {"type": "text", "text": "hello"}
  ],
  "stop_reason": "end_turn",
  "usage": {"input_tokens": 1, "output_tokens": 1}
}`

func TestChatSendsAdaptiveThinking(t *testing.T) {
	p, body := newTestProvider(t, textResponse)

	_, err := p.Chat(context.Background(), ChatParams{
		Model:    "claude-opus-5",
		System:   "be brief",
		Messages: []Message{NewUserMessage(NewTextBlock("hi"))},
	})
	if err != nil {
		t.Fatalf("Chat() error = %v", err)
	}

	thinking, ok := (*body)["thinking"].(map[string]any)
	if !ok {
		t.Fatalf("thinking = %v, want an object", (*body)["thinking"])
	}
	if thinking["type"] != "adaptive" {
		t.Errorf("thinking.type = %v, want adaptive", thinking["type"])
	}
	if _, present := thinking["budget_tokens"]; present {
		t.Error("budget_tokens must not be sent; it is rejected on current models")
	}
	if _, present := (*body)["output_config"]; present {
		t.Error("output_config sent when no effort was configured")
	}
	if got := (*body)["max_tokens"]; got != float64(defaultMaxTokens) {
		t.Errorf("max_tokens = %v, want %d", got, defaultMaxTokens)
	}
}

func TestChatSendsEffort(t *testing.T) {
	p, body := newTestProvider(t, textResponse)

	_, err := p.Chat(context.Background(), ChatParams{
		Model:     "claude-opus-5",
		Messages:  []Message{NewUserMessage(NewTextBlock("hi"))},
		MaxTokens: 8192,
		Effort:    "xhigh",
	})
	if err != nil {
		t.Fatalf("Chat() error = %v", err)
	}

	outputConfig, ok := (*body)["output_config"].(map[string]any)
	if !ok {
		t.Fatalf("output_config = %v, want an object", (*body)["output_config"])
	}
	if outputConfig["effort"] != "xhigh" {
		t.Errorf("output_config.effort = %v, want xhigh", outputConfig["effort"])
	}
	if got := (*body)["max_tokens"]; got != float64(8192) {
		t.Errorf("max_tokens = %v, want 8192", got)
	}
}

func TestChatReturnsThinkingBlocks(t *testing.T) {
	p, _ := newTestProvider(t, textResponse)

	resp, err := p.Chat(context.Background(), ChatParams{
		Model:    "claude-opus-5",
		Messages: []Message{NewUserMessage(NewTextBlock("hi"))},
	})
	if err != nil {
		t.Fatalf("Chat() error = %v", err)
	}
	if len(resp.Content) != 2 {
		t.Fatalf("len(Content) = %d, want 2", len(resp.Content))
	}
	if resp.Content[0].Type != "thinking" || resp.Content[0].Signature != "sig-abc" {
		t.Errorf("Content[0] = %+v, want a thinking block with signature sig-abc", resp.Content[0])
	}
	if resp.Content[1].Type != "text" || resp.Content[1].Text != "hello" {
		t.Errorf("Content[1] = %+v, want text block \"hello\"", resp.Content[1])
	}
}

// Thinking blocks must be replayed to the API unchanged, or a tool-use turn is
// rejected on models with thinking enabled.
func TestChatReplaysThinkingBlocks(t *testing.T) {
	p, body := newTestProvider(t, textResponse)

	_, err := p.Chat(context.Background(), ChatParams{
		Model: "claude-opus-5",
		Messages: []Message{
			NewUserMessage(NewTextBlock("hi")),
			NewAssistantMessage(
				NewThinkingBlock("hmm", "sig-abc"),
				NewRedactedThinkingBlock("encrypted"),
				NewToolUseBlock("tu_1", "run_script", json.RawMessage(`{"code":"1"}`)),
			),
			NewUserMessage(NewToolResultBlock("tu_1", "1", false)),
		},
	})
	if err != nil {
		t.Fatalf("Chat() error = %v", err)
	}

	messages, _ := (*body)["messages"].([]any)
	if len(messages) != 3 {
		t.Fatalf("len(messages) = %d, want 3", len(messages))
	}
	blocks, _ := messages[1].(map[string]any)["content"].([]any)
	if len(blocks) != 3 {
		t.Fatalf("len(assistant blocks) = %d, want 3", len(blocks))
	}

	thinking, _ := blocks[0].(map[string]any)
	if thinking["type"] != "thinking" || thinking["signature"] != "sig-abc" || thinking["thinking"] != "hmm" {
		t.Errorf("assistant block 0 = %v, want the thinking block echoed unchanged", thinking)
	}
	redacted, _ := blocks[1].(map[string]any)
	if redacted["type"] != "redacted_thinking" || redacted["data"] != "encrypted" {
		t.Errorf("assistant block 1 = %v, want the redacted_thinking block echoed unchanged", redacted)
	}
	if toolUse, _ := blocks[2].(map[string]any); toolUse["type"] != "tool_use" {
		t.Errorf("assistant block 2 = %v, want tool_use", toolUse)
	}
}

func TestChatSurfacesRefusal(t *testing.T) {
	const refusal = `{
      "id": "msg_1", "type": "message", "role": "assistant", "model": "claude-opus-5",
      "content": [],
      "stop_reason": "refusal",
      "stop_details": {"type": "refusal", "category": "cyber", "explanation": "declined"},
      "usage": {"input_tokens": 1, "output_tokens": 0}
    }`
	p, _ := newTestProvider(t, refusal)

	_, err := p.Chat(context.Background(), ChatParams{
		Model:    "claude-opus-5",
		Messages: []Message{NewUserMessage(NewTextBlock("hi"))},
	})
	if err == nil {
		t.Fatal("Chat() error = nil, want a refusal error")
	}
	if !strings.Contains(err.Error(), "cyber") || !strings.Contains(err.Error(), "declined") {
		t.Errorf("error = %q, want it to mention the refusal category and explanation", err)
	}
}
