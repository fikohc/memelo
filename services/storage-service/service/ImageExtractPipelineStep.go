package service

import (
	"context"
	"errors"
	"log/slog"

	"github.com/fikohc/memelo/common/helper"
	"github.com/fikohc/memelo/common/temp"
	"github.com/fikohc/memelo/storage-service/entity"
	"github.com/google/uuid"
)

// ExtractPipelineStep is one step of the media pipeline. Job states run the
// steps in the order of their job's flow (see service/job).
type ExtractPipelineStep interface {
	GetKey() string
	GetAllowedPipelineTypes() []entity.MetadataType
	Do(ctx context.Context, inputContext MetadataInputContext, pipelineContext *MetadataPipelineContext) error
}
type BasePipelineStep struct {
	typ []entity.MetadataType
	key string
}

func (bp *BasePipelineStep) GetKey() string {
	return bp.key
}

func (bp *BasePipelineStep) GetAllowedPipelineTypes() []entity.MetadataType {
	return bp.typ
}

type MetadataInputContext struct {
	RawInput  temp.S3BackedData
	AccountId uuid.UUID
	Type      entity.MetadataType
	// SeedImageId is the meme being recomputed: duplicate checks skip it.
	SeedImageId *uuid.UUID
}

type MetadataStorageArtifact struct {
	Type SavedArtifactType
	Data temp.S3BackedData
}

func (m MetadataStorageArtifact) Close() error {
	if m.Data != nil {
		tmpLogger := slog.With("service", "MetadataStorageArtifact")
		helper.QuietClose(m.Data, tmpLogger)
	}
	return nil
}

type VideoSlice struct {
	SliceNumber    int
	SliceStartTime int
	SliceEndTime   int
	Slice          temp.S3BackedData
	// Frame is a frame of the slice, set for embedders that embed frames.
	Frame temp.S3BackedData
	// Audio is the audio of the slice (mp3), set for slices sent to music
	// recognition.
	Audio temp.S3BackedData
}

func (vs VideoSlice) Close() error {
	var errs []error
	for _, d := range []temp.S3BackedData{vs.Slice, vs.Frame, vs.Audio} {
		if d != nil {
			errs = append(errs, d.Close())
		}
	}
	return errors.Join(errs...)
}

type MetadataPipelineContext struct {
	Hash                 string
	Embedding            []entity.EmbeddingItem
	Result               *entity.Result
	ResultPerVideoSlices []entity.ResultPerVideoSlice
	// Tags found by tagging: nil if it did not run.
	Tags             []string
	StorageArtifacts []MetadataStorageArtifact
	Duplicate        *entity.ElasticImageMetaData

	ImageOriginalJpeg temp.S3BackedData
	VideoMp4          temp.S3BackedData
	VideoSlices       []VideoSlice
	ImageThumbnail    temp.S3BackedData

	OriginalSize  entity.Sizes
	ThumbnailSize entity.Sizes
}

func (m *MetadataPipelineContext) Close() error {
	tmpLogger := slog.With("service", "MetadataPipelineContext")

	helper.QuietClose(m.ImageOriginalJpeg, tmpLogger)
	helper.QuietClose(m.ImageThumbnail, tmpLogger)
	helper.QuietClose(m.VideoMp4, tmpLogger)
	helper.QuietCloseAll(m.VideoSlices, tmpLogger)
	helper.QuietCloseAll(m.StorageArtifacts, tmpLogger)

	return nil
}
