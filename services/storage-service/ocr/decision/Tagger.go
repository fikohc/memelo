// Package decision tags media with a decision model (Gemini Decision): one
// yes/no question per tag, answered with a calibrated probability. The
// providers' clients only differ in transport and field names; the questions,
// chunking and answer mapping live here.
package decision

import (
	"context"
	"encoding/base64"
	"fmt"
	"log/slog"
	"strings"

	"github.com/fikohc/memelo/common/temp"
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

// Image is the media of a request, base64-encoded.
type Image struct {
	Base64   string
	MimeType string
}

// Client sends one decision request. It returns the answers by question
// key; a question the model refused or skipped has no answer. An error
// wrapping ocr.ErrNoTags means retrying can't help.
type Client interface {
	Decide(ctx context.Context, image Image, hint string, questions []Question) (map[string]Answer, error)
}

// Templates build a tag's question; {name} is replaced by the tag name,
// {description} by its description (the name when it has none).
type Templates struct {
	Question  string
	TrueDesc  string
	FalseDesc string
}

// maxParallelRequests caps the requests of one image sent at once.
const maxParallelRequests = 4

// Tagger is an ocr.LlmTagger over a decision Client.
type Tagger struct {
	client       Client
	templates    Templates
	maxQuestions int
	log          *slog.Logger
}

func NewTagger(client Client, templates Templates, maxQuestions int) *Tagger {
	return &Tagger{
		client:       client,
		templates:    templates,
		maxQuestions: max(maxQuestions, 1),
		log:          slog.With("service", "DecisionTagger"),
	}
}

func (t *Tagger) Enabled() bool { return true }

func (t *Tagger) TagImage(ctx context.Context, data temp.Data, mimeType string, candidates []ocr.TagCandidate, hint string) ([]ocr.TagScore, error) {
	if len(candidates) == 0 {
		return nil, nil
	}
	raw, err := data.ReadAll()
	if err != nil {
		return nil, fmt.Errorf("tagging: read image: %w", err)
	}
	image := Image{Base64: base64.StdEncoding.EncodeToString(raw), MimeType: mimeType}

	questions := t.Questions(candidates)
	chunks := chunk(questions, t.maxQuestions)
	answers := make([]map[string]Answer, len(chunks))
	g, gctx := errgroup.WithContext(ctx)
	g.SetLimit(maxParallelRequests)
	for i, qs := range chunks {
		g.Go(func() error {
			a, err := t.client.Decide(gctx, image, hint, qs)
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
		a, ok := answers[i/t.maxQuestions][q.Key]
		if !ok {
			continue
		}
		scores = append(scores, ocr.TagScore{Name: candidates[i].Name, Probability: a.Probability})
	}
	t.log.InfoContext(ctx, "tagging done", "candidates", len(candidates), "answered", len(scores), "requests", len(chunks))
	return scores, nil
}

// Questions are the questions of the candidates, keyed by their index, so
// tag names never become keys.
func (t *Tagger) Questions(candidates []ocr.TagCandidate) []Question {
	qs := make([]Question, len(candidates))
	for i, c := range candidates {
		desc := c.Description
		if desc == "" {
			desc = c.Name
		}
		r := strings.NewReplacer("{name}", c.Name, "{description}", desc)
		qs[i] = Question{
			Key:          QuestionKey(i),
			Instructions: r.Replace(t.templates.Question),
			TrueDesc:     r.Replace(t.templates.TrueDesc),
			FalseDesc:    r.Replace(t.templates.FalseDesc),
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
