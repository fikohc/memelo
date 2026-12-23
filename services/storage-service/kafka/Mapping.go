package kafka

import (
	"errors"
	"fmt"

	v1 "github.com/fikohc/memelo/gen/proto/v1"
	"github.com/fikohc/memelo/storage-service/entity"
	"github.com/fikohc/memelo/storage-service/service/job"
	"github.com/google/uuid"
)

// errInvalidJobId marks a request that can't be answered: without a valid
// job id there is no key to reply with.
var errInvalidJobId = errors.New("invalid job id")

// toNewJob maps a job request to a job. With errInvalidJobId the request
// can't be answered; with another error the returned id is valid.
func toNewJob(ev *v1.StorageJobRequestEvent) (uuid.UUID, job.NewJob, error) {
	id, err := uuid.Parse(ev.GetJobId())
	if err != nil || id == uuid.Nil {
		return uuid.Nil, job.NewJob{}, fmt.Errorf("%w %q", errInvalidJobId, ev.GetJobId())
	}
	accountId, err := uuid.Parse(ev.GetAccountId())
	if err != nil {
		return id, job.NewJob{}, fmt.Errorf("invalid account id %q: %w", ev.GetAccountId(), err)
	}
	j := entity.Job{Id: id, AccountId: accountId, Reply: true}
	var input string

	switch req := ev.GetRequest().(type) {
	case *v1.StorageJobRequestEvent_CreateMeme:
		j.Type = entity.JobTypeCreateMeme
		if j.MediaType, err = toMediaType(req.CreateMeme.GetMediaType()); err != nil {
			return id, job.NewJob{}, err
		}
		input = req.CreateMeme.GetInputS3Path()
		j.Params.CreateMeme = &entity.CreateMemeParams{InputS3Path: input}
	case *v1.StorageJobRequestEvent_UpdateMedia:
		u := req.UpdateMedia
		j.Type = entity.JobTypeUpdateMedia
		if j.MediaType, err = toMediaType(u.GetMediaType()); err != nil {
			return id, job.NewJob{}, err
		}
		memeId, err := uuid.Parse(u.GetMemeId())
		if err != nil {
			return id, job.NewJob{}, fmt.Errorf("invalid meme id %q: %w", u.GetMemeId(), err)
		}
		var field entity.MediaField
		switch u.GetField() {
		case v1.MemeMediaField_MEME_MEDIA_FIELD_ORIGINAL:
			field = entity.MediaFieldOriginal
		case v1.MemeMediaField_MEME_MEDIA_FIELD_THUMBNAIL:
			field = entity.MediaFieldThumbnail
		default:
			return id, job.NewJob{}, fmt.Errorf("unsupported media field %s", u.GetField())
		}
		input = u.GetInputS3Path()
		j.Params.UpdateMedia = &entity.UpdateMediaParams{TargetImageId: memeId, Field: field, InputS3Path: input}
	case *v1.StorageJobRequestEvent_Recompute:
		rc := req.Recompute
		j.Type = entity.JobTypeRecomputeItem
		if j.MediaType, err = toMediaType(rc.GetMediaType()); err != nil {
			return id, job.NewJob{}, err
		}
		memeId, err := uuid.Parse(rc.GetMemeId())
		if err != nil {
			return id, job.NewJob{}, fmt.Errorf("invalid meme id %q: %w", rc.GetMemeId(), err)
		}
		o := toRecomputeOptions(rc.GetOptions())
		if !o.WritesEditable() && !o.WritesOther() {
			return id, job.NewJob{}, errors.New("recompute: no option set")
		}
		j.Params.Recompute = &entity.RecomputeParams{RecomputeJobOptions: o, TargetImageId: &memeId}
		return id, job.NewJob{Job: j}, nil
	default:
		return id, job.NewJob{}, errors.New("request is empty: create_meme, update_media or recompute is required")
	}
	if input == "" {
		return id, job.NewJob{}, errors.New("input_s3_path is required")
	}
	return id, job.NewJob{Job: j}, nil
}

func toRecomputeOptions(o *v1.RecomputeOptions) entity.RecomputeJobOptions {
	return entity.RecomputeJobOptions{
		ComputeExtractor:    o.GetComputeExtractor(),
		ComputeEmbedding:    o.GetComputeEmbedding(),
		UpdateStorageItems:  o.GetUpdateStorageItems(),
		CheckDuplicates:     o.GetCheckDuplicates(),
		IncludeManualEdited: o.GetIncludeManualEdited(),
		ComputeTags:         o.GetComputeTags(),
	}
}

