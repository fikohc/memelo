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

	wg := sync.WaitGroup{}
	mu := sync.Mutex{}

	errorsList := make([]error, 0)
	embeddingsList := make([]entity.EmbeddingItem, 0)

	for i, slice := range pCtx.VideoSlices {
		errorsPtr := &errorsList
		embeddingsPtr := &embeddingsList

		wg.Go(func() {
			s.slogger.InfoContext(ctx, "Embedding video slice", "index", i)
			sliceEmbeddings, err := s.embedSlice(ctx, slice)

			mu.Lock()
			defer mu.Unlock()
			if err != nil {
				*errorsPtr = append(*errorsPtr, fmt.Errorf("cannot get embedding for video slice %d: %w", i, err))
				return
			}
			*embeddingsPtr = append(*embeddingsPtr, sliceEmbeddings...)
		})
	}
	wg.Wait()

	if len(errorsList) > 0 {
		return errors.Join(errorsList...)
	}

	s.slogger.InfoContext(ctx, "VidCalcEmbeddingsPipelineStep: done", "total", len(embeddingsList))
	pCtx.Embedding = embeddingsList
	return nil
}

// embedSlice embeds a slice, or its frame for embedders without video input.
func (s *VidCalcEmbeddingsPipelineStep) embedSlice(ctx context.Context, slice VideoSlice) ([]entity.EmbeddingItem, error) {
	if !s.embedder.EmbedsVideoAsFrames() {
		return s.embedder.GetVideoEmbedding(ctx, slice.Slice)
	}
	if slice.Frame == nil {
		return nil, errors.New("slice has no frame to embed")
	}
	item, err := s.embedder.GetImageEmbedding(ctx, slice.Frame)
	if err != nil {
		return nil, err
	}
	item.Type = entity.EmbeddingTypeVideo
	return []entity.EmbeddingItem{*item}, nil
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
