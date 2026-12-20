package gapi

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strings"

	"github.com/fikohc/memelo/storage-service/ocr"
	"github.com/fikohc/memelo/storage-service/ocr/decision"
)

// google.golang.org/genai has no Decisions API, so the decision client calls
// the Gemini API's REST endpoint (https://aistudio.google.com/docs/decisions-api).
const (
	DefaultDecisionEndpoint = "https://generativelanguage.googleapis.com"
	// DefaultDecisionModel is a bare model id: a models/ prefix is rejected.
	DefaultDecisionModel = "gemini-decision-2"
)

// GeminiDecisionClient sends decision requests to the Gemini API.
type GeminiDecisionClient struct {
	http       *http.Client
	url        string
	apiKey     string
	model      string
	resolution string
	log        *slog.Logger
}

func NewGeminiDecisionClient(httpClient *http.Client, endpoint, apiKey, model, resolution string) *GeminiDecisionClient {
	if endpoint == "" {
		endpoint = DefaultDecisionEndpoint
	}
	if model == "" {
		model = DefaultDecisionModel
	}
	return &GeminiDecisionClient{
		http:       httpClient,
		url:        strings.TrimSuffix(endpoint, "/") + "/v1beta/decisions",
		apiKey:     apiKey,
		model:      strings.TrimPrefix(model, "models/"),
		resolution: resolution,
		log:        slog.With("service", "GeminiDecisionClient"),
	}
}

type gdInput struct {
	Type       string `json:"type"`
	Text       string `json:"text,omitempty"`
	Data       string `json:"data,omitempty"`
	MimeType   string `json:"mime_type,omitempty"`
	Resolution string `json:"resolution,omitempty"`
}

type gdCriteria struct {
	TrueDescription  string `json:"true_description"`
	FalseDescription string `json:"false_description"`
}

type gdQuestion struct {
	Type         string     `json:"type"`
	Instructions string     `json:"instructions"`
	Criteria     gdCriteria `json:"criteria"`
}

type gdDecisionRequest struct {
	Model     string                `json:"model"`
	Input     []gdInput             `json:"input"`
	Questions map[string]gdQuestion `json:"questions"`
}

type gdAnswer struct {
	Type string   `json:"type"`
	Noul *float64 `json:"noul"`
}

type gdDecisionResponse struct {
	Answers        map[string]gdAnswer `json:"answers"`
	PromptFeedback *struct {
		BlockReason        string `json:"block_reason"`
		BlockReasonMessage string `json:"block_reason_message"`
	} `json:"prompt_feedback"`
	Error *struct {
		Code    int    `json:"code"`
		Message string `json:"message"`
	} `json:"error"`
	Usage struct {
		TotalInputTokens int `json:"total_input_tokens"`
	} `json:"usage"`
}

func (c *GeminiDecisionClient) Decide(ctx context.Context, image decision.Image, hint string, questions []decision.Question) (map[string]decision.Answer, error) {
	req := gdDecisionRequest{
		Model: c.model,
		Input: []gdInput{{
			Type: "image", Data: image.Base64, MimeType: image.MimeType, Resolution: c.resolution,
		}},
		Questions: make(map[string]gdQuestion, len(questions)),
	}
	if hint != "" {
		// Adjacent input blocks are joined without a separator.
		req.Input = append(req.Input, gdInput{Type: "text", Text: "\n" + hint})
	}
	for _, q := range questions {
		req.Questions[q.Key] = gdQuestion{
			Type:         "noul",
			Instructions: q.Instructions,
			Criteria:     gdCriteria{TrueDescription: q.TrueDesc, FalseDescription: q.FalseDesc},
		}
	}

	var resp gdDecisionResponse
	err := decision.PostJSON(ctx, c.http, c.url, map[string]string{"x-goog-api-key": c.apiKey}, req, &resp)
	if err != nil {
		return nil, fmt.Errorf("gemini: %w", err)
	}
	if resp.Error != nil {
		err := fmt.Errorf("gemini: decisions error %d: %s", resp.Error.Code, resp.Error.Message)
		if resp.Error.Code != 0 && decision.Retryable(resp.Error.Code) {
			return nil, err
		}
		return nil, errors.Join(ocr.ErrNoTags, err)
	}
	if len(resp.Answers) == 0 && resp.PromptFeedback != nil && resp.PromptFeedback.BlockReason != "" {
		return nil, fmt.Errorf("gemini: %w: blocked (%s): %s",
			ocr.ErrNoTags, resp.PromptFeedback.BlockReason, resp.PromptFeedback.BlockReasonMessage)
	}
	c.log.InfoContext(ctx, "decisions done", "questions", len(questions), "inputTokens", resp.Usage.TotalInputTokens)

	answers := make(map[string]decision.Answer, len(resp.Answers))
	for k, a := range resp.Answers {
		if a.Type == "noul" && a.Noul != nil {
			answers[k] = decision.Answer{Probability: *a.Noul}
		}
	}
	return answers, nil
}
