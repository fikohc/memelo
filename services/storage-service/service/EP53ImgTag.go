package service

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"slices"
	"strings"

	"github.com/fikohc/memelo/storage-service/conf"
	"github.com/fikohc/memelo/storage-service/entity"
	"github.com/fikohc/memelo/storage-service/ocr"
	"github.com/fikohc/memelo/storage-service/storage"
)

const ImgTagKey = "ImgTagPipelineStep"

// ImgTagPipelineStep tags an image with the tags of the vocabulary that the
// decision model finds at or above their threshold.
type ImgTagPipelineStep struct {
	BasePipelineStep

	tags   storage.TagStorage
	tagger ocr.LlmTagger
	cfg    *conf.TaggerConfig
	log    *slog.Logger
}

func (s *ImgTagPipelineStep) Do(ctx context.Context, _ MetadataInputContext, pCtx *MetadataPipelineContext) error {
	vocabulary, err := s.tags.List(ctx)
	if err != nil {
		return fmt.Errorf("tagging: list tags: %w", err)
	}
	if len(vocabulary) == 0 {
		s.log.InfoContext(ctx, "tagging skipped: no tags in the vocabulary")
		pCtx.Tags = []string{}
		return nil
	}
	if pCtx.ImageOriginalJpeg == nil {
		return fmt.Errorf("tagging: no image")
	}

	candidates := make([]ocr.TagCandidate, len(vocabulary))
	for i, t := range vocabulary {
		candidates[i] = ocr.TagCandidate{Name: t.Name, Description: t.Description}
	}
	scores, err := s.tagger.TagImage(ctx, pCtx.ImageOriginalJpeg, mimeOf(entity.ImageMetadataType), candidates, tagHint(pCtx.Result))
	if errors.Is(err, ocr.ErrNoTags) {
		s.log.WarnContext(ctx, "tagging gave no tags, saving without tags", "error", err)
		pCtx.Tags = []string{}
		return nil
	}
	if err != nil {
		return err
	}

	threshold, maxTags := s.cfg.ThresholdOrDefault(), s.cfg.MaxTagsOrDefault()
	pCtx.Tags = selectTags(scores, vocabulary, threshold, maxTags)
	s.logScores(ctx, scores, vocabulary, pCtx.Tags, threshold)
	s.log.InfoContext(ctx, "tagged image", "tags", pCtx.Tags, "answered", len(scores),
		"vocabulary", len(vocabulary), "threshold", threshold, "maxTags", maxTags)
	return nil
}

// logScores logs the probability of every answered tag, the most probable
// first, with the threshold it was held to and whether it was selected, then
// the tags the model did not answer.
func (s *ImgTagPipelineStep) logScores(ctx context.Context, scores []ocr.TagScore, vocabulary []entity.Tag, selected []string, threshold float64) {
	byName := make(map[string]entity.Tag, len(vocabulary))
	for _, t := range vocabulary {
		byName[entity.NormalizeTagName(t.Name)] = t
	}
	isSelected := make(map[string]bool, len(selected))
	for _, t := range selected {
		isSelected[t] = true
	}
	sorted := slices.Clone(scores)
	slices.SortStableFunc(sorted, func(a, b ocr.TagScore) int { return cmp.Compare(b.Probability, a.Probability) })

	answered := make(map[string]bool, len(scores))
	for _, sc := range sorted {
		name := entity.NormalizeTagName(sc.Name)
		answered[name] = true
		s.log.InfoContext(ctx, "tag probability", "tag", name,
			"probability", math.Round(sc.Probability*1000)/1000,
			"threshold", tagThreshold(byName[name], threshold),
			"selected", isSelected[name])
	}
	var missing []string
	for _, t := range vocabulary {
		if name := entity.NormalizeTagName(t.Name); !answered[name] {
			missing = append(missing, name)
		}
	}
	if len(missing) > 0 {
		s.log.InfoContext(ctx, "tags not answered", "tags", missing)
	}
}

// tagThreshold is the tag's own threshold, or def.
func tagThreshold(tag entity.Tag, def float64) float64 {
	if tag.Threshold != nil {
		return *tag.Threshold
	}
	return def
}

// tagHint is what the extraction found about the image, as context for the
// decision model.
func tagHint(r *entity.Result) string {
	if r == nil {
		return ""
	}
	var lines []string
	if c := strings.TrimSpace(r.Caption); c != "" {
		lines = append(lines, "Caption: "+c)
	}
	if t := strings.TrimSpace(r.OnScreenText); t != "" {
		lines = append(lines, "Text on the image: "+t)
	}
	return strings.Join(lines, "\n")
}

// selectTags keeps the scored tags of the vocabulary whose probability is at
// least their threshold (the tag's own, or threshold), the most probable
// first, at most maxTags, each once.
func selectTags(scores []ocr.TagScore, vocabulary []entity.Tag, threshold float64, maxTags int) []string {
	byName := make(map[string]entity.Tag, len(vocabulary))
	for _, t := range vocabulary {
		byName[entity.NormalizeTagName(t.Name)] = t
	}

	best := map[string]float64{}
	for _, sc := range scores {
		name := entity.NormalizeTagName(sc.Name)
		tag, ok := byName[name]
		if !ok {
			continue
		}
		if sc.Probability < tagThreshold(tag, threshold) {
			continue
		}
		if p, seen := best[name]; !seen || sc.Probability > p {
			best[name] = sc.Probability
		}
	}

	tags := make([]string, 0, len(best))
	for name := range best {
		tags = append(tags, name)
	}
	slices.SortFunc(tags, func(a, b string) int {
		if c := cmp.Compare(best[b], best[a]); c != 0 {
			return c
		}
		return strings.Compare(a, b)
	})
	if len(tags) > maxTags {
		tags = tags[:maxTags]
	}
	return tags
}

func NewImgTagPipelineStep(tags storage.TagStorage, tagger ocr.LlmTagger, cfg *conf.TaggerConfig) ExtractPipelineStep {
	return &ImgTagPipelineStep{
		BasePipelineStep: BasePipelineStep{
			typ: []entity.MetadataType{entity.ImageMetadataType},
			key: ImgTagKey,
		},
		tags:   tags,
		tagger: tagger,
		cfg:    cfg,
		log:    slog.With("service", ImgTagKey),
	}
}
