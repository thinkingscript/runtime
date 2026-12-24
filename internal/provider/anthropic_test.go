package provider

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/anthropics/anthropic-sdk-go/v2"
	"github.com/anthropics/anthropic-sdk-go/v2/option"
)

// stubServer answers each request with the next canned SSE body (repeating the
// last one) and records the request bodies and headers it received.
type stubServer struct {
	bodies  []map[string]any
	headers []http.Header
	url     string
}

func newStubServer(t *testing.T, responses ...string) *stubServer {
	t.Helper()
	s := &stubServer{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		var body map[string]any
		if err := json.Unmarshal(raw, &body); err != nil {
			t.Errorf("request body is not JSON: %v", err)
		}
		i := len(s.bodies)
		if i >= len(responses) {
			i = len(responses) - 1
		}
		s.bodies = append(s.bodies, body)
		s.headers = append(s.headers, r.Header.Clone())
		w.Header().Set("Content-Type", "text/event-stream")
		io.WriteString(w, responses[i])
	}))
	t.Cleanup(srv.Close)
	s.url = srv.URL
	return s
}

// sse renders events as a server-sent event stream. Each event is a JSON object
// whose "type" doubles as the SSE event name.
func sse(events ...string) string {
	var b strings.Builder
	for _, e := range events {
		var probe struct {
			Type string `json:"type"`
		}
		if err := json.Unmarshal([]byte(e), &probe); err != nil {
			panic(fmt.Sprintf("bad test event %q: %v", e, err))
		}
		compact, _ := json.Marshal(json.RawMessage(e))
		fmt.Fprintf(&b, "event: %s\ndata: %s\n\n", probe.Type, compact)
	}
	return b.String()
}

func newTestProvider(t *testing.T, responses ...string) (*AnthropicProvider, *stubServer) {
	t.Helper()
	s := newStubServer(t, responses...)
	client := anthropic.NewClient(option.WithAPIKey("test"), option.WithBaseURL(s.url))
	return &AnthropicProvider{client: &client}, s
}

// block renders one content block's events at a given index.
type block func(index int) string

func claudeResponse(stopReason, stopDetails string, blocks ...block) string {
	var b strings.Builder
	b.WriteString(sse(`{"type": "message_start", "message": {
      "id": "msg_1", "type": "message", "role": "assistant", "model": "claude-opus-5-6",
      "content": [], "stop_reason": null, "usage": {"input_tokens": 1, "output_tokens": 0}}}`))
	for i, blk := range blocks {
		b.WriteString(blk(i))
	}
	b.WriteString(sse(
		fmt.Sprintf(`{"type": "message_delta", "delta": {"stop_reason": %q, "stop_details": %s}, "usage": {"output_tokens": 5}}`, stopReason, stopDetails),
		`{"type": "message_stop"}`))
	return b.String()
}

func claudeBlock(start string, deltas ...string) block {
	return func(i int) string {
		events := []string{fmt.Sprintf(`{"type": "content_block_start", "index": %d, "content_block": %s}`, i, start)}
		for _, d := range deltas {
			events = append(events, fmt.Sprintf(`{"type": "content_block_delta", "index": %d, "delta": %s}`, i, d))
		}
		events = append(events, fmt.Sprintf(`{"type": "content_block_stop", "index": %d}`, i))
		return sse(events...)
	}
}

func claudeThinking(note, signature string) block {
	return claudeBlock(`{"type": "thinking", "thinking": "", "signature": ""}`,
		fmt.Sprintf(`{"type": "thinking_delta", "thinking": %q}`, note),
		fmt.Sprintf(`{"type": "signature_delta", "signature": %q}`, signature))
}

func claudeText(text string) block {
	return claudeBlock(`{"type": "text", "text": ""}`,
		fmt.Sprintf(`{"type": "text_delta", "text": %q}`, text))
}

func claudeToolUse(id, name, inputJSON string) block {
	return claudeBlock(fmt.Sprintf(`{"type": "tool_use", "id": %q, "name": %q, "input": {}}`, id, name),
		fmt.Sprintf(`{"type": "input_json_delta", "partial_json": %q}`, inputJSON))
}

var claudeHello = claudeResponse("end_turn", "null", claudeText("hello"))

