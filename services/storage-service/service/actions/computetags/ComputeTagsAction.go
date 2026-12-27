// Package computetags is the "compute-tags" action: it tags stored images
// with the current tag vocabulary, one recompute_item (ComputeTags only) per
// image. To remove the action, delete this package and its line in
// app.Module.
package computetags

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/fikohc/memelo/storage-service/entity"
	"github.com/fikohc/memelo/storage-service/ocr"
	"github.com/fikohc/memelo/storage-service/service/action"
	"github.com/fikohc/memelo/storage-service/storage"
	"github.com/google/uuid"
	"go.uber.org/fx"
)

const Name = "compute-tags"

// Params are the action's HTTP body; all fields are optional.
type Params struct {
	// AccountId tags the images of one account only.
	AccountId *uuid.UUID `json:"account_id,omitempty"`
	// OnlyUntagged tags only images without tags (also those tagged before
	// with no match).
	OnlyUntagged bool `json:"only_untagged,omitempty"`
}

type computeTags struct {
	metadata storage.MetadataStorageService
	tagger   ocr.LlmTagger
}

func (a *computeTags) Name() string { return Name }

func (a *computeTags) Params(_ context.Context, body json.RawMessage) (json.RawMessage, error) {
	if !a.tagger.Enabled() {
		return nil, fmt.Errorf("%w: tagging is not configured", action.ErrBadParams)
	}
	var p Params
	if err := json.Unmarshal(body, &p); err != nil {
		return nil, fmt.Errorf("%w: %w", action.ErrBadParams, err)
	}
	return json.Marshal(p)
}

func (a *computeTags) Next(ctx context.Context, raw json.RawMessage, cursor string, limit int) ([]action.Child, string, error) {
	var p Params
	if err := json.Unmarshal(raw, &p); err != nil {
		return nil, "", fmt.Errorf("compute-tags: params: %w", err)
	}
	// The action's cursor is the storage cursor. A cursor stored before it was
	// a string is a JSON list holding the last id.
	after := entity.Cursor(cursor)
	if strings.HasPrefix(cursor, "[") {
		var old []string
		if err := json.Unmarshal([]byte(cursor), &old); err != nil {
			return nil, "", fmt.Errorf("compute-tags: cursor %q: %w", cursor, err)
		}
		if len(old) != 1 {
			return nil, "", fmt.Errorf("compute-tags: cursor %q: want one id", cursor)
		}
		after = entity.Cursor(old[0])
	}

	image := entity.ImageMetadataType
	memes, last, err := a.metadata.List(ctx, entity.ListFilter{Type: &image, AccountId: p.AccountId, Untagged: p.OnlyUntagged}, after, limit)
	if err != nil {
		return nil, "", err
	}

	children := make([]action.Child, 0, len(memes))
	for _, m := range memes {
		target := m.ImageId
		children = append(children, action.Child{
			Key: target.String(),
			Job: entity.Job{
				Type:      entity.JobTypeRecomputeItem,
				MediaType: entity.ImageMetadataType,
				AccountId: m.AccountId,
				Params: entity.JobParams{Recompute: &entity.RecomputeParams{
					RecomputeJobOptions: entity.RecomputeJobOptions{ComputeTags: true},
					TargetImageId:       &target,
				}},
			},
		})
	}
	if len(memes) < limit || last == "" {
		return children, "", nil
	}
	return children, string(last), nil
}

func New(metadata storage.MetadataStorageService, tagger ocr.LlmTagger) action.Action {
	return &computeTags{metadata: metadata, tagger: tagger}
}

// Module registers the action.
func Module() fx.Option { return action.Provide(New) }
