package provider

import (
	"context"
	"encoding/json"
	"fmt"

	"github.com/anthropics/anthropic-sdk-go"
	"github.com/anthropics/anthropic-sdk-go/option"
)

// defaultMaxTokens is a fallback when nothing configures a limit. Thinking tokens
// count against max_tokens, so this needs headroom.
const defaultMaxTokens = 16000

type AnthropicProvider struct {
	client *anthropic.Client
}

func NewAnthropicProvider(apiKey string) *AnthropicProvider {
	opts := []option.RequestOption{}
	if apiKey != "" {
		opts = append(opts, option.WithAPIKey(apiKey))
	}
	client := anthropic.NewClient(opts...)
	return &AnthropicProvider{client: &client}
}

func (p *AnthropicProvider) Chat(ctx context.Context, params ChatParams) (*ChatResponse, error) {
	messages := make([]anthropic.MessageParam, 0, len(params.Messages))
	for _, msg := range params.Messages {
		blocks := make([]anthropic.ContentBlockParamUnion, 0, len(msg.Content))
		for _, block := range msg.Content {
			switch block.Type {
			case "text":
				blocks = append(blocks, anthropic.NewTextBlock(block.Text))
			case "thinking":
				blocks = append(blocks, anthropic.NewThinkingBlock(block.Signature, block.Thinking))
			case "redacted_thinking":
				blocks = append(blocks, anthropic.NewRedactedThinkingBlock(block.Data))
			case "tool_use":
				var input any
				if err := json.Unmarshal(block.Input, &input); err != nil {
					input = map[string]any{}
				}
				blocks = append(blocks, anthropic.NewToolUseBlock(block.ToolUseID, input, block.ToolName))
			case "tool_result":
				blocks = append(blocks, anthropic.NewToolResultBlock(block.ToolUseIDRef, block.Content, block.IsError))
			}
		}
		switch msg.Role {
		case "user":
			messages = append(messages, anthropic.NewUserMessage(blocks...))
		case "assistant":
			messages = append(messages, anthropic.NewAssistantMessage(blocks...))
		}
	}

	tools := make([]anthropic.ToolUnionParam, 0, len(params.Tools))
	for _, t := range params.Tools {
		tool := anthropic.ToolParam{
			Name:        t.Name,
			Description: anthropic.String(t.Description),
			InputSchema: anthropic.ToolInputSchemaParam{
				Properties: t.InputSchema.Properties,
				Required:   t.InputSchema.Required,
			},
		}
		tools = append(tools, anthropic.ToolUnionParam{OfTool: &tool})
	}

	maxTokens := int64(params.MaxTokens)
	if maxTokens == 0 {
		maxTokens = defaultMaxTokens
	}

	// Adaptive thinking: the model decides when and how much to think. This is the
	// only supported thinking mode on Opus 5 and the rest of the 4.6+ family.
	adaptive := anthropic.ThinkingConfigAdaptiveParam{}

	apiParams := anthropic.MessageNewParams{
		Model:     anthropic.Model(params.Model),
		MaxTokens: maxTokens,
		Messages:  messages,
		Tools:     tools,
		Thinking:  anthropic.ThinkingConfigParamUnion{OfAdaptive: &adaptive},
		System: []anthropic.TextBlockParam{
			{Text: params.System},
		},
	}
	if params.Effort != "" {
		apiParams.OutputConfig = anthropic.OutputConfigParam{
			Effort: anthropic.OutputConfigEffort(params.Effort),
		}
	}

	resp, err := p.client.Messages.New(ctx, apiParams)
	if err != nil {
		return nil, fmt.Errorf("anthropic API error: %w", err)
	}

	// Refusals come back as a successful response with no usable content.
	if resp.StopReason == anthropic.StopReasonRefusal {
		if detail := resp.StopDetails.Explanation; detail != "" {
			return nil, fmt.Errorf("model declined the request (%s): %s", resp.StopDetails.Category, detail)
		}
		return nil, fmt.Errorf("model declined the request (%s)", resp.StopDetails.Category)
	}

	result := &ChatResponse{
		StopReason: string(resp.StopReason),
	}

	for _, block := range resp.Content {
		switch block.Type {
		case "text":
			tb := block.AsText()
			result.Content = append(result.Content, NewTextBlock(tb.Text))
		case "thinking":
			tb := block.AsThinking()
			result.Content = append(result.Content, NewThinkingBlock(tb.Thinking, tb.Signature))
		case "redacted_thinking":
			tb := block.AsRedactedThinking()
			result.Content = append(result.Content, NewRedactedThinkingBlock(tb.Data))
		case "tool_use":
			tb := block.AsToolUse()
			result.Content = append(result.Content, NewToolUseBlock(tb.ID, tb.Name, json.RawMessage(tb.Input)))
		}
	}

	return result, nil
}