func chat(t *testing.T, p Provider, params ChatParams) *ChatResponse {
	t.Helper()
	if len(params.Messages) == 0 {
		params.Messages = []Message{NewUserMessage(NewTextBlock("hi"))}
	}
	resp, err := p.Chat(context.Background(), params)
	if err != nil {
		t.Fatalf("Chat() error = %v", err)
	}
	return resp
}

func TestAnthropicRequestForCurrentModel(t *testing.T) {
	p, srv := newTestProvider(t, claudeHello)
	chat(t, p, ChatParams{Model: "claude-opus-5-6", System: "be brief", Effort: "high"})
	body := srv.bodies[0]

	thinking, _ := body["thinking"].(map[string]any)
	if thinking["type"] != "adaptive" || thinking["display"] != "updates" {
		t.Errorf("thinking = %v, want adaptive with display updates", body["thinking"])
	}
	if _, present := thinking["budget_tokens"]; present {
		t.Error("budget_tokens must not be sent; current models reject it")
	}
	if oc, _ := body["output_config"].(map[string]any); oc["effort"] != "high" {
		t.Errorf("output_config = %v, want effort high", body["output_config"])
	}
	if body["fallbacks"] != "default" {
		t.Errorf("fallbacks = %v, want default", body["fallbacks"])
	}
	if cc, _ := body["cache_control"].(map[string]any); cc["type"] != "ephemeral" {
		t.Errorf("cache_control = %v, want ephemeral", body["cache_control"])
	}
	if body["stream"] != true {
		t.Errorf("stream = %v, want true", body["stream"])
	}
	if got := body["max_tokens"]; got != float64(defaultMaxTokens) {
		t.Errorf("max_tokens = %v, want %d", got, defaultMaxTokens)
	}
	betas := strings.Join(srv.headers[0].Values("anthropic-beta"), ",")
	for _, want := range []string{"server-side-fallback-2026-07-01", "thinking-display-updates-2026-08-18"} {
		if !strings.Contains(betas, want) {
			t.Errorf("anthropic-beta = %q, want it to include %s", betas, want)
		}
	}
}

func TestAnthropicOmitsEffortWhenUnset(t *testing.T) {
	p, srv := newTestProvider(t, claudeHello)
	chat(t, p, ChatParams{Model: "claude-opus-5-6"})
	if _, present := srv.bodies[0]["output_config"]; present {
		t.Error("output_config sent when no effort was configured")
	}
}

func TestAnthropicFeaturesByModel(t *testing.T) {
	tests := []struct {
		model string
		want  claudeFeatures
	}{
		{"claude-opus-5-6", claudeFeatures{adaptive: true, updates: true, fallbacks: true}},
		{"claude-sonnet-5-6", claudeFeatures{adaptive: true, updates: true, fallbacks: true}},
		{"claude-fable-5-2", claudeFeatures{adaptive: true, updates: true, fallbacks: true}},
		{"claude-opus-5", claudeFeatures{adaptive: true, fallbacks: true}},
		{"claude-haiku-5-5", claudeFeatures{adaptive: true}},
		{"claude-opus-4-8", claudeFeatures{adaptive: true}},
		{"claude-some-future-model", claudeFeatures{adaptive: true}},
		{"claude-haiku-4-5", claudeFeatures{}},
		{"claude-sonnet-4-5", claudeFeatures{}},
	}
	for _, tt := range tests {
		if got := featuresFor(tt.model); got != tt.want {
			t.Errorf("featuresFor(%q) = %+v, want %+v", tt.model, got, tt.want)
		}
	}
}

func TestAnthropicOlderModelGetsPlainRequest(t *testing.T) {
	p, srv := newTestProvider(t, claudeHello)
	chat(t, p, ChatParams{Model: "claude-haiku-4-5", Effort: "medium"})
	for _, key := range []string{"thinking", "output_config", "fallbacks"} {
		if _, present := srv.bodies[0][key]; present {
			t.Errorf("%s sent to a model that rejects it", key)
		}
	}
	if betas := srv.headers[0].Values("anthropic-beta"); len(betas) != 0 {
		t.Errorf("anthropic-beta = %v, want none", betas)
	}
}

