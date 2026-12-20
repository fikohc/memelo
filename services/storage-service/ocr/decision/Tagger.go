// Package decision holds what the taggers share: one yes/no question per
// tag, answered with a probability, asked a decision model (Gemini Decision)
// or a chat model. The taggers (gapi.GapiDecisionTagger, gapi.GapiChatTagger,
// openrouter.OpenRouterDecisionTagger, openrouter.OpenRouterChatTagger) only
// differ in how they send the image and the questions; building the
// questions, chunking them and mapping the answers back live here.
package decision

import (
	"context"
	"fmt"
	"log/slog"
	"strings"

	"github.com/fikohc/memelo/storage-service/ocr"
	"golang.org/x/sync/errgroup"
)

// Question is a yes/no question; Key is unique in a request.
type Question struct {
	Key          string
	Instructions string
	TrueDesc     string
	FalseDesc    string
}

// Answer is the model's answer to a question: the probability of yes.
type Answer struct {
	Probability float64
}

// Decide sends one request: the answers by question key. A question the
// model refused or skipped has no answer. An error wrapping ocr.ErrNoTags
// means retrying can't help.
type Decide func(ctx context.Context, questions []Question) (map[string]Answer, error)

// Templates build a tag's question; {name} is replaced by the tag name,
// {description} by its description (the name when it has none).
type Templates struct {
	Question  string
	TrueDesc  string
	FalseDesc string
}

// maxParallelRequests caps the requests of one image sent at once.
const maxParallelRequests = 4

// Base is the part of a tagger that does not depend on the provider: it
// asks the questions of the candidates through a Decide, at most
// maxQuestions a request.
type Base struct {
	templates    Templates
	maxQuestions int
	log          *slog.Logger
}

func NewBase(templates Templates, maxQuestions int) Base {
	return Base{
		templates:    templates,
		maxQuestions: max(maxQuestions, 1),
		log:          slog.With("service", "Tagger"),
	}
}

// Enabled is true: a tagger is built only with an API key.
func (b Base) Enabled() bool { return true }

// Score asks the candidates' questions, chunked and in parallel, and maps
// the answers back to the candidates; unanswered ones are left out.
func (b Base) Score(ctx context.Context, candidates []ocr.TagCandidate, decide Decide) ([]ocr.TagScore, error) {
	if len(candidates) == 0 {
		return nil, nil
	}
	questions := b.Questions(candidates)
	chunks := chunk(questions, b.maxQuestions)
	answers := make([]map[string]Answer, len(chunks))
	g, gctx := errgroup.WithContext(ctx)
	g.SetLimit(maxParallelRequests)
	for i, qs := range chunks {
		g.Go(func() error {
			a, err := decide(gctx, qs)
			if err != nil {
				return fmt.Errorf("tagging: decide %d tags: %w", len(qs), err)
			}
			answers[i] = a
			return nil
		})
	}
	if err := g.Wait(); err != nil {
		return nil, err
	}

	var scores []ocr.TagScore
	for i, q := range questions {
		a, ok := answers[i/b.maxQuestions][q.Key]
		if !ok {
			continue
		}
		scores = append(scores, ocr.TagScore{Name: candidates[i].Name, Probability: a.Probability})
	}
	b.log.InfoContext(ctx, "tagging done", "candidates", len(candidates), "answered", len(scores), "requests", len(chunks))
	return scores, nil
}

// Questions are the questions of the candidates, keyed by their index, so
// tag names never become keys.
func (b Base) Questions(candidates []ocr.TagCandidate) []Question {
	qs := make([]Question, len(candidates))
	for i, c := range candidates {
		desc := c.Description
		if desc == "" {
			desc = c.Name
		}
		r := strings.NewReplacer("{name}", c.Name, "{description}", desc)
		qs[i] = Question{
			Key:          QuestionKey(i),
			Instructions: r.Replace(b.templates.Question),
			TrueDesc:     r.Replace(b.templates.TrueDesc),
			FalseDesc:    r.Replace(b.templates.FalseDesc),
		}
	}
	return qs
}

// QuestionKey is the key of the i-th candidate's question.
func QuestionKey(i int) string { return fmt.Sprintf("q%04d", i) }

func chunk[T any](items []T, size int) [][]T {
	var chunks [][]T
	for len(items) > size {
		chunks = append(chunks, items[:size])
		items = items[size:]
	}
	return append(chunks, items)
}
