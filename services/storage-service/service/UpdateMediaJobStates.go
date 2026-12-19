package service

import (
	"context"
	"fmt"
	"log/slog"

	"github.com/fikohc/memelo/common/helper"
	commonservice "github.com/fikohc/memelo/common/service"
	"github.com/fikohc/memelo/storage-service/entity"
	"github.com/fikohc/memelo/storage-service/ocr"
	"github.com/fikohc/memelo/storage-service/service/job"
	"github.com/fikohc/memelo/storage-service/storage"
	"github.com/google/uuid"
)

// States of update_media jobs: NEW → ENCODING → FRAMING → PROCESSING → SAVING.
// ENCODING (the image and video states of create_meme) and FRAMING run for a
// replaced original, PROCESSING for a replaced thumbnail.
//
// The meme's objects are overwritten in place and never reserved, so the
// job's cleanup deletes only its temp intermediates.

var updateJobTypes = []entity.JobType{entity.JobTypeUpdateMedia}

func updateSpec(status entity.JobStatus, media []entity.MetadataType) job.StateSpec {
	return job.StateSpec{Status: status, Types: updateJobTypes, Media: media}
}

// --- NEW: check the meme ------------------------------------------------------

type updateNewState struct {
	metadata storage.MetadataStorageService
}

func (s *updateNewState) Spec() job.StateSpec      { return updateSpec(entity.JobStatusNew, bothMedia) }
func (s *updateNewState) Applies(*entity.Job) bool { return true }
func (s *updateNewState) Run(ctx context.Context, jc *job.JobContext) (job.Outcome, error) {
	j, d := jc.Job, &jc.Job.Data
	switch updatedField(j) {
	case entity.MediaFieldOriginal, entity.MediaFieldThumbnail:
	default:
		return job.Outcome{}, job.Permanentf("unknown media field %q", updatedField(j))
	}
	doc, err := loadTarget(ctx, s.metadata, j)
	if err != nil {
		return job.Outcome{}, err
	}
	if doc.Type != j.MediaType {
		return job.Outcome{}, job.Permanentf("meme %s is a %s, not a %s", doc.ImageId, doc.Type, j.MediaType)
	}
	d.ImageId, d.S3Id = doc.ImageId, doc.S3Id
	d.InputPath = j.Params.UpdateMedia.InputS3Path
	return job.Next(), nil
}

// loadTarget loads the meme of an update_media job; a missing one fails it.
func loadTarget(ctx context.Context, metadata storage.MetadataStorageService, j *entity.Job) (*entity.ElasticImageMetaData, error) {
	p := j.Params.UpdateMedia
	if p == nil {
		return nil, job.Permanentf("update without params")
	}
	doc, err := metadata.GetById(ctx, []uuid.UUID{j.AccountId}, p.TargetImageId)
	if err != nil {
		return nil, fmt.Errorf("get meme %s: %w", p.TargetImageId, err)
	}
	if doc == nil {
		return nil, job.Permanentf("meme %s not found", p.TargetImageId)
	}
	return doc, nil
}

// --- FRAMING: the size of a replaced video, from a frame ----------------------

const kindSizeFrame = "size-frame"

type updateFramingState struct {
	p         *jobPipeline
	converter ocr.ImageConveter
	log       *slog.Logger
}

func (s *updateFramingState) Spec() job.StateSpec {
	return updateSpec(entity.JobStatusFraming, videoOnly)
}
func (s *updateFramingState) Applies(j *entity.Job) bool {
	return updatedField(j) == entity.MediaFieldOriginal
}
func (s *updateFramingState) Send(_ context.Context, jc *job.JobContext) ([]job.OutboundRequest, error) {
	return []job.OutboundRequest{{
		Kind:    kindSizeFrame,
		Payload: entity.FfmpegRequest{Action: entity.FfmpegActionExtractThumbnail, InputS3Path: jc.Job.Data.OriginalPath},
	}}, nil
}
func (s *updateFramingState) OnResponse(_ context.Context, jc *job.JobContext, req *entity.JobRequest) error {
	if req.Response.OutputS3Path == "" {
		return job.Permanentf("ffmpeg returned no frame")
	}
	jc.Job.Data.FramePath = req.Response.OutputS3Path
	return nil
}
func (s *updateFramingState) Done(ctx context.Context, jc *job.JobContext) (job.Outcome, error) {
	d := &jc.Job.Data
	frame, err := s.p.wrap(ctx, d.FramePath)
	if err != nil {
		return job.Outcome{}, err
	}
	defer helper.QuietClose(frame, s.log)
	w, h, err := s.converter.GetSize(ctx, frame)
	if err != nil {
		return job.Outcome{}, fmt.Errorf("get frame size: %w", err)
	}
	d.OriginalSize = entity.Sizes{Width: w, Height: h}
	return job.Next(), nil
}

