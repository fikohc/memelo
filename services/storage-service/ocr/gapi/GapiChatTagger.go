package gapi

import (
	"context"
	"fmt"
	"log/slog"
	"net/http"

	"github.com/fikohc/memelo/common/temp"
	"github.com/fikohc/memelo/storage-service/ocr"
	"github.com/fikohc/memelo/storage-service/ocr/decision"
	"google.golang.org/genai"
)

// GapiChatTagger tags images with a Gemini chat model: the questions in the
// prompt (decision.ChatPrompt), the answers from one forced tool call. The
// image goes by presigned URL, or through the Files API, as the extractor's.
type GapiChatTagger struct {
	decision.Base

	client   *genai.Client
	model    string
	prompt   string
	toolDesc string
	log      *slog.Logger
}

// NewGapiChatTagger: endpoint may be empty for the Gemini API's; prompt
// comes before the questions, toolDesc describes the answer tool.
func NewGapiChatTagger(base decision.Base, httpClient *http.Client, endpoint, apiKey, model, prompt, toolDesc string) (*GapiChatTagger, error) {
	cfg := &genai.ClientConfig{APIKey: apiKey, Backend: genai.BackendGeminiAPI, HTTPClient: httpClient}
	if endpoint != "" {
		cfg.HTTPOptions = genai.HTTPOptions{BaseURL: endpoint}
	}
	client, err := genai.NewClient(context.Background(), cfg)
	if err != nil {
		return nil, fmt.Errorf("gemini client: %w", err)
	}
	return &GapiChatTagger{
		Base:     base,
		client:   client,
		model:    model,
		prompt:   prompt,
		toolDesc: toolDesc,
		log:      slog.With("service", "GapiChatTagger"),
	}, nil
}

func chatDecisionTool(desc string) *genai.Tool {
	zero, one := 0.0, 1.0
	return &genai.Tool{
		FunctionDeclarations: []*genai.FunctionDeclaration{{
			Name:        decision.ChatToolName,
			Description: desc,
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

func (c *GapiChatTagger) TagImage(ctx context.Context, data temp.Data, mimeType string, candidates []ocr.TagCandidate, hint string) ([]ocr.TagScore, error) {
	if len(candidates) == 0 {
		return nil, nil
	}
	image, err := mediaPart(ctx, c.client, data, mimeType, c.log)
	if err != nil {
		return nil, fmt.Errorf("gemini chat: %w", err)
	}
	return c.Score(ctx, candidates, func(ctx context.Context, qs []decision.Question) (map[string]decision.Answer, error) {
		return c.decide(ctx, image, hint, qs)
	})
}

func (c *GapiChatTagger) decide(ctx context.Context, image *genai.Part, hint string, questions []decision.Question) (map[string]decision.Answer, error) {
	contents := []*genai.Content{genai.NewContentFromParts([]*genai.Part{
		{Text: decision.ChatPrompt(c.prompt, hint, questions)},
		image,
	}, genai.RoleUser)}

	resp, err := c.client.Models.GenerateContent(ctx, c.model, contents, &genai.GenerateContentConfig{
		Tools: []*genai.Tool{chatDecisionTool(c.toolDesc)},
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
