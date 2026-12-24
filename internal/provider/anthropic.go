package provider

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/anthropics/anthropic-sdk-go/v2"
	"github.com/anthropics/anthropic-sdk-go/v2/option"
)

// defaultMaxTokens is a fallback when nothing configures a limit. Thinking tokens
// count against max_tokens, and responses stream, so there is room to be generous.
const defaultMaxTokens = 64000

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

// claudeFeatures says which request features a Claude model accepts. Sending a
// feature to a model that predates it is a 400, so each one is opt-in by model.
type claudeFeatures struct {
	// adaptive: adaptive thinking plus the effort setting.
	adaptive bool
	// updates: between-tool-call progress notes (thinking display "updates").
	updates bool
	// fallbacks: a safety-classifier refusal is re-served by another model.
	fallbacks bool
}

func featuresFor(model string) claudeFeatures {
	has := func(prefixes ...string) bool {
		for _, p := range prefixes {
			if strings.HasPrefix(model, p) {
				return true
			}
		}
		return false
	}
	switch {
	case has("claude-opus-5-5", "claude-opus-5-6", "claude-sonnet-5-5", "claude-sonnet-5-6",
		"claude-fable-5-1", "claude-fable-5-2"):
		return claudeFeatures{adaptive: true, updates: true, fallbacks: true}
	case has("claude-mythos-5-1", "claude-mythos-5-2"):
		return claudeFeatures{adaptive: true, updates: true}
	case model == "claude-fable-5":
		return claudeFeatures{adaptive: true, updates: true}
	case model == "claude-opus-5":
		return claudeFeatures{adaptive: true, fallbacks: true}
	case has("claude-3", "claude-haiku-4", "claude-sonnet-4-0", "claude-sonnet-4-5",
		"claude-opus-4-0", "claude-opus-4-1", "claude-opus-4-5",
		"claude-sonnet-4-2", "claude-opus-4-2"): // -4-2025… dated IDs
		return claudeFeatures{}
	default:
		// Everything else current (Haiku 5.5, Sonnet 5, Opus 4.6-4.8) and any
		// newer model this build has not heard of.
		return claudeFeatures{adaptive: true}
	}
}

