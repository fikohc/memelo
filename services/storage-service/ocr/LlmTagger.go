package ocr

import (
	"context"
	"errors"

	"github.com/fikohc/memelo/common/temp"
)

// ErrNoTags is returned by a tagger when retrying can't help (a request the
// provider rejects, content it blocks): the media is saved without tags.
// Any other error is worth retrying.
var ErrNoTags = errors.New("tagging gave no tags")

// TagCandidate is a tag of the vocabulary to decide on.
type TagCandidate struct {
	Name string
	// Description tells the model what the tag means; may be empty.
	Description string
}

// TagScore is the probability the model gives a tag.
type TagScore struct {
	Name        string
	Probability float64
}

// LlmTagger scores tags against media with a decision model.
type LlmTagger interface {
	// Enabled is false when tagging is not configured.
	Enabled() bool
	// TagImage returns a score for each candidate the model answered;
	// candidates it refused or skipped are missing. hint is text known about
	// the image (caption, on-screen text) and may be empty.
	TagImage(ctx context.Context, image temp.Data, mimeType string, candidates []TagCandidate, hint string) ([]TagScore, error)
}

// DisabledTagger is the tagger when tagging is not configured.
type DisabledTagger struct{}

func (DisabledTagger) Enabled() bool { return false }

func (DisabledTagger) TagImage(context.Context, temp.Data, string, []TagCandidate, string) ([]TagScore, error) {
	return nil, nil
}
