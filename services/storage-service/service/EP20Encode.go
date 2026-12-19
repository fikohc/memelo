package service

import (
	"context"
	"fmt"

	"github.com/fikohc/memelo/storage-service/entity"
)

const EncodeOriginalKey = "EncodeOriginalPipelineStep"

// EncodeOriginalPipelineStep encodes an image original to JPEG. Video
// originals are encoded by ffmpeg-service.
type EncodeOriginalPipelineStep struct {
	BasePipelineStep

	encoderService MediaEncoderService
}

func (s *EncodeOriginalPipelineStep) Do(ctx context.Context, inputContext MetadataInputContext, pCtx *MetadataPipelineContext) error {
	if inputContext.Type != entity.ImageMetadataType {
		return fmt.Errorf("EncodeOriginalPipelineStep: %s is not encoded in-process", inputContext.Type)
	}
	encoded, size, err := s.encoderService.Image().EncodeOriginal(ctx, inputContext.RawInput)
	if err != nil {
		return fmt.Errorf("EncodeOriginalPipelineStep: %w", err)
	}

	pCtx.OriginalSize = size
	pCtx.ImageOriginalJpeg = encoded
	pCtx.StorageArtifacts = append(pCtx.StorageArtifacts, MetadataStorageArtifact{Type: SavedOriginal, Data: encoded})
	return nil
}

func NewEncodeOriginalPipelineStep(encoderService MediaEncoderService) ExtractPipelineStep {
	return &EncodeOriginalPipelineStep{
		BasePipelineStep: BasePipelineStep{
			typ: []entity.MetadataType{entity.ImageMetadataType},
			key: EncodeOriginalKey,
		},
		encoderService: encoderService,
	}
}