func (p *AnthropicProvider) Chat(ctx context.Context, params ChatParams) (*ChatResponse, error) {
	messages := make([]anthropic.BetaMessageParam, 0, len(params.Messages))
	for _, msg := range params.Messages {
		// Replay our own earlier turns exactly as the API returned them. Thinking
		// blocks are bound to the conversation and must come back unchanged.
		if native, ok := msg.Native.(anthropic.BetaMessageParam); ok {
			messages = append(messages, native)
			continue
		}
		blocks := make([]anthropic.BetaContentBlockParamUnion, 0, len(msg.Content))
		for _, block := range msg.Content {
			switch block.Type {
			case "text":
				blocks = append(blocks, anthropic.NewBetaTextBlock(block.Text))
			case "file":
				data := base64.StdEncoding.EncodeToString(block.FileData)
				switch FileKind(block.MediaType) {
				case "image":
					blocks = append(blocks, anthropic.NewBetaImageBlock(anthropic.BetaBase64ImageSourceParam{
						Data:      data,
						MediaType: anthropic.BetaBase64ImageSourceMediaType(block.MediaType),
					}))
				case "pdf":
					blocks = append(blocks, anthropic.NewBetaDocumentBlock(anthropic.BetaBase64PDFSourceParam{Data: data}))
				case "text":
					blocks = append(blocks, anthropic.NewBetaTextBlock(fileAsText(block)))
				default:
					return nil, fmt.Errorf("the model can't read %s files (%s)", block.MediaType, block.FileName)
				}
			case "tool_use":
				var input any
				if err := json.Unmarshal(block.Input, &input); err != nil {
					input = map[string]any{}
				}
				blocks = append(blocks, anthropic.NewBetaToolUseBlock(block.ToolUseID, input, block.ToolName))
			case "tool_result":
				blocks = append(blocks, anthropic.NewBetaToolResultBlock(block.ToolUseIDRef, block.Content, block.IsError))
			}
		}
		if msg.Role == "assistant" {
			messages = append(messages, anthropic.BetaMessageParam{
				OfAssistant: &anthropic.BetaAssistantMessageParam{Content: blocks},
			})
		} else {
			messages = append(messages, anthropic.NewBetaUserMessage(blocks...))
		}
	}

	tools := make([]anthropic.BetaToolUnionParam, 0, len(params.Tools))
	for _, t := range params.Tools {
		tool := anthropic.BetaToolParam{
			Name:        t.Name,
			Description: anthropic.String(t.Description),
			InputSchema: anthropic.BetaToolInputSchemaParam{
				Properties: t.InputSchema.Properties,
				Required:   t.InputSchema.Required,
			},
		}
		tools = append(tools, anthropic.BetaToolUnionParam{OfTool: &tool})
	}

	maxTokens := int64(params.MaxTokens)
	if maxTokens == 0 {
		maxTokens = defaultMaxTokens
	}

	apiParams := anthropic.BetaMessageNewParams{
		Model:     anthropic.Model(params.Model),
		MaxTokens: maxTokens,
		Messages:  messages,
		Tools:     tools,
		System: []anthropic.BetaTextBlockParam{
			{Text: params.System},
		},
		// Cache the prefix (tools, system, history so far). Every step of the
		// agent loop resends it, so each step after the first reads it back at a
		// fraction of the input price.
		CacheControl: anthropic.NewBetaCacheControlEphemeralParam(),
	}

	features := featuresFor(params.Model)
	if features.adaptive {
		// Adaptive thinking: the model decides when and how much to think, and
		// effort sets the depth. Current models reject every other thinking mode.
		adaptive := anthropic.BetaThinkingConfigAdaptiveParam{}
		if features.updates {
			adaptive.Display = anthropic.BetaThinkingConfigAdaptiveDisplayUpdates
			apiParams.Betas = append(apiParams.Betas, anthropic.AnthropicBetaThinkingDisplayUpdates2026_08_18)
		}
		apiParams.Thinking = anthropic.BetaThinkingConfigParamUnion{OfAdaptive: &adaptive}
		if params.Effort != "" {
			apiParams.OutputConfig = anthropic.BetaOutputConfigParam{
				Effort: anthropic.BetaOutputConfigEffort(params.Effort),
			}
		}
	}
	if features.fallbacks {
		apiParams.Fallbacks = anthropic.BetaFallbacksParamOfDefault()
		apiParams.Betas = append(apiParams.Betas, anthropic.AnthropicBetaServerSideFallback2026_07_01)
	}

	// Stream so long turns don't run into HTTP timeouts, and build the whole
	// message from the events.
	stream := p.client.Beta.Messages.NewStreaming(ctx, apiParams)
	defer stream.Close()
	resp := anthropic.BetaMessage{}
	for stream.Next() {
		if err := resp.Accumulate(stream.Current()); err != nil {
			return nil, fmt.Errorf("anthropic API error: %w", err)
		}
	}
	if err := stream.Err(); err != nil {
		return nil, fmt.Errorf("anthropic API error: %w", err)
	}

	result := &ChatResponse{
		Native: resp.ToParam(),
		Usage: Usage{
			InputTokens:  resp.Usage.InputTokens + resp.Usage.CacheReadInputTokens + resp.Usage.CacheCreationInputTokens,
			OutputTokens: resp.Usage.OutputTokens,
		},
	}

	switch resp.StopReason {
	case anthropic.BetaStopReasonRefusal:
		// Refusals come back as a successful response with no usable content.
		if detail := resp.StopDetails.Explanation; detail != "" {
			return nil, fmt.Errorf("model declined the request (%s): %s", resp.StopDetails.Category, detail)
		}
		return nil, fmt.Errorf("model declined the request (%s)", resp.StopDetails.Category)
	case anthropic.BetaStopReasonToolUse:
		result.StopReason = "tool_use"
	case anthropic.BetaStopReasonMaxTokens, anthropic.BetaStopReasonModelContextWindowExceeded:
		result.StopReason = "max_tokens"
	case anthropic.BetaStopReasonEndTurn, anthropic.BetaStopReasonStopSequence:
		result.StopReason = "end_turn"
	default:
		return nil, fmt.Errorf("anthropic API stopped unexpectedly (%s)", resp.StopReason)
	}

	for _, block := range resp.Content {
		switch block.Type {
		case "text":
			result.Content = append(result.Content, NewTextBlock(block.AsText().Text))
		case "thinking":
			if note := strings.TrimSpace(block.AsThinking().Thinking); note != "" {
				result.Content = append(result.Content, NewProgressBlock(note))
			}
		case "tool_use":
			tb := block.AsToolUse()
			input, err := json.Marshal(tb.Input)
			if err != nil {
				if result.StopReason != "tool_use" {
					continue // cut off mid-call; the agent reports the cutoff
				}
				return nil, fmt.Errorf("anthropic API error: unreadable tool input: %w", err)
			}
			result.Content = append(result.Content, NewToolUseBlock(tb.ID, tb.Name, input))
		}
	}

	return result, nil
}
