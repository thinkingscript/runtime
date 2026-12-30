package provider

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
)

func newOpenAITestProvider(t *testing.T, responses ...string) (*OpenAIProvider, *stubServer) {
	t.Helper()
	s := newStubServer(t, responses...)
	return NewOpenAIProvider("test", s.url), s
}

// openAIResponse renders a stream that ends in a terminal event carrying the
// whole response, which is all the provider reads.
func openAIResponse(status, incompleteReason string, output ...string) string {
	incomplete := "null"
	if incompleteReason != "" {
		incomplete = fmt.Sprintf(`{"reason": %q}`, incompleteReason)
	}
	event := "response." + status
	return sse(
		`{"type": "response.created", "sequence_number": 0, "response": {"id": "resp_1", "object": "response", "status": "in_progress", "output": []}}`,
		fmt.Sprintf(`{"type": %q, "sequence_number": 1, "response": {
          "id": "resp_1", "object": "response", "model": "gpt-6.3-astra", "status": %q,
          "incomplete_details": %s, "output": [%s]}}`, event, status, incomplete, strings.Join(output, ",")))
}

const (
	openAIReasoning = `{"type": "reasoning", "id": "rs_1", "summary": [], "encrypted_content": "opaque-blob"}`
	openAICall      = `{"type": "function_call", "id": "fc_1", "call_id": "call_1", "name": "run_script", "arguments": "{\"code\": \"1+1\"}", "status": "completed"}`
	openAIMessage   = `{"type": "message", "id": "msg_1", "role": "assistant", "status": "completed", "content": [{"type": "output_text", "text": "hello", "annotations": []}]}`
)

func TestOpenAIRequest(t *testing.T) {
	p, srv := newOpenAITestProvider(t, openAIResponse("completed", "", openAIMessage))
	resp := chat(t, p, ChatParams{
		Model:     "gpt-6.3-astra",
		System:    "be brief",
		Effort:    "high",
		MaxTokens: 1234,
		Tools: []ToolDefinition{{
			Name:        "run_script",
			Description: "Run JavaScript",
			InputSchema: ToolInputSchema{
				Properties: map[string]any{"code": map[string]any{"type": "string"}},
				Required:   []string{"code"},
			},
		}},
	})

	if resp.StopReason != "end_turn" || len(resp.Content) != 1 || resp.Content[0].Text != "hello" {
		t.Errorf("response = %+v, want end_turn with the text hello", resp)
	}

	body := srv.bodies[0]
	want := map[string]any{
		"model":             "gpt-6.3-astra",
		"instructions":      "be brief",
		"stream":            true,
		"store":             false,
		"max_output_tokens": float64(1234),
	}
	for key, v := range want {
		if body[key] != v {
			t.Errorf("%s = %v, want %v", key, body[key], v)
		}
	}
	if r, _ := body["reasoning"].(map[string]any); r["effort"] != "high" {
		t.Errorf("reasoning = %v, want effort high", body["reasoning"])
	}
	if inc, _ := body["include"].([]any); len(inc) != 1 || inc[0] != "reasoning.encrypted_content" {
		t.Errorf("include = %v, want reasoning.encrypted_content", body["include"])
	}

	tool := body["tools"].([]any)[0].(map[string]any)
	if tool["type"] != "function" || tool["name"] != "run_script" {
		t.Errorf("tool = %v, want the run_script function", tool)
	}
	schema := tool["parameters"].(map[string]any)
	if schema["type"] != "object" || schema["properties"].(map[string]any)["code"] == nil {
		t.Errorf("tool parameters = %v, want an object schema with code", schema)
	}

	input := body["input"].([]any)[0].(map[string]any)
	if input["role"] != "user" || input["content"] != "hi" {
		t.Errorf("input[0] = %v, want the user message", input)
	}
}

func TestOpenAIReturnsToolCalls(t *testing.T) {
	p, _ := newOpenAITestProvider(t, openAIResponse("completed", "", openAIReasoning, openAICall))
	resp := chat(t, p, ChatParams{Model: "gpt-6.3-astra"})

	if resp.StopReason != "tool_use" {
		t.Errorf("StopReason = %q, want tool_use", resp.StopReason)
	}
	if len(resp.Content) != 1 {
		t.Fatalf("Content = %+v, want one tool call", resp.Content)
	}
	call := resp.Content[0]
	if call.Type != "tool_use" || call.ToolUseID != "call_1" || call.ToolName != "run_script" {
		t.Errorf("call = %+v, want run_script with call_1", call)
	}
	var input map[string]string
	if err := json.Unmarshal(call.Input, &input); err != nil || input["code"] != "1+1" {
		t.Errorf("tool input = %s (err %v), want code 1+1", call.Input, err)
	}
}

// Requests are stateless, so the reasoning item has to go back with the call
// it led to, followed by the tool output.
func TestOpenAIReplaysTurnVerbatim(t *testing.T) {
	p, srv := newOpenAITestProvider(t,
		openAIResponse("completed", "", openAIReasoning, openAICall),
		openAIResponse("completed", "", openAIMessage))

	first := NewUserMessage(NewTextBlock("hi"))
	resp := chat(t, p, ChatParams{Model: "gpt-6.3-astra", Messages: []Message{first}})
	chat(t, p, ChatParams{Model: "gpt-6.3-astra", Messages: []Message{
		first,
		resp.AssistantMessage(),
		NewUserMessage(NewToolResultBlock("call_1", "2", false), NewToolResultBlock("call_2", "boom", true)),
	}})

	input := srv.bodies[1]["input"].([]any)
	if len(input) != 5 {
		t.Fatalf("sent %d input items, want 5: %v", len(input), input)
	}
	item := func(i int) map[string]any { return input[i].(map[string]any) }
	if item(1)["type"] != "reasoning" || item(1)["encrypted_content"] != "opaque-blob" {
		t.Errorf("input[1] = %v, want the reasoning item unchanged", item(1))
	}
	if item(2)["type"] != "function_call" || item(2)["call_id"] != "call_1" {
		t.Errorf("input[2] = %v, want the function call unchanged", item(2))
	}
	if item(3)["type"] != "function_call_output" || item(3)["call_id"] != "call_1" || item(3)["output"] != "2" {
		t.Errorf("input[3] = %v, want the output for call_1", item(3))
	}
	if out, _ := item(4)["output"].(string); !strings.HasPrefix(out, "Error:") {
		t.Errorf("input[4] output = %q, want a failed call marked as an error", out)
	}
}

