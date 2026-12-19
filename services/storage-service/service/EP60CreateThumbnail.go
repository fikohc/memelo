package service

import (
	"context"
	"fmt"

	"github.com/fikohc/memelo/storage-service/entity"
)

const CreateThumbnailKey = "CreateThumbnailPipelineStep"

// CreateThumbnailPipelineStep makes the thumbnail of an image from its
// encoded original. Video thumbnails are made from a frame ffmpeg-service
// extracted.
type CreateThumbnailPipelineStep struct {
	BasePipelineStep

	encoderService MediaEncoderService
}

func (s *CreateThumbnailPipelineStep) Do(ctx context.Context, inputContext MetadataInputContext, pCtx *MetadataPipelineContext) error {
	if inputContext.Type != entity.ImageMetadataType {
		return fmt.Errorf("CreateThumbnailPipelineStep: %s thumbnails are not made in-process", inputContext.Type)
	}
	if pCtx.ImageOriginalJpeg == nil {
		return nil
	}

	thumb, size, err := s.encoderService.Image().EncodeThumbnail(ctx, pCtx.ImageOriginalJpeg)
	if err != nil {
		return fmt.Errorf("CreateThumbnailPipelineStep: %w", err)
	}

	pCtx.ImageThumbnail = thumb
	pCtx.ThumbnailSize = size
	pCtx.StorageArtifacts = append(pCtx.StorageArtifacts, MetadataStorageArtifact{Type: SavedThumb, Data: thumb})
	return nil
}

func NewCreateThumbnailPipelineStep(encoderService MediaEncoderService) ExtractPipelineStep {
	return &CreateThumbnailPipelineStep{
		BasePipelineStep: BasePipelineStep{
			typ: []entity.MetadataType{entity.ImageMetadataType},
			key: CreateThumbnailKey,
		},
		encoderService: encoderService,
	}
}
