package openrouter

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"

	orsdk "github.com/OpenRouterTeam/go-sdk"
	"github.com/OpenRouterTeam/go-sdk/models/components"
	"github.com/fikohc/memelo/storage-service/ocr/decision"
)

// OpenRouterChatDecisionClient answers decision questions with a chat model
// on OpenRouter (see decision.ChatPrompt).
type OpenRouterChatDecisionClient struct {
	client *orsdk.OpenRouter
	model  string
	prompt string
	log    *slog.Logger
}

// NewOpenRouterChatDecisionClient: baseUrl may be empty for OpenRouter's;
// prompt may be empty for decision.DefaultChatPrompt.
func NewOpenRouterChatDecisionClient(httpClient *http.Client, baseUrl, apiKey, model, prompt string) *OpenRouterChatDecisionClient {
	opts := []orsdk.SDKOption{orsdk.WithSecurity(apiKey), orsdk.WithClient(httpClient)}
	if baseUrl != "" {
		opts = append(opts, orsdk.WithServerURL(baseUrl))
	}
	if prompt == "" {
		prompt = decision.DefaultChatPrompt
	}
	return &OpenRouterChatDecisionClient{
		client: orsdk.New(opts...),
		model:  model,
		prompt: prompt,
		log:    slog.With("service", "OpenRouterChatDecisionClient"),
	}
}

func (c *OpenRouterChatDecisionClient) tool() components.ChatFunctionTool {
	desc := decision.ChatToolDescription
	return components.CreateChatFunctionToolChatFunctionToolFunction(components.ChatFunctionToolFunction{
		Type: components.ChatFunctionToolTypeFunction,
		Function: components.ChatFunctionToolFunctionFunction{
			Name:        decision.ChatToolName,
			Description: &desc,
			Parameters: map[string]any{
				"type": "object",
				"properties": map[string]any{
					decision.ChatAnswersProp: map[string]any{
						"type": "array",
						"items": map[string]any{
							"type": "object",
							"properties": map[string]any{
								decision.ChatKeyProp:         map[string]any{"type": "string"},
								decision.ChatProbabilityProp: map[string]any{"type": "number", "minimum": 0, "maximum": 1},
							},
							"required": []string{decision.ChatKeyProp, decision.ChatProbabilityProp},
						},
					},
				},
				"required": []string{decision.ChatAnswersProp},
			},
		},
	})
}

func (c *OpenRouterChatDecisionClient) Decide(ctx context.Context, image decision.Image, hint string, questions []decision.Question) (map[string]decision.Answer, error) {
	content := components.CreateChatUserMessageContentArrayOfChatContentItems([]components.ChatContentItems{
		components.CreateChatContentItemsText(components.ChatContentText{
			Type: components.ChatContentTextTypeText,
			Text: decision.ChatPrompt(c.prompt, hint, questions),
		}),
		components.CreateChatContentItemsImageURL(components.ChatContentImage{
			Type:     components.ChatContentImageTypeImageURL,
			ImageURL: components.ChatContentImageImageURL{URL: "data:" + image.MimeType + ";base64," + image.Base64},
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
