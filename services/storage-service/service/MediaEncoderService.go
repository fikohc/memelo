package service

import (
	"context"
	"fmt"

	commonservice "github.com/fikohc/memelo/common/service"
	"github.com/fikohc/memelo/common/temp"
	"github.com/fikohc/memelo/storage-service/entity"
	"github.com/fikohc/memelo/storage-service/ocr"
)

// MediaEncoder encodes media of one type.
type MediaEncoder interface {
	// EncodeOriginal re-encodes raw input to the canonical format (JPEG or MP4) and returns the result with its dimensions.
	EncodeOriginal(ctx context.Context, raw temp.S3BackedData) (temp.S3BackedData, entity.Sizes, error)
	// EncodeThumbnail produces a resized JPEG thumbnail from the raw input and returns the result with its dimensions.
	EncodeThumbnail(ctx context.Context, raw temp.S3BackedData) (temp.S3BackedData, entity.Sizes, error)
}

// MediaEncoderService provides the encoders that run in-process. Videos are
// encoded by ffmpeg-service, in the remote states of media jobs.
type MediaEncoderService interface {
	Image() MediaEncoder
}

type MediaEncoderServiceImpl struct {
	imageEncoder MediaEncoder
}

func (s *MediaEncoderServiceImpl) Image() MediaEncoder { return s.imageEncoder }

func NewMediaEncoderService(imageConverter ocr.ImageConveter, tmpDataService commonservice.TmpDataService) MediaEncoderService {
	return &MediaEncoderServiceImpl{
		imageEncoder: &ImageEncoderImpl{imageConverter: imageConverter, tmpDataService: tmpDataService},
	}
}

// --- image encoder ---

type ImageEncoderImpl struct {
	imageConverter ocr.ImageConveter
	tmpDataService commonservice.TmpDataService
}

func (e *ImageEncoderImpl) EncodeOriginal(ctx context.Context, raw temp.S3BackedData) (temp.S3BackedData, entity.Sizes, error) {
	jpeg, err := e.imageConverter.Convert2Jpeg(ctx, raw)
	if err != nil {
		return nil, entity.Sizes{}, fmt.Errorf("ImageEncoder.EncodeOriginal: convert to jpeg: %w", err)
	}
	s3Jpeg, err := e.tmpDataService.WrapData(ctx, "image/jpeg", jpeg)
	if err != nil {
		return nil, entity.Sizes{}, fmt.Errorf("ImageEncoder.EncodeOriginal: wrap data: %w", err)
	}
	w, h, err := e.imageConverter.GetSize(ctx, s3Jpeg)
	if err != nil {
		return nil, entity.Sizes{}, fmt.Errorf("ImageEncoder.EncodeOriginal: get size: %w", err)
	}
	return s3Jpeg, entity.Sizes{Width: w, Height: h}, nil
}

//nolint:dupl // a bit same logic for all media, but...
func (e *ImageEncoderImpl) EncodeThumbnail(ctx context.Context, raw temp.S3BackedData) (temp.S3BackedData, entity.Sizes, error) {
	jpeg, err := e.imageConverter.Convert2Jpeg(ctx, raw)
	if err != nil {
		return nil, entity.Sizes{}, fmt.Errorf("ImageEncoder.EncodeThumbnail: convert to jpeg: %w", err)
	}
	thumb, err := e.imageConverter.MakeThumbnail(ctx, jpeg)
	if err != nil {
		return nil, entity.Sizes{}, fmt.Errorf("ImageEncoder.EncodeThumbnail: make thumbnail: %w", err)
	}
	s3Thumb, err := e.tmpDataService.WrapData(ctx, "image/jpeg", thumb)
	if err != nil {
		return nil, entity.Sizes{}, fmt.Errorf("ImageEncoder.EncodeThumbnail: wrap data: %w", err)
	}
	w, h, err := e.imageConverter.GetSize(ctx, s3Thumb)
	if err != nil {
		return nil, entity.Sizes{}, fmt.Errorf("ImageEncoder.EncodeThumbnail: get size: %w", err)
	}
	return s3Thumb, entity.Sizes{Width: w, Height: h}, nil
}
