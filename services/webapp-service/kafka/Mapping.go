package kafka

import (
	"errors"
	"fmt"

	v1 "github.com/fikohc/memelo/gen/proto/v1"
	"github.com/fikohc/memelo/webapp/entity"
	"github.com/google/uuid"
)

var errNoRequest = errors.New("job has no outstanding request")

// recomputeOptions are what the web app's recompute button asks for: the
// user asked, so manually edited fields are recomputed too.
var recomputeOptions = &v1.RecomputeOptions{
	ComputeExtractor:    true,
	ComputeEmbedding:    true,
	UpdateStorageItems:  true,
	ComputeTags:         true,
	IncludeManualEdited: true,
}

// toStorageRequest is the storage request of a job in STORING.
func toStorageRequest(j *entity.Job) (*v1.StorageJobRequestEvent, error) {
	if j.RequestId == nil {
		return nil, errNoRequest
	}
	var media v1.MemeMediaType
	switch j.MediaType {
	case entity.MediaTypeImage:
		media = v1.MemeMediaType_MEME_MEDIA_TYPE_IMAGE
	case entity.MediaTypeVideo:
		media = v1.MemeMediaType_MEME_MEDIA_TYPE_VIDEO
	default:
		return nil, fmt.Errorf("unsupported media type %q", j.MediaType)
	}
	ev := &v1.StorageJobRequestEvent{JobId: j.RequestId.String(), AccountId: j.AccountId.String()}
	switch j.Type {
	case entity.JobTypeCreateMeme:
		ev.Request = &v1.StorageJobRequestEvent_CreateMeme{CreateMeme: &v1.CreateMeme{
			MediaType:   media,
			InputS3Path: j.InputS3Path,
		}}
	case entity.JobTypeUpdateMedia:
		if j.MemeId == nil {
			return nil, errors.New("update_media job without a meme id")
		}
		var field v1.MemeMediaField
		switch j.Field {
		case entity.MediaFieldOriginal:
			field = v1.MemeMediaField_MEME_MEDIA_FIELD_ORIGINAL
		case entity.MediaFieldThumbnail:
			field = v1.MemeMediaField_MEME_MEDIA_FIELD_THUMBNAIL
		default:
			return nil, fmt.Errorf("unsupported media field %q", j.Field)
		}
		ev.Request = &v1.StorageJobRequestEvent_UpdateMedia{UpdateMedia: &v1.UpdateMedia{
			MemeId:      j.MemeId.String(),
			MediaType:   media,
			Field:       field,
			InputS3Path: j.InputS3Path,
		}}
	case entity.JobTypeRecompute:
		if j.MemeId == nil {
			return nil, errors.New("recompute job without a meme id")
		}
		ev.Request = &v1.StorageJobRequestEvent_Recompute{Recompute: &v1.Recompute{
			MemeId:    j.MemeId.String(),
			MediaType: media,
			Options:   recomputeOptions,
		}}
	default:
		return nil, fmt.Errorf("unsupported job type %q", j.Type)
	}
	return ev, nil
}

// fromStorageResult maps storage-service's result; the job id is our request
// id. ok is false for a result that isn't final.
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
