package gapi

import (
	"context"
	"encoding/base64"
	"fmt"
	"log/slog"
	"net/http"

	"github.com/fikohc/memelo/storage-service/ocr"
	"github.com/fikohc/memelo/storage-service/ocr/decision"
	"google.golang.org/genai"
)

// GeminiChatDecisionClient answers decision questions with a Gemini chat
// model (see decision.ChatPrompt).
type GeminiChatDecisionClient struct {
	client *genai.Client
	model  string
	prompt string
	log    *slog.Logger
}

// NewGeminiChatDecisionClient: endpoint may be empty for the Gemini API's;
// prompt may be empty for decision.DefaultChatPrompt.
func NewGeminiChatDecisionClient(httpClient *http.Client, endpoint, apiKey, model, prompt string) (*GeminiChatDecisionClient, error) {
	cfg := &genai.ClientConfig{APIKey: apiKey, Backend: genai.BackendGeminiAPI, HTTPClient: httpClient}
	if endpoint != "" {
		cfg.HTTPOptions = genai.HTTPOptions{BaseURL: endpoint}
	}
	client, err := genai.NewClient(context.Background(), cfg)
	if err != nil {
		return nil, fmt.Errorf("gemini client: %w", err)
	}
	if prompt == "" {
		prompt = decision.DefaultChatPrompt
	}
	return &GeminiChatDecisionClient{
		client: client,
		model:  model,
		prompt: prompt,
		log:    slog.With("service", "GeminiChatDecisionClient"),
	}, nil
}

func chatDecisionTool() *genai.Tool {
	zero, one := 0.0, 1.0
	return &genai.Tool{
		FunctionDeclarations: []*genai.FunctionDeclaration{{
			Name:        decision.ChatToolName,
			Description: decision.ChatToolDescription,
			Parameters: &genai.Schema{
				Type: genai.TypeObject,
				Properties: map[string]*genai.Schema{
					decision.ChatAnswersProp: {
						Type: genai.TypeArray,
						Items: &genai.Schema{
							Type: genai.TypeObject,
							Properties: map[string]*genai.Schema{
								decision.ChatKeyProp:         {Type: genai.TypeString},
								decision.ChatProbabilityProp: {Type: genai.TypeNumber, Minimum: &zero, Maximum: &one},
							},
							Required: []string{decision.ChatKeyProp, decision.ChatProbabilityProp},
						},
					},
				},
				Required: []string{decision.ChatAnswersProp},
			},
		}},
	}
}

func (c *GeminiChatDecisionClient) Decide(ctx context.Context, image decision.Image, hint string, questions []decision.Question) (map[string]decision.Answer, error) {
	raw, err := base64.StdEncoding.DecodeString(image.Base64)
	if err != nil {
		return nil, fmt.Errorf("gemini chat: decode image: %w", err)
	}
	contents := []*genai.Content{genai.NewContentFromParts([]*genai.Part{
		{Text: decision.ChatPrompt(c.prompt, hint, questions)},
		genai.NewPartFromBytes(raw, image.MimeType),
	}, genai.RoleUser)}

	resp, err := c.client.Models.GenerateContent(ctx, c.model, contents, &genai.GenerateContentConfig{
		Tools: []*genai.Tool{chatDecisionTool()},
		ToolConfig: &genai.ToolConfig{
			FunctionCallingConfig: &genai.FunctionCallingConfig{
				Mode:                 genai.FunctionCallingConfigModeAny,
				AllowedFunctionNames: []string{decision.ChatToolName},
			},
		},
	})
	if err != nil {
		return nil, fmt.Errorf("gemini chat: %w", err)
	}
	if fb := resp.PromptFeedback; fb != nil && fb.BlockReason != "" {
		return nil, fmt.Errorf("gemini chat: %w: blocked (%s)", ocr.ErrNoTags, fb.BlockReason)
	}
	for _, cand := range resp.Candidates {
		if cand.Content == nil {
			continue
		}
		for _, part := range cand.Content.Parts {
			if part.FunctionCall != nil && part.FunctionCall.Name == decision.ChatToolName {
				answers := decision.ChatAnswers(part.FunctionCall.Args, questions)
				c.log.InfoContext(ctx, "chat decisions done", "model", c.model, "questions", len(questions), "answered", len(answers))
				return answers, nil
			}
		}
	}
	return nil, fmt.Errorf("gemini chat: model did not call %s", decision.ChatToolName)
}