func toMediaType(t v1.MemeMediaType) (entity.MetadataType, error) {
	switch t {
	case v1.MemeMediaType_MEME_MEDIA_TYPE_IMAGE:
		return entity.ImageMetadataType, nil
	case v1.MemeMediaType_MEME_MEDIA_TYPE_VIDEO:
		return entity.VideoMetadataType, nil
	default:
		return "", fmt.Errorf("unsupported media type %s", t)
	}
}

func toResultEvent(j *entity.Job) *v1.StorageJobResultEvent {
	ev := &v1.StorageJobResultEvent{JobId: j.Id.String()}
	switch j.Status {
	case entity.JobStatusDone:
		ev.State = v1.StorageJobState_STORAGE_JOB_STATE_DONE
	case entity.JobStatusDuplicate:
		ev.State = v1.StorageJobState_STORAGE_JOB_STATE_DUPLICATE
	default:
		ev.State = v1.StorageJobState_STORAGE_JOB_STATE_FAILED
	}
	if j.Result.MemeId != nil {
		memeId := j.Result.MemeId.String()
		ev.MemeId = &memeId
	}
	if j.Error != "" {
		errMsg := j.Error
		ev.Error = &errMsg
	}
	return ev
}

func toFfmpegRequestEvent(req *entity.JobRequest, retention int32) (*v1.FfmpegJobRequestEvent, error) {
	ev := &v1.FfmpegJobRequestEvent{
		JobId:            req.Id.String(),
		InputS3Path:      req.Payload.InputS3Path,
		RetentionSeconds: retention,
	}
	switch req.Payload.Action {
	case entity.FfmpegActionConvertToMp4:
		ev.Action = &v1.FfmpegJobRequestEvent_ConvertToMp4{ConvertToMp4: &v1.ConvertToMp4Action{}}
	case entity.FfmpegActionExtractThumbnail:
		ev.Action = &v1.FfmpegJobRequestEvent_ExtractThumbnail{ExtractThumbnail: &v1.ExtractThumbnailAction{}}
	case entity.FfmpegActionExtractAudio:
		ev.Action = &v1.FfmpegJobRequestEvent_ExtractAudio{ExtractAudio: &v1.ExtractAudioAction{}}
	case entity.FfmpegActionProbe:
		ev.Action = &v1.FfmpegJobRequestEvent_Probe{Probe: &v1.ProbeAction{}}
	case entity.FfmpegActionSliceVideo:
		ev.Action = &v1.FfmpegJobRequestEvent_SliceVideo{SliceVideo: &v1.SliceVideoAction{
			IntervalSeconds: int32(req.Payload.IntervalSeconds),
			OverlapSeconds:  int32(req.Payload.OverlapSeconds),
		}}
	default:
		return nil, fmt.Errorf("unknown ffmpeg action %q", req.Payload.Action)
	}
	return ev, nil
}

// fromFfmpegResultEvent maps an ffmpeg result to the response of request
// id; ok is false for a result that is not final.
func fromFfmpegResultEvent(ev *v1.FfmpegJobResultEvent) (id uuid.UUID, resp *entity.FfmpegResponse, ok bool, err error) {
	id, err = uuid.Parse(ev.GetJobId())
	if err != nil {
		return uuid.Nil, nil, false, fmt.Errorf("%w %q: %w", errInvalidJobId, ev.GetJobId(), err)
	}
	resp = &entity.FfmpegResponse{OutputS3Path: ev.GetOutputS3Path(), Error: ev.GetError()}
	if mi := ev.GetMediaInfo(); mi != nil {
		resp.Width, resp.Height = int(mi.GetWidth()), int(mi.GetHeight())
	}
	switch ev.GetState() {
	case v1.FfmpegJobState_FFMPEG_JOB_STATE_DONE:
		resp.State = entity.FfmpegResponseDone
	case v1.FfmpegJobState_FFMPEG_JOB_STATE_FAILED:
		resp.State = entity.FfmpegResponseFailed
	case v1.FfmpegJobState_FFMPEG_JOB_STATE_CLEANED:
		resp.State = entity.FfmpegResponseCleaned
	default:
		return id, nil, false, nil
	}
	for _, sl := range ev.GetSlices() {
		resp.Slices = append(resp.Slices, entity.JobSlice{
			Path:      sl.GetS3Path(),
			StartTime: int(sl.GetStartTimeSeconds()),
			EndTime:   int(sl.GetEndTimeSeconds()),
		})
	}
	return id, resp, true, nil
}
