package service

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sync"

	"github.com/fikohc/memelo/storage-service/entity"
	"github.com/fikohc/memelo/storage-service/ocr"
)

const VidCalcEmbeddingsKey = "VidCalcEmbeddingsPipelineStep"

type VidCalcEmbeddingsPipelineStep struct {
	BasePipelineStep

	embedder ocr.LlmEmbeddingExtractor
	slogger  *slog.Logger
}

func (s *VidCalcEmbeddingsPipelineStep) Do(ctx context.Context, inputContext MetadataInputContext, pCtx *MetadataPipelineContext) error {
	if len(pCtx.VideoSlices) == 0 {
		return nil
	}
	pCtx.Embedding = []entity.EmbeddingItem{}

	s.slogger.InfoContext(ctx, "VidCalcEmbeddingsPipelineStep: calculating embeddings for video slices", "slices", len(pCtx.VideoSlices))

	// Each slice's embeddings go to its own place, so the list follows the
	// slices' order whatever order the requests finish in.
	wg := sync.WaitGroup{}
	perSlice := make([][]entity.EmbeddingItem, len(pCtx.VideoSlices))
	sliceErrors := make([]error, len(pCtx.VideoSlices))

	for i, slice := range pCtx.VideoSlices {
		wg.Go(func() {
			s.slogger.InfoContext(ctx, "Embedding video slice", "index", i)
			sliceEmbeddings, err := s.embedSlice(ctx, slice)
			if err != nil {
				sliceErrors[i] = fmt.Errorf("cannot get embedding for video slice %d: %w", i, err)
				return
			}
			perSlice[i] = sliceEmbeddings
		})
	}
	wg.Wait()

	if err := errors.Join(sliceErrors...); err != nil {
		return err
	}
	embeddingsList := make([]entity.EmbeddingItem, 0, len(perSlice))
	for _, items := range perSlice {
		embeddingsList = append(embeddingsList, items...)
	}

	s.slogger.InfoContext(ctx, "VidCalcEmbeddingsPipelineStep: done", "total", len(embeddingsList))
	pCtx.Embedding = embeddingsList
	return nil
}

// embedSlice embeds a slice, or its frame for embedders without video input.
// The embeddings get the slice's time range: the embedders don't know it.
func (s *VidCalcEmbeddingsPipelineStep) embedSlice(ctx context.Context, slice VideoSlice) ([]entity.EmbeddingItem, error) {
	var items []entity.EmbeddingItem
	if !s.embedder.EmbedsVideoAsFrames() {
		var err error
		if items, err = s.embedder.GetVideoEmbedding(ctx, slice.Slice); err != nil {
			return nil, err
		}
	} else {
		if slice.Frame == nil {
			return nil, errors.New("slice has no frame to embed")
		}
		item, err := s.embedder.GetImageEmbedding(ctx, slice.Frame)
		if err != nil {
			return nil, err
		}
		item.Type = entity.EmbeddingTypeVideo
		items = []entity.EmbeddingItem{*item}
	}
	for i := range items {
		items[i].TimeStart = slice.SliceStartTime
		items[i].TimeEnd = slice.SliceEndTime
	}
	return items, nil
}

func NewVidCalcEmbeddingsPipelineStep(embedder ocr.LlmEmbeddingExtractor) ExtractPipelineStep {
	return &VidCalcEmbeddingsPipelineStep{
		BasePipelineStep: BasePipelineStep{
			typ: []entity.MetadataType{entity.VideoMetadataType},
			key: VidCalcEmbeddingsKey,
		},
		embedder: embedder,
		slogger:  slog.With("service", "VidCalcEmbeddingsPipelineStep"),
	}
}
