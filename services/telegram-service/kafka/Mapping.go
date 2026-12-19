package kafka

import (
	"errors"
	"fmt"

	v1 "github.com/fikohc/memelo/gen/proto/v1"
	"github.com/fikohc/memelo/telegram-service/entity"
	"github.com/google/uuid"
)

var errNoRequest = errors.New("job has no outstanding request")

// toStorageRequest is the create_meme request of a job in STORING.
func toStorageRequest(j *entity.Job) (*v1.StorageJobRequestEvent, error) {
	if j.RequestId == nil {
		return nil, errNoRequest
	}
	var media v1.MemeMediaType
	switch j.MediaType {
	case entity.ResultTypeImage:
		media = v1.MemeMediaType_MEME_MEDIA_TYPE_IMAGE
	case entity.ResultTypeVideo:
		media = v1.MemeMediaType_MEME_MEDIA_TYPE_VIDEO
	default:
		return nil, fmt.Errorf("unsupported media type %q", j.MediaType)
	}
	return &v1.StorageJobRequestEvent{
		JobId:     j.RequestId.String(),
		AccountId: j.AccountId.String(),
		Request: &v1.StorageJobRequestEvent_CreateMeme{CreateMeme: &v1.CreateMeme{
			MediaType:   media,
			InputS3Path: j.InputS3Path,
		}},
	}, nil
}

// toYoutubeRequest is the download request of a youtube job in DOWNLOADING;
// youtube-service keeps the video for its default retention.
func toYoutubeRequest(j *entity.Job) (*v1.DownloadVideoRequestEvent, error) {
	if j.RequestId == nil {
		return nil, errNoRequest
	}
	return &v1.DownloadVideoRequestEvent{JobId: j.RequestId.String(), YoutubeUrl: j.YoutubeUrl}, nil
}

// fromStorageResult maps storage-service's result; the job id is our request id.
func fromStorageResult(ev *v1.StorageJobResultEvent) (uuid.UUID, *entity.JobResponse, bool, error) {
	id, err := uuid.Parse(ev.GetJobId())
	if err != nil {
		return uuid.Nil, nil, false, fmt.Errorf("invalid job id %q: %w", ev.GetJobId(), err)
	}
	resp := &entity.JobResponse{Error: ev.GetError()}
	switch ev.GetState() {
	case v1.StorageJobState_STORAGE_JOB_STATE_DONE:
		resp.State = entity.ResponseStateDone
	case v1.StorageJobState_STORAGE_JOB_STATE_DUPLICATE:
		resp.State = entity.ResponseStateDuplicate
	case v1.StorageJobState_STORAGE_JOB_STATE_FAILED:
		resp.State = entity.ResponseStateFailed
	default:
		return id, nil, false, nil
	}
	if ev.MemeId != nil {
		memeId, err := uuid.Parse(ev.GetMemeId())
		if err != nil {
			return id, nil, false, fmt.Errorf("invalid meme id %q: %w", ev.GetMemeId(), err)
		}
		resp.MemeId = &memeId
	}
	return id, resp, true, nil
}

// fromYoutubeResult maps youtube-service's result; the job id is our request id.
func fromYoutubeResult(ev *v1.DownloadVideoResultEvent) (uuid.UUID, *entity.JobResponse, bool, error) {
	id, err := uuid.Parse(ev.GetJobId())
	if err != nil {
		return uuid.Nil, nil, false, fmt.Errorf("invalid job id %q: %w", ev.GetJobId(), err)
	}
	resp := &entity.JobResponse{S3Path: ev.GetS3Path(), MimeType: ev.GetMimeType(), Error: ev.GetError()}
	switch ev.GetState() {
	case v1.DownloadJobState_JOB_STATE_DONE:
		resp.State = entity.ResponseStateDone
	case v1.DownloadJobState_JOB_STATE_FAILED:
		resp.State = entity.ResponseStateFailed
	case v1.DownloadJobState_JOB_STATE_CLEANED:
		resp.State = entity.ResponseStateCleaned
	default:
		// Not a final state.
		return id, nil, false, nil
	}
	return id, resp, true, nil
}