// Another provider's turn has no native form here; it is rebuilt from blocks.
func TestOpenAIRebuildsForeignHistory(t *testing.T) {
	p, srv := newOpenAITestProvider(t, openAIResponse("completed", "", openAIMessage))
	chat(t, p, ChatParams{Model: "gpt-6.3-astra", Messages: []Message{
		NewUserMessage(NewTextBlock("hi")),
		NewAssistantMessage(NewTextBlock("on it"), NewToolUseBlock("call_9", "run_script", json.RawMessage(`{"code":"1"}`))),
		NewUserMessage(NewToolResultBlock("call_9", "1", false)),
	}})

	input := srv.bodies[0]["input"].([]any)
	var types []string
	for _, it := range input {
		m := it.(map[string]any)
		kind, _ := m["type"].(string)
		if kind == "" || kind == "message" {
			kind = "message:" + m["role"].(string)
		}
		types = append(types, kind)
	}
	want := "message:user message:assistant function_call function_call_output"
	if got := strings.Join(types, " "); got != want {
		t.Errorf("input items = %q, want %q", got, want)
	}
}

func TestOpenAICutOffTurnDoesNotRunTools(t *testing.T) {
	p, _ := newOpenAITestProvider(t, openAIResponse("incomplete", "max_output_tokens", openAICall))
	resp := chat(t, p, ChatParams{Model: "gpt-6.3-astra"})
	if resp.StopReason != "max_tokens" {
		t.Errorf("StopReason = %q, want max_tokens", resp.StopReason)
	}
}

func TestOpenAISurfacesRefusal(t *testing.T) {
	refusal := `{"type": "message", "id": "msg_1", "role": "assistant", "status": "completed", "content": [{"type": "refusal", "refusal": "I can't help with that"}]}`
	p, _ := newOpenAITestProvider(t, openAIResponse("completed", "", refusal))
	_, err := p.Chat(context.Background(), ChatParams{
		Model:    "gpt-6.3-astra",
		Messages: []Message{NewUserMessage(NewTextBlock("hi"))},
	})
	if err == nil || !strings.Contains(err.Error(), "can't help") {
		t.Errorf("error = %v, want the refusal text", err)
	}
}

func TestOpenAISurfacesFailure(t *testing.T) {
	failed := sse(`{"type": "response.failed", "sequence_number": 1, "response": {
      "id": "resp_1", "object": "response", "status": "failed", "output": [],
      "error": {"code": "server_error", "message": "model overloaded"}}}`)
	p, _ := newOpenAITestProvider(t, failed)
	_, err := p.Chat(context.Background(), ChatParams{
		Model:    "gpt-6.3-astra",
		Messages: []Message{NewUserMessage(NewTextBlock("hi"))},
	})
	if err == nil || !strings.Contains(err.Error(), "model overloaded") {
		t.Errorf("error = %v, want the failure message", err)
	}
}

// On a ChatGPT plan the tools travel inside a namespace and there is no output
// cap, because that route rejects both otherwise.
func TestChatGPTPlanRequest(t *testing.T) {
	srv := newStubServer(t, openAIResponse("completed", "", openAICall))
	p := NewOpenAIProvider("plan-token", srv.url)
	p.plan = true
	resp := chat(t, p, ChatParams{
		Model:     "gpt-6.3-astra",
		System:    "be brief",
		MaxTokens: 1234,
		Tools: []ToolDefinition{{
			Name:        "run_script",
			Description: "Run JavaScript",
			InputSchema: ToolInputSchema{Properties: map[string]any{"code": map[string]any{"type": "string"}}},
		}},
	})

	body := srv.bodies[0]
	if _, sent := body["max_output_tokens"]; sent {
		t.Error("max_output_tokens was sent on the plan route")
	}
	if body["store"] != false || body["stream"] != true || body["instructions"] != "be brief" {
		t.Errorf("store/stream/instructions = %v/%v/%v", body["store"], body["stream"], body["instructions"])
	}
	tools, _ := body["tools"].([]any)
	if len(tools) != 1 {
		t.Fatalf("tools = %v, want one namespace", body["tools"])
	}
	ns, _ := tools[0].(map[string]any)
	inner, _ := ns["tools"].([]any)
	if ns["type"] != "namespace" || ns["name"] != "think" || len(inner) != 1 {
		t.Fatalf("tools[0] = %v, want the think namespace holding one tool", ns)
	}
	if fn, _ := inner[0].(map[string]any); fn["type"] != "function" || fn["name"] != "run_script" {
		t.Errorf("namespaced tool = %v, want the run_script function", inner[0])
	}
	if got := srv.headers[0].Get("Authorization"); got != "Bearer plan-token" {
		t.Errorf("Authorization = %q", got)
	}
	if resp.StopReason != "tool_use" || resp.Content[0].ToolName != "run_script" {
		t.Errorf("response = %+v, want a run_script call", resp)
	}
}
