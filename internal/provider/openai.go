package provider

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/openai/openai-go/v4"
	"github.com/openai/openai-go/v4/option"
	"github.com/openai/openai-go/v4/packages/param"
	"github.com/openai/openai-go/v4/responses"
	"github.com/openai/openai-go/v4/shared"
)

// OpenAIProvider talks to the Responses API, on OpenAI or any server that
// speaks it (set a base URL).
type OpenAIProvider struct {
	client *openai.Client
}

func NewOpenAIProvider(apiKey, baseURL string) *OpenAIProvider {
	opts := []option.RequestOption{}
	if apiKey != "" {
		opts = append(opts, option.WithAPIKey(apiKey))
	}
	if baseURL != "" {
		opts = append(opts, option.WithBaseURL(baseURL))
		if strings.HasPrefix(baseURL, "http://") {
			// Local model servers (Ollama, LM Studio) speak plain HTTP. The SDK
			// still refuses to send a key over HTTP to anything but loopback.
			opts = append(opts, option.WithUnsafeAllowHTTP())
		}
	}
	client := openai.NewClient(opts...)
	return &OpenAIProvider{client: &client}
}

// openAINative is an assistant turn as raw Responses output items (reasoning,
// messages, function calls), replayed verbatim on the next request.
type openAINative []json.RawMessage

func (p *OpenAIProvider) Chat(ctx context.Context, params ChatParams) (*ChatResponse, error) {
	var input responses.ResponseInputParam
	for _, msg := range params.Messages {
		if native, ok := msg.Native.(openAINative); ok {
			for _, raw := range native {
				input = append(input, param.Override[responses.ResponseInputItemUnionParam](raw))
			}
			continue
		}
		for _, block := range msg.Content {
			switch block.Type {
			case "file":
				var part responses.ResponseInputContentUnionParam
				dataURL := "data:" + block.MediaType + ";base64," + base64.StdEncoding.EncodeToString(block.FileData)
				switch FileKind(block.MediaType) {
				case "image":
					part.OfInputImage = &responses.ResponseInputImageParam{
						Detail:   responses.ResponseInputImageDetailAuto,
						ImageURL: openai.String(dataURL),
					}
				case "pdf":
					part.OfInputFile = &responses.ResponseInputFileParam{
						FileData: openai.String(dataURL),
						Filename: openai.String(block.FileName),
					}
				case "text":
					part = responses.ResponseInputContentParamOfInputText(fileAsText(block))
				default:
					return nil, fmt.Errorf("the model can't read %s files (%s)", block.MediaType, block.FileName)
				}
				input = append(input, responses.ResponseInputItemParamOfMessage(
					responses.ResponseInputMessageContentListParam{part}, responses.EasyInputMessageRoleUser))
			case "text":
				role := responses.EasyInputMessageRoleUser
				if msg.Role == "assistant" {
					role = responses.EasyInputMessageRoleAssistant
				}
				input = append(input, responses.ResponseInputItemParamOfMessage(block.Text, role))
			case "tool_use":
				input = append(input, responses.ResponseInputItemParamOfFunctionCall(string(block.Input), block.ToolUseID, block.ToolName))
			case "tool_result":
				output := block.Content
				if block.IsError {
					output = "Error: " + output
				}
				input = append(input, responses.ResponseInputItemUnionParam{
					OfFunctionCallOutput: &responses.ResponseInputItemFunctionCallOutputParam{
						CallID: openai.String(block.ToolUseIDRef),
						Output: responses.ResponseInputItemFunctionCallOutputOutputUnionParam{
							OfString: openai.String(output),
						},
					},
				})
			}
		}
	}

	tools := make([]responses.ToolUnionParam, 0, len(params.Tools))
	for _, t := range params.Tools {
		schema := map[string]any{
			"type":       "object",
			"properties": t.InputSchema.Properties,
		}
		if len(t.InputSchema.Required) > 0 {
			schema["required"] = t.InputSchema.Required
		}
		tools = append(tools, responses.ToolUnionParam{
			OfFunction: &responses.FunctionToolParam{
				Name:        t.Name,
				Description: openai.String(t.Description),
				Parameters:  schema,
				Strict:      openai.Bool(false),
			},
		})
	}

	apiParams := responses.ResponseNewParams{
		Model:        shared.ResponsesModel(params.Model),
		Instructions: openai.String(params.System),
		Input:        responses.ResponseNewParamsInputUnion{OfInputItemList: input},
		Tools:        tools,
		// Stateless: nothing is stored server-side. The reasoning items come back
		// encrypted and are replayed with the rest of the turn.
		Store:   openai.Bool(false),
		Include: []responses.ResponseIncludable{responses.ResponseIncludableReasoningEncryptedContent},
	}
	if params.MaxTokens > 0 {
		apiParams.MaxOutputTokens = openai.Int(int64(params.MaxTokens))
	}
	if params.Effort != "" {
		apiParams.Reasoning = shared.ReasoningParam{Effort: shared.ReasoningEffort(params.Effort)}
	}

	// Stream so long turns don't run into HTTP timeouts; the terminal event
	// carries the whole response.
	stream := p.client.Responses.NewStreaming(ctx, apiParams)
	defer stream.Close()
	var resp *responses.Response
	for stream.Next() {
		event := stream.Current()
		switch event.Type {
		case "response.completed", "response.incomplete", "response.failed":
			r := event.Response
			resp = &r
		case "error":
			return nil, fmt.Errorf("openai API error: %s", event.Message)
		}
	}
	if err := stream.Err(); err != nil {
		return nil, fmt.Errorf("openai API error: %w", err)
	}
	if resp == nil {
		return nil, fmt.Errorf("openai API error: stream ended without a response")
	}
	if resp.Status == responses.ResponseStatusFailed {
		return nil, fmt.Errorf("openai API error: %s", resp.Error.Message)
	}

	result := &ChatResponse{
		StopReason: "end_turn",
		Usage:      Usage{InputTokens: resp.Usage.InputTokens, OutputTokens: resp.Usage.OutputTokens},
	}
	native := make(openAINative, 0, len(resp.Output))
	for _, item := range resp.Output {
		native = append(native, json.RawMessage(item.RawJSON()))
		switch item.Type {
		case "message":
			for _, part := range item.AsMessage().Content {
				switch part.Type {
				case "output_text":
					result.Content = append(result.Content, NewTextBlock(part.Text))
				case "refusal":
					return nil, fmt.Errorf("model declined the request: %s", part.Refusal)
				}
			}
		case "function_call":
			call := item.AsFunctionCall()
			result.Content = append(result.Content, NewToolUseBlock(call.CallID, call.Name, json.RawMessage(call.Arguments)))
			result.StopReason = "tool_use"
		}
	}
	result.Native = native

	if resp.Status == responses.ResponseStatusIncomplete {
		reason := resp.IncompleteDetails.Reason
		if strings.Contains(reason, "content_filter") {
			return nil, fmt.Errorf("model declined the request (content filter)")
		}
		// A cut-off turn may hold a half-written tool call; don't run it.
		result.StopReason = "max_tokens"
	}

	return result, nil
}