// --- PROCESSING: a replaced thumbnail, always made from an image ---------------

type updateThumbnailState struct {
	p       *jobPipeline
	encoder MediaEncoderService
	log     *slog.Logger
}

func (s *updateThumbnailState) Spec() job.StateSpec {
	return updateSpec(entity.JobStatusProcessing, bothMedia)
}
func (s *updateThumbnailState) Applies(j *entity.Job) bool {
	return updatedField(j) == entity.MediaFieldThumbnail
}
func (s *updateThumbnailState) Run(ctx context.Context, jc *job.JobContext) (job.Outcome, error) {
	d := &jc.Job.Data
	raw, err := s.p.wrap(ctx, d.InputPath)
	if err != nil {
		return job.Outcome{}, err
	}
	defer helper.QuietClose(raw, s.log)

	thumb, size, err := s.encoder.Image().EncodeThumbnail(ctx, raw)
	if err != nil {
		return job.Outcome{}, fmt.Errorf("encode thumbnail: %w", err)
	}
	defer helper.QuietClose(thumb, s.log)
	if d.ThumbnailPath, err = thumb.GetS3Path(ctx); err != nil {
		return job.Outcome{}, fmt.Errorf("upload thumbnail: %w", err)
	}
	d.ThumbnailSize = size
	return job.Next(), nil
}

// --- SAVING: overwrite the meme's object --------------------------------------

type updateSavingState struct {
	p        *jobPipeline
	metadata storage.MetadataStorageService
	media    storage.MediaStorageService
	log      *slog.Logger
}

func (s *updateSavingState) Spec() job.StateSpec {
	return updateSpec(entity.JobStatusSaving, bothMedia)
}
func (s *updateSavingState) Applies(*entity.Job) bool { return true }
func (s *updateSavingState) Run(ctx context.Context, jc *job.JobContext) (job.Outcome, error) {
	j, d := jc.Job, &jc.Job.Data
	doc, err := loadTarget(ctx, s.metadata, j)
	if err != nil {
		return job.Outcome{}, err
	}

	artifact, path, size := SavedOriginal, d.OriginalPath, d.OriginalSize
	if updatedField(j) == entity.MediaFieldThumbnail {
		artifact, path, size = SavedThumb, d.ThumbnailPath, d.ThumbnailSize
	}
	if path == "" {
		return job.Outcome{}, job.Permanentf("no %s to save", updatedField(j))
	}
	data, err := s.p.wrap(ctx, path)
	if err != nil {
		return job.Outcome{}, err
	}
	defer helper.QuietClose(data, s.log)
	// A retry overwrites the same object.
	if err := s.media.Save(ctx, doc.S3Id, storageMediaType(doc.Type, artifact), data); err != nil {
		return job.Outcome{}, fmt.Errorf("save %s: %w", updatedField(j), err)
	}

	if artifact == SavedThumb {
		doc.ThumbSize = &size
	} else {
		doc.ImageSize = &size
	}
	doc.Edited = true
	if err := s.metadata.Save(ctx, doc); err != nil {
		return job.Outcome{}, fmt.Errorf("save metadata: %w", err)
	}
	memeId := doc.ImageId
	j.Result.MemeId = &memeId
	return job.Goto(entity.JobStatusDone), nil
}

// --- constructors --------------------------------------------------------------

func NewUpdateNewJobState(metadata storage.MetadataStorageService) job.State {
	return &updateNewState{metadata: metadata}
}

func NewUpdateFramingJobState(tmp commonservice.TmpDataService, converter ocr.ImageConveter) job.State {
	return &updateFramingState{p: newJobPipeline(tmp), converter: converter, log: slog.With("state", "update_framing")}
}

func NewUpdateThumbnailJobState(tmp commonservice.TmpDataService, encoder MediaEncoderService) job.State {
	return &updateThumbnailState{p: newJobPipeline(tmp), encoder: encoder, log: slog.With("state", "update_thumbnail")}
}

func NewUpdateSavingJobState(tmp commonservice.TmpDataService, metadata storage.MetadataStorageService, media storage.MediaStorageService) job.State {
	return &updateSavingState{p: newJobPipeline(tmp), metadata: metadata, media: media, log: slog.With("state", "update_saving")}
}
