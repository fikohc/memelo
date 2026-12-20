package openrouter

import (
	"context"
	"fmt"
	"log/slog"
	"net/http"
	"strings"

	"github.com/fikohc/memelo/storage-service/ocr/decision"
)

// The OpenRouter Go SDK in use has no Decisions resource, so the decision
// client calls the REST API (https://openrouter.ai/docs/guides/features/decisions).
const (
	DefaultDecisionBaseUrl = "https://openrouter.ai/api/v1"
	DefaultDecisionModel   = "google/gemini-decision-2"
)

// OpenRouterDecisionClient sends decision requests to OpenRouter.
type OpenRouterDecisionClient struct {
	http      *http.Client
	url       string
	apiKey    string
	model     string
	providers []string
	log       *slog.Logger
}

func NewOpenRouterDecisionClient(httpClient *http.Client, baseUrl, apiKey, model string, providers []string) *OpenRouterDecisionClient {
	if baseUrl == "" {
		baseUrl = DefaultDecisionBaseUrl
	}
	if model == "" {
		model = DefaultDecisionModel
	}
	return &OpenRouterDecisionClient{
		http:      httpClient,
		url:       strings.TrimSuffix(baseUrl, "/") + "/decisions",
		apiKey:    apiKey,
		model:     model,
		providers: providers,
		log:       slog.With("service", "OpenRouterDecisionClient"),
	}
}

type orImageUrl struct {
	Url string `json:"url"`
}

type orImagePart struct {
	Type     string     `json:"type"`
	ImageUrl orImageUrl `json:"image_url"`
}

type orCriteria struct {
	True  string `json:"true"`
	False string `json:"false"`
}

type orQuestion struct {
	Type         string     `json:"type"`
	Instructions string     `json:"instructions"`
	Criteria     orCriteria `json:"criteria"`
}

type orProvider struct {
	Order []string `json:"order"`
}

type orDecisionRequest struct {
	Model string `json:"model"`
	// State is the content to evaluate: the image part, then the hint text.
	State     []any                 `json:"state"`
	Questions map[string]orQuestion `json:"questions"`
	Provider  *orProvider           `json:"provider,omitempty"`
}

type orAnswer struct {
	Type string   `json:"type"`
	Noul *float64 `json:"noul"`
}

type orDecisionResponse struct {
	Answers map[string]orAnswer `json:"answers"`
	Usage   struct {
		InputTokens int     `json:"input_tokens"`
		Cost        float64 `json:"cost"`
	} `json:"usage"`
}

func (c *OpenRouterDecisionClient) Decide(ctx context.Context, image decision.Image, hint string, questions []decision.Question) (map[string]decision.Answer, error) {
	req := orDecisionRequest{
		Model: c.model,
		State: []any{orImagePart{
			Type:     "image_url",
			ImageUrl: orImageUrl{Url: "data:" + image.MimeType + ";base64," + image.Base64},
		}},
		Questions: make(map[string]orQuestion, len(questions)),
	}
	if hint != "" {
		req.State = append(req.State, hint)
	}
	for _, q := range questions {
		req.Questions[q.Key] = orQuestion{
			Type:         "noul",
			Instructions: q.Instructions,
			Criteria:     orCriteria{True: q.TrueDesc, False: q.FalseDesc},
		}
	}
	if len(c.providers) > 0 {
		req.Provider = &orProvider{Order: c.providers}
	}

	var resp orDecisionResponse
	err := decision.PostJSON(ctx, c.http, c.url, map[string]string{"Authorization": "Bearer " + c.apiKey}, req, &resp)
	if err != nil {
		return nil, fmt.Errorf("openrouter: %w", err)
	}
	c.log.InfoContext(ctx, "decisions done", "questions", len(questions),
		"inputTokens", resp.Usage.InputTokens, "cost", resp.Usage.Cost)

	// A refusal, a missing answer or another type is not answered.
	answers := make(map[string]decision.Answer, len(resp.Answers))
	for k, a := range resp.Answers {
		if a.Type == "noul" && a.Noul != nil {
			answers[k] = decision.Answer{Probability: *a.Noul}
		}
	}
	return answers, nil
}