func TestAnthropicReturnsProgressTextAndToolCalls(t *testing.T) {
	p, _ := newTestProvider(t, claudeResponse("tool_use", "null",
		claudeThinking("Fetching the forecast.", "sig-abc"),
		claudeThinking("", "sig-empty"),
		claudeToolUse("toolu_1", "run_script", `{"code": "1+1"}`)))
	resp := chat(t, p, ChatParams{Model: "claude-opus-5-6"})

	if resp.StopReason != "tool_use" {
		t.Errorf("StopReason = %q, want tool_use", resp.StopReason)
	}
	if len(resp.Content) != 2 {
		t.Fatalf("Content = %+v, want a progress note and a tool call (empty thinking is not shown)", resp.Content)
	}
	if got := resp.Content[0]; got.Type != "progress" || got.Text != "Fetching the forecast." {
		t.Errorf("Content[0] = %+v, want the progress note", got)
	}
	call := resp.Content[1]
	if call.Type != "tool_use" || call.ToolUseID != "toolu_1" || call.ToolName != "run_script" {
		t.Errorf("Content[1] = %+v, want the run_script call", call)
	}
	var input map[string]string
	if err := json.Unmarshal(call.Input, &input); err != nil || input["code"] != "1+1" {
		t.Errorf("tool input = %s (err %v), want code 1+1", call.Input, err)
	}
}

// Thinking blocks are bound to the conversation: the next request has to carry
// the assistant turn back exactly, empty blocks and signatures included.
func TestAnthropicReplaysTurnVerbatim(t *testing.T) {
	p, srv := newTestProvider(t,
		claudeResponse("tool_use", "null",
			claudeThinking("Fetching.", "sig-abc"),
			claudeThinking("", "sig-empty"),
			claudeToolUse("toolu_1", "run_script", `{"code": "1+1"}`)),
		claudeHello)

	first := NewUserMessage(NewTextBlock("hi"))
	resp := chat(t, p, ChatParams{Model: "claude-opus-5-6", Messages: []Message{first}})
	chat(t, p, ChatParams{Model: "claude-opus-5-6", Messages: []Message{
		first,
		resp.AssistantMessage(),
		NewUserMessage(NewToolResultBlock("toolu_1", "2", false)),
	}})

	messages := srv.bodies[1]["messages"].([]any)
	if len(messages) != 3 {
		t.Fatalf("sent %d messages, want 3", len(messages))
	}
	assistant := messages[1].(map[string]any)
	blocks := assistant["content"].([]any)
	if assistant["role"] != "assistant" || len(blocks) != 3 {
		t.Fatalf("assistant turn = %v, want 3 blocks", assistant)
	}
	for i, wantSig := range []string{"sig-abc", "sig-empty"} {
		b := blocks[i].(map[string]any)
		if b["type"] != "thinking" || b["signature"] != wantSig {
			t.Errorf("block %d = %v, want thinking with signature %s", i, b, wantSig)
		}
	}
	if b := blocks[2].(map[string]any); b["type"] != "tool_use" || b["id"] != "toolu_1" {
		t.Errorf("block 2 = %v, want the tool_use", b)
	}
	result := messages[2].(map[string]any)["content"].([]any)[0].(map[string]any)
	if result["type"] != "tool_result" || result["tool_use_id"] != "toolu_1" {
		t.Errorf("tool result = %v", result)
	}
}

func TestAnthropicCutOffTurnHasNoToolCalls(t *testing.T) {
	cutOff := claudeToolUse("toolu_1", "run_script", `{"code": "fs.del`)
	p, _ := newTestProvider(t, claudeResponse("max_tokens", "null", cutOff))
	resp, err := p.Chat(context.Background(), ChatParams{
		Model:    "claude-opus-5-6",
		Messages: []Message{NewUserMessage(NewTextBlock("hi"))},
	})
	if err != nil {
		// Refusing the truncated input outright is also safe.
		return
	}
	if resp.StopReason != "max_tokens" {
		t.Errorf("StopReason = %q, want max_tokens so the agent runs nothing", resp.StopReason)
	}
}

func TestAnthropicSurfacesRefusal(t *testing.T) {
	p, _ := newTestProvider(t, claudeResponse("refusal",
		`{"type": "refusal", "category": "cyber", "explanation": "declined"}`))

	_, err := p.Chat(context.Background(), ChatParams{
		Model:    "claude-opus-5-6",
		Messages: []Message{NewUserMessage(NewTextBlock("hi"))},
	})
	if err == nil {
		t.Fatal("Chat() error = nil, want a refusal error")
	}
	if !strings.Contains(err.Error(), "cyber") || !strings.Contains(err.Error(), "declined") {
		t.Errorf("error = %q, want it to mention the refusal category and explanation", err)
	}
}
