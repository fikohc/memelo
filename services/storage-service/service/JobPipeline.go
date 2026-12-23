package service

import (
	"context"
	"errors"
	"fmt"
	"log/slog"

	"github.com/fikohc/memelo/common/helper"
	commonservice "github.com/fikohc/memelo/common/service"
	"github.com/fikohc/memelo/common/temp"
	"github.com/fikohc/memelo/storage-service/entity"
	"github.com/fikohc/memelo/storage-service/service/job"
)

// jobPipeline lets job states run the EP* pipeline steps: it rebuilds a
// step's input and context from a job's persisted data and stores the step's
// outputs back into it.
//
// Every object is wrapped as external, so closing the context never deletes
// anything: objects created inside a job scope are owned by the job and
// deleted by its cleanup; inputs belong to the caller; ffmpeg outputs to
// ffmpeg-service.
type jobPipeline struct {
	tmp commonservice.TmpDataService
	log *slog.Logger
}

// loaded is a step's view of a job. Close releases local copies only.
type loaded struct {
	in MetadataInputContext
	pc *MetadataPipelineContext
}

func (l *loaded) Close() error {
	helper.QuietClose(l.in.RawInput, slog.Default())
	return l.pc.Close()
}

func (p *jobPipeline) wrap(ctx context.Context, path string) (temp.S3BackedData, error) {
	if path == "" {
		return nil, nil
	}
	return p.tmp.WrapExternalS3Path(ctx, path)
}

func (p *jobPipeline) load(ctx context.Context, j *entity.Job) (*loaded, error) {
	d := &j.Data
	l := &loaded{
		in: MetadataInputContext{AccountId: j.AccountId, Type: j.MediaType},
		pc: &MetadataPipelineContext{
			Hash:                 d.Hash,
			Embedding:            d.Embedding,
			Result:               d.Result,
			ResultPerVideoSlices: d.ResultPerVideoSlices,
			Tags:                 d.Tags,
			OriginalSize:         d.OriginalSize,
			ThumbnailSize:        d.ThumbnailSize,
		},
	}
	if j.Type == entity.JobTypeRecomputeItem {
		// Duplicate checks must not find the meme being recomputed.
		imageId := d.ImageId
		l.in.SeedImageId = &imageId
	}

	var errs []error
	wrap := func(path string) temp.S3BackedData {
		data, err := p.wrap(ctx, path)
		errs = append(errs, err)
		return data
	}
	l.in.RawInput = wrap(d.InputPath)
	if j.MediaType == entity.VideoMetadataType {
		l.pc.VideoMp4 = wrap(d.OriginalPath)
	} else {
		l.pc.ImageOriginalJpeg = wrap(d.OriginalPath)
	}
	l.pc.ImageThumbnail = wrap(d.ThumbnailPath)
	for _, s := range d.Slices {
		l.pc.VideoSlices = append(l.pc.VideoSlices, VideoSlice{
			SliceNumber:    s.Number,
			SliceStartTime: s.StartTime,
			SliceEndTime:   s.EndTime,
			Slice:          wrap(s.Path),
			Frame:          wrap(s.FramePath),
			Audio:          wrap(s.AudioPath),
		})
	}
	if err := errors.Join(errs...); err != nil {
		helper.QuietClose(l, p.log)
		return nil, fmt.Errorf("load job data: %w", err)
	}
	return l, nil
}

// store copies a step's outputs into the job's data. New objects are
// uploaded here, inside the job scope, so they are recorded in its ledger.
func (p *jobPipeline) store(ctx context.Context, j *entity.Job, pc *MetadataPipelineContext) error {
	d := &j.Data
	d.Hash = pc.Hash
	d.Embedding = pc.Embedding
	d.Result = pc.Result
	d.ResultPerVideoSlices = pc.ResultPerVideoSlices
	d.Tags = pc.Tags
	d.OriginalSize = pc.OriginalSize
	d.ThumbnailSize = pc.ThumbnailSize
	if pc.Duplicate != nil {
		dupId := pc.Duplicate.ImageId
		d.DuplicateId = &dupId
	}

	original := pc.ImageOriginalJpeg
	if j.MediaType == entity.VideoMetadataType {
		original = pc.VideoMp4
	}
	var err error
	if d.OriginalPath, err = pathOf(ctx, original); err != nil {
		return fmt.Errorf("store original: %w", err)
	}
	if d.ThumbnailPath, err = pathOf(ctx, pc.ImageThumbnail); err != nil {
		return fmt.Errorf("store thumbnail: %w", err)
	}
	return nil
}

func pathOf(ctx context.Context, data temp.S3BackedData) (string, error) {
	if data == nil {
		return "", nil
	}
	return data.GetS3Path(ctx)
}

// runStep runs one pipeline step on the job and stores its outputs.
func (p *jobPipeline) runStep(ctx context.Context, jc *job.JobContext, step ExtractPipelineStep) (*MetadataPipelineContext, error) {
	l, err := p.load(ctx, jc.Job)
	if err != nil {
		return nil, err
	}
	defer helper.QuietClose(l, p.log)

	if err := step.Do(ctx, l.in, l.pc); err != nil {
		return nil, err
	}
	if err := p.store(ctx, jc.Job, l.pc); err != nil {
		return nil, err
	}
	return l.pc, nil
}

func recomputeOptions(j *entity.Job) entity.RecomputeJobOptions {
	if j.Params.Recompute == nil {
		return entity.RecomputeJobOptions{}
	}
	return j.Params.Recompute.RecomputeJobOptions
}

func isCreate(j *entity.Job) bool { return j.Type == entity.JobTypeCreateMeme }

func isUpdate(j *entity.Job) bool { return j.Type == entity.JobTypeUpdateMedia }

func isRecompute(j *entity.Job) bool { return j.Type == entity.JobTypeRecomputeItem }

// updatedField is the field an update_media job replaces.
func updatedField(j *entity.Job) entity.MediaField {
	if j.Params.UpdateMedia == nil {
		return ""
	}
	return j.Params.UpdateMedia.Field
}
