package provider

import (
	"context"
	"encoding/base64"
	"strings"
	"testing"
)

var (
	pngBytes = []byte{0x89, 'P', 'N', 'G', 0xff, 0x00}
	fileTurn = []Message{NewUserMessage(
		NewFileBlock("shot.png", "image/png", pngBytes),
		NewFileBlock("doc.pdf", "application/pdf", []byte("%PDF-1.7")),
		NewFileBlock("notes.md", "text/plain", []byte("# notes")),
		NewTextBlock("what are these?"),
	)}
)

func TestAnthropicSendsFiles(t *testing.T) {
	p, srv := newTestProvider(t, claudeHello)
	resp := chat(t, p, ChatParams{Model: "claude-opus-5-5", Messages: fileTurn})

	content := srv.bodies[0]["messages"].([]any)[0].(map[string]any)["content"].([]any)
	if len(content) != 4 {
		t.Fatalf("sent %d blocks, want 4", len(content))
	}
	image := content[0].(map[string]any)
	src := image["source"].(map[string]any)
	if image["type"] != "image" || src["media_type"] != "image/png" || src["data"] != base64.StdEncoding.EncodeToString(pngBytes) {
		t.Errorf("image block = %v, want the PNG as base64", image)
	}
	if pdf := content[1].(map[string]any); pdf["type"] != "document" || pdf["source"].(map[string]any)["media_type"] != "application/pdf" {
		t.Errorf("pdf block = %v, want a document", pdf)
	}
	if text := content[2].(map[string]any); text["type"] != "text" || !strings.Contains(text["text"].(string), "notes.md") || !strings.Contains(text["text"].(string), "# notes") {
		t.Errorf("text file block = %v, want the file's name and content", text)
	}
	// claudeHello reports 1 input and 5 output tokens.
	if resp.Usage.InputTokens != 1 || resp.Usage.OutputTokens != 5 || resp.Usage.Total() != 6 {
		t.Errorf("Usage = %+v, want 1 in / 5 out", resp.Usage)
	}
}

func TestOpenAISendsFiles(t *testing.T) {
	withUsage := strings.Replace(openAIResponse("completed", "", openAIMessage),
		`"status":"completed","incomplete_details"`, `"usage":{"input_tokens":40,"output_tokens":2,"total_tokens":42},"status":"completed","incomplete_details"`, 1)
	p, srv := newOpenAITestProvider(t, withUsage)
	resp := chat(t, p, ChatParams{Model: "gpt-6.3-astra", Messages: fileTurn})

	input := srv.bodies[0]["input"].([]any)
	if len(input) != 4 {
		t.Fatalf("sent %d input items, want 4", len(input))
	}
	part := func(i int) map[string]any {
		return input[i].(map[string]any)["content"].([]any)[0].(map[string]any)
	}
	wantURL := "data:image/png;base64," + base64.StdEncoding.EncodeToString(pngBytes)
	if p := part(0); p["type"] != "input_image" || p["image_url"] != wantURL {
		t.Errorf("image part = %v, want an input_image data URL", p)
	}
	if p := part(1); p["type"] != "input_file" || p["filename"] != "doc.pdf" || !strings.HasPrefix(p["file_data"].(string), "data:application/pdf;base64,") {
		t.Errorf("pdf part = %v, want an input_file", p)
	}
	if p := part(2); p["type"] != "input_text" || !strings.Contains(p["text"].(string), "# notes") {
		t.Errorf("text file part = %v, want input_text", p)
	}
	if resp.Usage.Total() != 42 {
		t.Errorf("Usage = %+v, want 42 tokens in total", resp.Usage)
	}
}

func TestProvidersRefuseUnreadableFiles(t *testing.T) {
	zip := []Message{NewUserMessage(NewFileBlock("a.zip", "application/zip", []byte("PK")))}
	a, _ := newTestProvider(t, claudeHello)
	o, _ := newOpenAITestProvider(t, openAIResponse("completed", "", openAIMessage))
	for name, p := range map[string]Provider{"anthropic": a, "openai": o} {
		if _, err := p.Chat(context.Background(), ChatParams{Model: "m", Messages: zip}); err == nil || !strings.Contains(err.Error(), "a.zip") {
			t.Errorf("%s: error = %v, want the file named as unreadable", name, err)
		}
	}
}
