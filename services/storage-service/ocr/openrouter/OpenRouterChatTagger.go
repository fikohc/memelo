package openrouter

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"

	orsdk "github.com/OpenRouterTeam/go-sdk"
	"github.com/OpenRouterTeam/go-sdk/models/components"
	"github.com/fikohc/memelo/common/temp"
	"github.com/fikohc/memelo/storage-service/ocr"
	"github.com/fikohc/memelo/storage-service/ocr/decision"
)

// OpenRouterChatTagger tags images with a chat model on OpenRouter: the
// questions in the prompt (decision.ChatPrompt), the answers from one forced
// tool call. The image goes by presigned URL, or as a data URL.
type OpenRouterChatTagger struct {
	decision.Base

	client   *orsdk.OpenRouter
	model    string
	prompt   string
	toolDesc string
	log      *slog.Logger
}

// NewOpenRouterChatTagger: baseUrl may be empty for OpenRouter's; prompt
// comes before the questions, toolDesc describes the answer tool.
func NewOpenRouterChatTagger(base decision.Base, httpClient *http.Client, baseUrl, apiKey, model, prompt, toolDesc string) *OpenRouterChatTagger {
	opts := []orsdk.SDKOption{orsdk.WithSecurity(apiKey), orsdk.WithClient(httpClient)}
	if baseUrl != "" {
		opts = append(opts, orsdk.WithServerURL(baseUrl))
	}
	return &OpenRouterChatTagger{
		Base:     base,
		client:   orsdk.New(opts...),
		model:    model,
		prompt:   prompt,
		toolDesc: toolDesc,
		log:      slog.With("service", "OpenRouterChatTagger"),
	}
}

func (c *OpenRouterChatTagger) tool() components.ChatFunctionTool {
	desc := c.toolDesc
	return components.CreateChatFunctionToolChatFunctionToolFunction(components.ChatFunctionToolFunction{
		Type: components.ChatFunctionToolTypeFunction,
		Function: components.ChatFunctionToolFunctionFunction{
			Name:        decision.ChatToolName,
			Description: &desc,
			Parameters: map[string]any{
				schemaType: schemaObject,
				schemaProperties: map[string]any{
					decision.ChatAnswersProp: map[string]any{
						schemaType: "array",
						"items": map[string]any{
							schemaType: schemaObject,
							schemaProperties: map[string]any{
								decision.ChatKeyProp:         map[string]any{schemaType: "string"},
								decision.ChatProbabilityProp: map[string]any{schemaType: "number", "minimum": 0, "maximum": 1},
							},
							schemaRequired: []string{decision.ChatKeyProp, decision.ChatProbabilityProp},
						},
					},
				},
				schemaRequired: []string{decision.ChatAnswersProp},
			},
		},
	})
}

func (c *OpenRouterChatTagger) TagImage(ctx context.Context, data temp.Data, mimeType string, candidates []ocr.TagCandidate, hint string) ([]ocr.TagScore, error) {
	if len(candidates) == 0 {
		return nil, nil
	}
	media, err := decision.MediaOf(ctx, data, mimeType, decision.PublicHTTPS, c.log)
	if err != nil {
		return nil, err
	}
	return c.Score(ctx, candidates, func(ctx context.Context, qs []decision.Question) (map[string]decision.Answer, error) {
		return c.decide(ctx, media, hint, qs)
	})
}

func (c *OpenRouterChatTagger) decide(ctx context.Context, media decision.Media, hint string, questions []decision.Question) (map[string]decision.Answer, error) {
	content := components.CreateChatUserMessageContentArrayOfChatContentItems([]components.ChatContentItems{
		components.CreateChatContentItemsText(components.ChatContentText{
			Type: components.ChatContentTextTypeText,
			Text: decision.ChatPrompt(c.prompt, hint, questions),
		}),
		components.CreateChatContentItemsImageURL(components.ChatContentImage{
			Type:     components.ChatContentImageTypeImageURL,
			ImageURL: components.ChatContentImageImageURL{URL: media.DataURL()},
		}),
	})
	toolChoice := components.CreateChatToolChoiceChatNamedToolChoice(components.ChatNamedToolChoice{
		Type:     components.ChatNamedToolChoiceTypeFunction,
		Function: components.ChatNamedToolChoiceFunction{Name: decision.ChatToolName},
	})

	resp, err := c.client.Chat.Send(ctx, components.ChatRequest{
		Model:      &c.model,
		Messages:   []components.ChatMessages{components.CreateChatMessagesUser(components.ChatUserMessage{Content: content})},
		Tools:      []components.ChatFunctionTool{c.tool()},
		ToolChoice: &toolChoice,
	})
	if err != nil {
		return nil, fmt.Errorf("openrouter chat: %w", err)
	}
	if resp.ChatResult == nil || len(resp.ChatResult.Choices) == 0 {
		return nil, fmt.Errorf("openrouter chat: no choices")
	}
	toolCalls := resp.ChatResult.Choices[0].Message.ToolCalls
	if len(toolCalls) == 0 {
		return nil, fmt.Errorf("openrouter chat: model did not call %s", decision.ChatToolName)
	}
	var args map[string]any
	if err := json.Unmarshal([]byte(toolCalls[0].Function.Arguments), &args); err != nil {
		return nil, fmt.Errorf("openrouter chat: parse %s arguments: %w", decision.ChatToolName, err)
	}
	answers := decision.ChatAnswers(args, questions)
	c.log.InfoContext(ctx, "chat decisions done", "model", c.model, "questions", len(questions), "answered", len(answers))
	return answers, nil
}
